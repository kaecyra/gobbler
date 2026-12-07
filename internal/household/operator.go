package household

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaecyra/gobbler/internal/household/householddb"
)

// RecentCostWindow is how far back a Listing's recent LLM cost reaches
// (ADR-00062).
const RecentCostWindow = 30 * 24 * time.Hour

// llmCallTimeLayout is how llm_calls stores called_at (internal/llmusage's
// timeFormat): the window's start must be written the same way for the text
// comparison in ListForOperator to order correctly.
const llmCallTimeLayout = "2006-01-02T15:04:05Z"

// LLMCost is what a household's LLM calls cost over a window (ADR-00058).
type LLMCost struct {
	// Micros is the summed cost of the priced calls, in millionths of a US
	// dollar.
	Micros int64
	// Unpriced is how many calls had no price when they were made. Their cost
	// is unknown, not zero, so Micros is a floor whenever this is not zero.
	Unpriced int64
	// Calls is how many calls there were, priced or not, so a cost whose
	// calls were all unpriced can be told from one priced at nothing.
	Calls int64
}

// Listing is one row of the operator's household list (ADR-00062): metadata
// about the household, never its content. It carries the operator's note, so
// it is for the operator's pages alone; members are shown Household.
type Listing struct {
	ID        int64
	Name      string
	CreatedAt time.Time
	// FounderEmail and FounderDisplayName are those of the earliest-joined
	// member still in the household, the lower member id breaking a tie.
	// FounderDisplayName is the profile's display name as stored (ADR-00032),
	// empty when none is set; FounderEmail is empty only for a household with
	// no member.
	FounderEmail       string
	FounderDisplayName string
	Members            int64
	Recipes            int64
	// RecentCost covers the RecentCostWindow before the list was read,
	// LifetimeCost every call the household still has (ADR-00058).
	RecentCost   LLMCost
	LifetimeCost LLMCost
	// LastSeen is the most recent request of any member, zero when none has
	// been recorded.
	LastSeen time.Time
	// SuspendedAt is zero while the household is not suspended.
	SuspendedAt  time.Time
	OperatorNote string
}

// Suspended reports whether the operator has suspended the household.
func (l Listing) Suspended() bool { return !l.SuspendedAt.IsZero() }

// ListForOperator returns every household, oldest first, for the operator's
// list (ADR-00062).
func (s *Store) ListForOperator(ctx context.Context) ([]Listing, error) {
	return s.listForOperator(ctx, sql.NullInt64{})
}

// OperatorListing returns the one household's row of the operator's list,
// read alone rather than by listing every household. A household that does
// not exist is ErrNotFound.
func (s *Store) OperatorListing(ctx context.Context, householdID int64) (Listing, error) {
	out, err := s.listForOperator(ctx, sql.NullInt64{Int64: householdID, Valid: true})
	if err != nil {
		return Listing{}, err
	}
	if len(out) == 0 {
		return Listing{}, fmt.Errorf("%w: household %d", ErrNotFound, householdID)
	}
	return out[0], nil
}

// listForOperator reads the operator's list, of every household when id is
// NULL and of that household alone otherwise.
func (s *Store) listForOperator(ctx context.Context, id sql.NullInt64) ([]Listing, error) {
	since := s.now().UTC().Add(-RecentCostWindow).Format(llmCallTimeLayout)
	rows, err := s.q.ListForOperator(ctx, householddb.ListForOperatorParams{Since: since, ID: id})
	if err != nil {
		return nil, fmt.Errorf("list households for the operator: %w", err)
	}
	out := make([]Listing, 0, len(rows))
	for _, r := range rows {
		l, err := toListing(r)
		if err != nil {
			return nil, fmt.Errorf("household %d: %w", r.ID, err)
		}
		out = append(out, l)
	}
	return out, nil
}

// parseOptionalTime parses a nullable stored time; NULL is the zero time.
func parseOptionalTime(v sql.NullString) (time.Time, error) {
	if !v.Valid {
		return time.Time{}, nil
	}
	return parseTime(v.String)
}

