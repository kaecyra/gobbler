package maintenance

import (
	"context"
	"fmt"
	"time"
)

// HealthGrace is how long past its period a task may go without finishing a
// run before it is overdue.
const HealthGrace = time.Hour

// State is where a task stands, as the health check reports it (ADR-00063).
type State string

// The states a task can be in. "unknown", for runs that could not be read, is
// the health check's to report: there is no task state to name then.
const (
	// StateOK: the last run succeeded and finished within the task's period
	// plus HealthGrace.
	StateOK State = "ok"
	// StateFailed: the last run failed.
	StateFailed State = "failed"
	// StateOverdue: the last run succeeded, but longer ago than the task's
	// period plus HealthGrace, so the runner is not running the task.
	StateOverdue State = "overdue"
	// StateNever: no run is recorded.
	StateNever State = "never"
)

// TaskHealth is one task's state, with the end of its last successful run.
type TaskHealth struct {
	Name  string
	State State
	// LastSuccess is when the last successful run finished; zero when none has.
	LastSuccess time.Time
}

// Health returns every task's state, in registration order, as of the
// runner's clock.
func (r *Runner) Health(ctx context.Context) ([]TaskHealth, error) {
	hist, err := r.store.Histories(ctx, r.Tasks(), 1)
	if err != nil {
		return nil, fmt.Errorf("read maintenance health: %w", err)
	}
	now := r.now()
	out := make([]TaskHealth, len(r.tasks))
	for i, t := range r.tasks {
		out[i] = healthOf(t, hist[t.Name], now)
	}
	return out, nil
}

// healthOf is t's state given its history, as of now. History.Recent holds at
// least the last run.
func healthOf(t Task, h History, now time.Time) TaskHealth {
	th := TaskHealth{Name: t.Name}
	if h.LastSuccess != nil {
		th.LastSuccess = h.LastSuccess.Finished
	}
	switch {
	case len(h.Recent) == 0:
		th.State = StateNever
	case h.Recent[0].Outcome == OutcomeFailed:
		th.State = StateFailed
	case now.Sub(h.Recent[0].Finished) > t.Schedule.period()+HealthGrace:
		th.State = StateOverdue
	default:
		th.State = StateOK
	}
	return th
}
