package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/web/layout"
	"github.com/kaecyra/gobbler/internal/web/nonmember"
)

// memberLookup finds the household of a verified email, whether it is
// suspended, and records that a member was seen. *apihouseholds.Store
// satisfies it.
type memberLookup interface {
	ForEmail(ctx context.Context, email string) (apihouseholds.Household, error)
	// IsSuspended reports whether the household is suspended (ADR-00062). It
	// is read on every member request and never cached, so lifting a
	// suspension takes effect on the next request.
	IsSuspended(ctx context.Context, householdID int64) (bool, error)
	// RecordSeen sets the member's last_seen_at to at unless it was set
	// within every before it (ADR-00062).
	RecordSeen(ctx context.Context, email string, at time.Time, every time.Duration) error
}

// seenEvery is how often a member's last_seen_at is written at most: the
// operator's household list needs the day a household was last used, not the
// request (ADR-00062).
const seenEvery = time.Hour

// seenThrottle keeps a busy session from writing last_seen_at on every
// request: it remembers, per member, when this process last wrote it. The
// conditional write behind it holds the interval across processes and
// restarts; this only keeps the database out of most requests. The map holds
// one entry per member who has made a request, which the one-household-per-
// person rule keeps to the deployment's member count.
type seenThrottle struct {
	now func() time.Time
	mu  sync.Mutex
	at  map[string]time.Time
}

func newSeenThrottle(now func() time.Time) *seenThrottle {
	return &seenThrottle{now: now, at: map[string]time.Time{}}
}

// record writes the member's last_seen_at unless this process did within
// seenEvery. A failed write is logged and forgotten, so the next request
// tries again; it never fails the request, because last_seen_at only informs
// the operator's list and a member must not lose a page to it.
func (t *seenThrottle) record(ctx context.Context, members memberLookup, email string) {
	now := t.now()
	t.mu.Lock()
	last, ok := t.at[email]
	if ok && now.Sub(last) < seenEvery {
		t.mu.Unlock()
		return
	}
	t.at[email] = now
	t.mu.Unlock()
	if err := members.RecordSeen(ctx, email, now, seenEvery); err != nil {
		slog.ErrorContext(ctx, "record member last seen; the request goes on", "error", err.Error())
		t.mu.Lock()
		if t.at[email].Equal(now) {
			delete(t.at, email)
		}
		t.mu.Unlock()
	}
}

// membership decides admission, after the identity middleware has verified
// the identity. It is the only lock, since any email that can authenticate
// gets an identity (ADR-00018, ADR-00030), so it fails closed: a request with
// no verified identity, or whose membership cannot be read, never reaches a
// handler, unless its path is public (ADR-00029). What it admits is
// layout.Admits, the rule the nav also reads; a member's request carries its
// household.
//
// A member's request also records that the member was seen, at most once an
// hour per member (seenThrottle).
//
// A member of a suspended household (ADR-00062) is admitted as a non-member
// is, with no household on the request: their profile, sign-out and, for an
// operator, the operator pages still open. Every other page answers with the
// suspended page (nonmember.WithSuspended).
func membership(members memberLookup, ops config.Operator) func(http.Handler) http.Handler {
	return membershipAt(members, ops, newSeenThrottle(time.Now))
}

