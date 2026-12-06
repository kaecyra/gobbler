package maintenance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/kaecyra/gobbler/internal/settings"
)

// KumaIntegration is the integration name a task's Uptime Kuma push URL is
// stored under; the field is the task's name (KumaField).
const KumaIntegration = "uptime_kuma"

// KumaField is where task's push URL is stored.
func KumaField(task string) settings.Field {
	return settings.Field{Integration: KumaIntegration, Name: task}
}

// kumaTimeout bounds one push, so a monitor that does not answer cannot hold
// the runner and the tasks waiting behind it.
const kumaTimeout = 10 * time.Second

// ValidatePushURL checks that raw is an absolute http or https URL, the shape
// of an Uptime Kuma push URL. The error never contains raw: it holds a token.
func ValidatePushURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("the push URL must be an http or https address")
	}
	return nil
}

// SecretReader reads a sealed setting. *settings.Store satisfies it.
type SecretReader interface {
	Secret(ctx context.Context, f settings.Field) (string, error)
}

// Kuma pushes run outcomes to Uptime Kuma push monitors. Create it with
// NewKuma.
type Kuma struct {
	secrets SecretReader
	client  *http.Client
}

// NewKuma returns a pusher that reads each task's push URL from secrets.
// client nil uses one with kumaTimeout.
func NewKuma(secrets SecretReader, client *http.Client) *Kuma {
	if client == nil {
		client = &http.Client{Timeout: kumaTimeout}
	}
	return &Kuma{secrets: secrets, client: client}
}

// Push calls the task's push URL, when one is set, with status up for an ok
// run and down for a failed one, msg, and the run's duration as ping in
// milliseconds. Query parameters already on the URL (Uptime Kuma's own
// defaults) are replaced. It reports whether a URL was set. An error never
// contains the URL, which holds the monitor's token.
func (k *Kuma) Push(ctx context.Context, task string, outcome Outcome, msg string, took time.Duration) (bool, error) {
	raw, err := k.secrets.Secret(ctx, KumaField(task))
	switch {
	case errors.Is(err, settings.ErrUnset):
		return false, nil
	case err != nil:
		// Unreadable included: the start-up log names it, and the page marks it.
		return true, fmt.Errorf("read push URL: %w", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return true, errors.New("the stored push URL cannot be parsed")
	}
	status := "up"
	if outcome != OutcomeOK {
		status = "down"
	}
	q := u.Query()
	q.Set("status", status)
	q.Set("msg", msg)
	q.Set("ping", strconv.FormatInt(took.Milliseconds(), 10))
	u.RawQuery = q.Encode()
	ctx, cancel := context.WithTimeout(ctx, kumaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return true, errors.New("the stored push URL cannot be requested")
	}
	resp, err := k.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			// url.Error repeats the URL, token and all.
			err = ue.Err
		}
		return true, fmt.Errorf("push to uptime kuma: %w", err)
	}
	// The body is Uptime Kuma's {"ok":...}; the status says the same, so it
	// is not read. A failed close loses nothing the push needed.
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return true, fmt.Errorf("push to uptime kuma: status %d", resp.StatusCode)
	}
	return true, nil
}
