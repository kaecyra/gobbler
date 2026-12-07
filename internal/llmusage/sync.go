package llmusage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/llmusage/llmusagedb"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// ErrSyncFailed is returned (wrapped) by Sync when the sync ran as a task of
// the maintenance runner and failed, so its run records the failure and the
// page shows it as the last failure. Any other error from Sync means the sync
// could not be run that way.
var ErrSyncFailed = errors.New("price sync failed")

// TaskName is the price sync's maintenance task (ADR-00061): it keys the runs
// the sync status is read from.
const TaskName = "price-sync"

// DefaultOpenRouterURL is the origin of OpenRouter's public API.
const DefaultOpenRouterURL = "https://openrouter.ai"

// modelsPath is the public model listing, fetched without credentials.
const modelsPath = "/api/v1/models"

const (
	fetchTimeout = 30 * time.Second
	// maxListingBytes bounds the listing read; the real one is a few hundred
	// kilobytes.
	maxListingBytes = 16 << 20
	// SyncEvery is the interval of the sync's task: once a day (ADR-00058).
	SyncEvery = 24 * time.Hour
	// SyncRetryAfter is how soon the sync runs again after one that failed
	// or had no model to price yet.
	SyncRetryAfter = time.Hour
)

// openRouterPrefix is what OpenRouter puts before the provider's own model id.
// A model matches only the entry whose id is exactly this prefix followed by the
// id gobbler uses; there is no other normalisation (ADR-00058).
var openRouterPrefix = map[string]string{
	llm.ProviderClaude: "anthropic/",
	llm.ProviderGemini: "google/",
}

// Runs runs a maintenance task now and waits for its run.
// *maintenance.Runner satisfies it.
type Runs interface {
	RunWait(ctx context.Context, task string) (maintenance.Run, error)
}

// Syncer sets prices from OpenRouter's model listing. Create it with NewSyncer.
// It is safe for concurrent use: a sync in progress makes another wait.
type Syncer struct {
	store  *Store
	client *http.Client
	url    string
	log    *slog.Logger
	mu     sync.Mutex
	// runs is the runner Sync goes through; nil runs the sync directly.
	runs Runs
}

// NewSyncer returns a Syncer for store that reads the listing from the
// OpenRouter at baseURL ("" is the real one). A nil log means slog.Default().
func NewSyncer(store *Store, baseURL string, log *slog.Logger) *Syncer {
	if baseURL == "" {
		baseURL = DefaultOpenRouterURL
	}
	if log == nil {
		log = slog.Default()
	}
	return &Syncer{store: store, client: &http.Client{Timeout: fetchTimeout}, url: strings.TrimRight(baseURL, "/") + modelsPath, log: log}
}

// listing is the part of OpenRouter's /api/v1/models answer that is read. The
// prices are US dollars per token, as decimal strings.
type listing struct {
	Data []struct {
		ID      string `json:"id"`
		Pricing struct {
			Prompt     string `json:"prompt"`
			Completion string `json:"completion"`
		} `json:"pricing"`
	} `json:"data"`
}

// RunThrough makes Sync queue the sync's task on r and wait for it, so a sync
// asked for on the page is recorded as a run like the daily one. Call it
// before the syncer is shared.
func (s *Syncer) RunThrough(r Runs) { s.runs = r }

// Sync syncs the prices now, for the page's Sync now. Through a runner (see
// RunThrough) a failed sync is recorded as a failed run and returned wrapping
// ErrSyncFailed; without one, Sync runs the sync directly, records nothing and
// returns its error as it is.
func (s *Syncer) Sync(ctx context.Context) error {
	if s.runs == nil {
		_, err := s.Run(ctx)
		return err
	}
	run, err := s.runs.RunWait(ctx, TaskName)
	if err != nil {
		return fmt.Errorf("run the price sync: %w", err)
	}
	if run.Outcome == maintenance.OutcomeFailed {
		return fmt.Errorf("%w: %s", ErrSyncFailed, run.Error)
	}
	return nil
}

// Run is the sync's task: it fetches the listing and updates the price of
// every model a call has used or a task is set to use. A model with no entry
// of exactly the provider's prefix and its id is left as it is, and so is a
// price the operator set. A sync that fails changes no price. The counts are
// the models wanted, the entries listed and the prices set.
func (s *Syncer) Run(ctx context.Context) (maintenance.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sync(ctx)
}

