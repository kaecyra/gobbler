package maintenance

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestHealthOfStates is ADR-00063 obligation 1 for the runner's side: every
// state, for a daily and an interval schedule, including a run inside the
// grace hour and one just past it.
func TestHealthOfStates(t *testing.T) {
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	daily, err := Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	hourly := every(t, time.Hour)
	run := func(outcome Outcome, finished time.Time) Run {
		return Run{Outcome: outcome, Started: finished.Add(-time.Minute), Finished: finished}
	}
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	okRun := func(d time.Duration) History {
		r := run(OutcomeOK, ago(d))
		return History{Recent: []Run{r}, LastSuccess: &r}
	}

	tests := []struct {
		name  string
		sched Schedule
		hist  History
		want  State
		last  time.Time
	}{
		{"never", daily, History{}, StateNever, time.Time{}},
		{"daily ok", daily, okRun(9 * time.Hour), StateOK, ago(9 * time.Hour)},
		{"daily inside the grace hour", daily, okRun(24*time.Hour + 59*time.Minute), StateOK, ago(24*time.Hour + 59*time.Minute)},
		{"daily overdue", daily, okRun(25*time.Hour + time.Minute), StateOverdue, ago(25*time.Hour + time.Minute)},
		{"interval ok", hourly, okRun(30 * time.Minute), StateOK, ago(30 * time.Minute)},
		{"interval inside the grace hour", hourly, okRun(2 * time.Hour), StateOK, ago(2 * time.Hour)},
		{"interval overdue", hourly, okRun(2*time.Hour + time.Minute), StateOverdue, ago(2*time.Hour + time.Minute)},
		{
			"failed keeps the last success", daily,
			func() History {
				good, bad := run(OutcomeOK, ago(30*time.Hour)), run(OutcomeFailed, ago(time.Hour))
				return History{Recent: []Run{bad, good}, LastSuccess: &good}
			}(),
			StateFailed, ago(30 * time.Hour),
		},
		{
			"failed before any success", hourly,
			func() History { bad := run(OutcomeFailed, ago(time.Minute)); return History{Recent: []Run{bad}} }(),
			StateFailed, time.Time{},
		},
		{
			"failed wins over overdue", hourly,
			func() History { bad := run(OutcomeFailed, ago(10*time.Hour)); return History{Recent: []Run{bad}} }(),
			StateFailed, time.Time{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := healthOf(Task{Name: "task", Schedule: tc.sched}, tc.hist, now)
			if got.State != tc.want || !got.LastSuccess.Equal(tc.last) {
				t.Fatalf("health = %+v, want %s with last success %v", got, tc.want, tc.last)
			}
		})
	}
}

// Health reads each task's runs from the store, in registration order, as of
// the runner's clock.
func TestRunnerHealthReadsRecordedRuns(t *testing.T) {
	boom := errors.New("boom")
	h := start(t, []Task{
		{Name: "good", Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) { return Result{}, nil }},
		{Name: "bad", Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) { return Result{}, boom }},
	})
	h.clock.idle(t)
	got, err := h.runner.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "good" || got[0].State != StateOK || got[0].LastSuccess.IsZero() ||
		got[1].Name != "bad" || got[1].State != StateFailed || !got[1].LastSuccess.IsZero() {
		t.Fatalf("health = %+v, want good ok with a last success, then bad failed with none", got)
	}
	h.clock.advance(3*time.Hour + time.Minute)
	got, err = h.runner.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got[0].State != StateOverdue || got[1].State != StateFailed {
		t.Fatalf("three hours on, health = %+v, want good overdue and bad still failed", got)
	}
}