// membershipAt is membership with the throttle that records members as seen,
// so a test can run it on a clock of its own.
func membershipAt(members memberLookup, ops config.Operator, seen *seenThrottle) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The health check is public, and it must answer whatever the
			// state of the database or the identity on the request, so it
			// skips the membership lookup entirely.
			if r.URL.Path == HealthPath {
				next.ServeHTTP(w, r)
				return
			}
			// chi routes the raw path, so "/operator/settings/../../recipes" is
			// dispatched into the /operator/settings mount while its cleaned
			// form "/recipes" names no operator page.
			// No page lives behind a dot segment, so refuse one before any
			// admission decision, whoever asks, and the rule below can read
			// the path as written.
			if hasDotSegment(r) {
				layout.WriteError(w, r, fmt.Errorf("dot segment in %q: %w", r.URL.Path, layout.ErrNotFound))
				return
			}
			if bearerRequest(r) {
				admitBearer(members, ops, seen, next, w, r)
				return
			}
			email, ok := auth.EmailFromContext(r.Context())
			if !ok {
				// No identity: the identity middleware let the request through
				// only because its path is public (ADR-00029). Check that
				// again, on both forms of the path, rather than trust it.
				if layout.IsPublic(r.URL.Path) && layout.IsPublic(r.URL.EscapedPath()) {
					next.ServeHTTP(w, r)
					return
				}
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			operator := ops.IsOperator(email)
			if operator {
				// Presentation only: the nav shows operator links. The checks
				// below stay the lock.
				r = r.WithContext(layout.WithOperator(r.Context()))
			}

			h, err := members.ForEmail(r.Context(), email)
			member := err == nil
			switch {
			case member:
				seen.record(r.Context(), members, email)
				suspended, serr := members.IsSuspended(r.Context(), h.ID)
				if serr != nil {
					layout.WriteError(w, r, serr)
					return
				}
				if suspended {
					member = false
					r = r.WithContext(nonmember.WithSuspended(r.Context()))
					break
				}
				r = r.WithContext(apihouseholds.WithContext(r.Context(), h))
			case errors.Is(err, apihouseholds.ErrNotFound), errors.Is(err, apihouseholds.ErrInvalid):
				// ErrInvalid is an identity that is not a plain address, which
				// cannot be a member.
			default:
				layout.WriteError(w, r, err)
				return
			}

			switch {
			case admits(r, member, operator):
				next.ServeHTTP(w, r)
			case member:
				// A member is refused only an operator page.
				layout.Render(w, r, http.StatusForbidden, layout.ErrorPage(http.StatusForbidden, "This page is for the operator."))
			default:
				nonmember.Refuse(w, r)
			}
		})
	}
}

// admits applies layout.Admits to the request's decoded and escaped paths and
// admits only what both forms allow, so an encoding cannot carry a request past
// the operator check.
func admits(r *http.Request, member, operator bool) bool {
	return layout.Admits(r.URL.Path, member, operator) && layout.Admits(r.URL.EscapedPath(), member, operator)
}

// hasDotSegment reports whether the request path has a "." or ".." segment,
// in its decoded form or as sent (so "%2e%2e" is caught either way).
func hasDotSegment(r *http.Request) bool {
	for _, p := range []string{r.URL.Path, r.URL.EscapedPath()} {
		if slices.ContainsFunc(strings.Split(p, "/"), func(seg string) bool {
			return seg == "." || seg == ".." || strings.EqualFold(seg, "%2e") || strings.EqualFold(seg, "%2e%2e") ||
				strings.EqualFold(seg, ".%2e") || strings.EqualFold(seg, "%2e.")
		}) {
			return true
		}
	}
	return false
}

// devSeeded is the member lookup under the dev bypass. Before its first lookup
// it gives the dev identities something to be a member of: DevEmail in one
// household and DevOtherEmail in another. Only the bypass uses it, and the
// bypass exists only on a loopback listener (ADR-00003), so a deployment
// with sign-in never has these members. Seeding waits for the first request,
// not for construction, so building the router (the e2e route lister does)
// needs no migrated database; a failed seed is retried by the next request and
// fails the one that hit it.
type devSeeded struct {
	store *apihouseholds.Store
	mu    sync.Mutex
	done  bool
}

func (d *devSeeded) ForEmail(ctx context.Context, email string) (apihouseholds.Household, error) {
	if err := d.seed(ctx); err != nil {
		return apihouseholds.Household{}, err
	}
	return d.store.ForEmail(ctx, email)
}

func (d *devSeeded) IsSuspended(ctx context.Context, householdID int64) (bool, error) {
	return d.store.IsSuspended(ctx, householdID)
}

func (d *devSeeded) RecordSeen(ctx context.Context, email string, at time.Time, every time.Duration) error {
	return d.store.RecordSeen(ctx, email, at, every)
}

func (d *devSeeded) seed(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.done {
		return nil
	}
	if err := d.store.Seed(ctx, "Dev household", auth.DevEmail); err != nil {
		return fmt.Errorf("seed dev household: %w", err)
	}
	if err := d.store.Seed(ctx, "Other household", auth.DevOtherEmail); err != nil {
		return fmt.Errorf("seed other dev household: %w", err)
	}
	d.done = true
	return nil
}