func (s *Syncer) sync(ctx context.Context) (maintenance.Result, error) {
	wanted, err := s.store.wanted(ctx)
	if err != nil {
		return maintenance.Result{}, err
	}
	if len(wanted) == 0 {
		// Nothing has been used and no task is set to use a model, so there is
		// nothing to price and nothing is fetched. The run is pending: a model
		// chosen next must be priced within the hour, not the next day, since a
		// call's cost is fixed when it is recorded (ADR-00058).
		return maintenance.Result{Summary: "No model used or chosen; nothing fetched", Counts: map[string]int64{"wanted": 0}, Pending: true}, nil
	}
	l, err := s.fetch(ctx)
	if err != nil {
		return maintenance.Result{}, err
	}
	byID := make(map[string]int, len(l.Data))
	for i, e := range l.Data {
		byID[e.ID] = i
	}
	type update struct {
		ModelRef
		in, out int64
	}
	var updates []update
	for _, m := range wanted {
		prefix, ok := openRouterPrefix[m.Provider]
		if !ok {
			continue
		}
		i, ok := byID[prefix+m.Model]
		if !ok {
			continue
		}
		e := l.Data[i]
		in, inErr := parseUSDPerToken(e.Pricing.Prompt)
		out, outErr := parseUSDPerToken(e.Pricing.Completion)
		if err := errors.Join(inErr, outErr); err != nil {
			// OpenRouter lists a variable-price model with a negative price.
			s.log.WarnContext(ctx, "llm price sync: listed price not usable; model left as it was",
				"provider", m.Provider, "model", m.Model, "error", err.Error())
			continue
		}
		updates = append(updates, update{m, in, out})
	}
	now := s.store.now()
	err = db.WithTx(ctx, s.store.db, s.store.q, func(q *llmusagedb.Queries, _ *sql.Tx) error {
		for _, u := range updates {
			_, err := q.UpsertSyncedPrice(ctx, llmusagedb.UpsertSyncedPriceParams{
				Provider: u.Provider, Model: u.Model, InputMicros: u.in, OutputMicros: u.out,
				SyncedAt: sql.NullString{String: stamp(now), Valid: true}, UpdatedAt: stamp(now),
			})
			if err != nil {
				return fmt.Errorf("set price of %s %s: %w", u.Provider, u.Model, err)
			}
		}
		return nil
	})
	if err != nil {
		return maintenance.Result{}, fmt.Errorf("store synced prices: %w", err)
	}
	return maintenance.Result{
		Summary: fmt.Sprintf("Models priced: %d of %d", len(updates), len(wanted)),
		Counts:  map[string]int64{"listed": int64(len(l.Data)), "wanted": int64(len(wanted)), "priced": int64(len(updates))},
	}, nil
}

func (s *Syncer) fetch(ctx context.Context) (listing, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return listing{}, fmt.Errorf("build request for OpenRouter models: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return listing{}, fmt.Errorf("fetch OpenRouter models: %w", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			s.log.WarnContext(ctx, "close OpenRouter response", "error", err.Error())
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return listing{}, fmt.Errorf("fetch OpenRouter models: status %d", resp.StatusCode)
	}
	var l listing
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxListingBytes)).Decode(&l); err != nil {
		return listing{}, fmt.Errorf("read OpenRouter models: %w", err)
	}
	if len(l.Data) == 0 {
		return listing{}, errors.New("read OpenRouter models: the listing has no models")
	}
	return l, nil
}

// wanted is every model a call has used or a task is set to use (ADR-00058).
func (s *Store) wanted(ctx context.Context) ([]ModelRef, error) {
	var refs []ModelRef
	if s.configured != nil {
		var err error
		if refs, err = s.configured.Configured(ctx); err != nil {
			return nil, fmt.Errorf("list configured models: %w", err)
		}
	}
	used, err := s.q.UsedModels(ctx)
	if err != nil {
		return nil, fmt.Errorf("list used models: %w", err)
	}
	for _, u := range used {
		if m := (ModelRef{u.Provider, u.Model}); !slices.Contains(refs, m) {
			refs = append(refs, m)
		}
	}
	return refs, nil
}