func toListing(r householddb.ListForOperatorRow) (Listing, error) {
	created, err := parseTime(r.CreatedAt)
	if err != nil {
		return Listing{}, err
	}
	suspended, err := parseOptionalTime(r.SuspendedAt)
	if err != nil {
		return Listing{}, err
	}
	seen, err := parseOptionalTime(sql.NullString{String: r.LastSeenAt, Valid: r.LastSeenAt != ""})
	if err != nil {
		return Listing{}, err
	}
	return Listing{
		ID: r.ID, Name: r.Name, CreatedAt: created,
		FounderEmail: r.FounderEmail.String, FounderDisplayName: r.FounderDisplayName.String,
		Members: r.Members, Recipes: r.Recipes,
		RecentCost:   LLMCost{Micros: r.RecentCostMicros, Unpriced: r.RecentUnpriced, Calls: r.RecentCalls},
		LifetimeCost: LLMCost{Micros: r.LifetimeCostMicros, Unpriced: r.LifetimeUnpriced, Calls: r.LifetimeCalls},
		LastSeen:     seen, SuspendedAt: suspended, OperatorNote: r.OperatorNote,
	}, nil
}

// Rename sets the household's name under the rule a new household's name
// meets. A household that does not exist is ErrNotFound.
func (s *Store) Rename(ctx context.Context, householdID int64, name string) error {
	name, err := householdName(name)
	if err != nil {
		return err
	}
	n, err := s.q.RenameHousehold(ctx, householddb.RenameHouseholdParams{Name: name, ID: householdID})
	return affected(n, err, householdID, "rename")
}

// Suspend suspends the household (ADR-00062). Suspending one already
// suspended keeps the time it was first suspended.
func (s *Store) Suspend(ctx context.Context, householdID int64) error {
	n, err := s.q.SuspendHousehold(ctx, householddb.SuspendHouseholdParams{
		At: sql.NullString{String: s.stamp(), Valid: true}, ID: householdID,
	})
	return affected(n, err, householdID, "suspend")
}

// Unsuspend lifts the household's suspension; one not suspended is left as it
// is.
func (s *Store) Unsuspend(ctx context.Context, householdID int64) error {
	n, err := s.q.UnsuspendHousehold(ctx, householdID)
	return affected(n, err, householdID, "unsuspend")
}

// SetOperatorNote replaces the operator's note on the household. A browser
// sends a textarea's line breaks as CRLF, so they are stored as LF.
func (s *Store) SetOperatorNote(ctx context.Context, householdID int64, note string) error {
	note = strings.ReplaceAll(note, "\r\n", "\n")
	n, err := s.q.SetOperatorNote(ctx, householddb.SetOperatorNoteParams{Note: note, ID: householdID})
	return affected(n, err, householdID, "set the operator note of")
}

// affected turns an UPDATE of one household into the store's errors: a failed
// write is wrapped with what was being done, and no row is ErrNotFound.
func affected(n int64, err error, householdID int64, doing string) error {
	if err != nil {
		return fmt.Errorf("%s household %d: %w", doing, householdID, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: household %d", ErrNotFound, householdID)
	}
	return nil
}

// IsSuspended reports whether the household is suspended (ADR-00062): one read
// by primary key, cheap enough for every request. A household that does not
// exist is ErrNotFound.
func (s *Store) IsSuspended(ctx context.Context, householdID int64) (bool, error) {
	at, err := s.q.GetSuspendedAt(ctx, householdID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("%w: household %d", ErrNotFound, householdID)
	}
	if err != nil {
		return false, fmt.Errorf("read whether household %d is suspended: %w", householdID, err)
	}
	return at.Valid, nil
}

// RecordSeen sets the member's last_seen_at to at, unless it was already set
// within every before at, so concurrent processes and restarts still write a
// member at most once per interval. The membership middleware calls it behind
// its own throttle (ADR-00062). An email that is no member changes nothing.
func (s *Store) RecordSeen(ctx context.Context, email string, at time.Time, every time.Duration) error {
	e, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	_, err = s.q.RecordMemberSeen(ctx, householddb.RecordMemberSeenParams{
		At:    sql.NullString{String: at.UTC().Format(timeLayout), Valid: true},
		Email: e,
		Stale: sql.NullString{String: at.Add(-every).UTC().Format(timeLayout), Valid: true},
	})
	if err != nil {
		return fmt.Errorf("record that %s was seen: %w", e, err)
	}
	return nil
}
