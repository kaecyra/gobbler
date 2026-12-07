package maintenance

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return d
}

func record(t *testing.T, s *Store, r Run) {
	t.Helper()
	if r.Finished.IsZero() {
		r.Finished = r.Started.Add(time.Second)
	}
	if r.Outcome == "" {
		r.Outcome = OutcomeOK
	}
	if err := s.Record(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

func TestPruneDeletesOnlyRunsOlderThanTheRetention(t *testing.T) {
	ctx := context.Background()
	s := NewStore(openDB(t))
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		id   string
		age  time.Duration
		kept bool
	}{
		{"older", RetainRuns + 24*time.Hour, false},
		{"just-older", RetainRuns + time.Second, false},
		{"at-the-limit", RetainRuns, true},
		{"newer", RetainRuns - 24*time.Hour, true},
		{"today", time.Hour, true},
	}
	for _, tc := range tests {
		record(t, s, Run{ID: tc.id, Task: "sweep", Started: now.Add(-tc.age)})
	}
	n, err := s.Prune(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("Prune deleted %d, want 2", n)
	}
	h, err := s.Histories(ctx, []string{"sweep"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for _, r := range h["sweep"].Recent {
		left[r.ID] = true
	}
	for _, tc := range tests {
		if left[tc.id] != tc.kept {
			t.Errorf("%s kept = %v, want %v", tc.id, left[tc.id], tc.kept)
		}
	}
}

func TestHistories(t *testing.T) {
	ctx := context.Background()
	s := NewStore(openDB(t))
	base := time.Date(2026, 6, 1, 3, 0, 0, 0, time.UTC)
	record(t, s, Run{ID: "a1", Task: "a", Started: base, Summary: "first", Counts: map[string]int64{"filled": 3}})
	record(t, s, Run{ID: "a2", Task: "a", Started: base.Add(time.Hour), Outcome: OutcomeFailed, Error: "boom"})
	record(t, s, Run{ID: "a3", Task: "a", Started: base.Add(2 * time.Hour), Outcome: OutcomeFailed, Error: strings.Repeat("é", MaxErrorBytes)})
	record(t, s, Run{ID: "b1", Task: "b", Started: base, Outcome: OutcomeFailed, Error: "nope"})

	h, err := s.Histories(ctx, []string{"a", "b", "c"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	a := h["a"]
	if len(a.Recent) != 2 || a.Recent[0].ID != "a3" || a.Recent[1].ID != "a2" {
		t.Fatalf("a recent = %+v, want a3 then a2", a.Recent)
	}
	if len(a.Recent[0].Error) > MaxErrorBytes+len("…") {
		t.Errorf("stored error is %d bytes, want it cut to %d", len(a.Recent[0].Error), MaxErrorBytes)
	}
	if a.LastSuccess == nil || a.LastSuccess.ID != "a1" || a.LastSuccess.Counts["filled"] != 3 || a.LastSuccess.Summary != "first" {
		t.Fatalf("a last success = %+v, want a1 with its counts", a.LastSuccess)
	}
	if !a.LastSuccess.Started.Equal(base) || !a.LastSuccess.Finished.Equal(base.Add(time.Second)) {
		t.Errorf("a1 times = %v..%v", a.LastSuccess.Started, a.LastSuccess.Finished)
	}
	if a.LastFailure == nil || a.LastFailure.ID != "a3" {
		t.Fatalf("a last failure = %+v, want a3", a.LastFailure)
	}
	if b := h["b"]; b.LastSuccess != nil || len(b.Recent) != 1 || b.Recent[0].Error != "nope" || b.LastFailure == nil || b.LastFailure.ID != "b1" {
		t.Fatalf("b = %+v, want one failed run and no success", b)
	}
	if c := h["c"]; c.LastSuccess != nil || c.LastFailure != nil || len(c.Recent) != 0 {
		t.Fatalf("c = %+v, want nothing", c)
	}
	one, err := s.History(ctx, "a", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Recent) != 0 || one.LastSuccess == nil || one.LastSuccess.ID != "a1" || one.LastFailure == nil || one.LastFailure.ID != "a3" {
		t.Fatalf("History(a, 0) = %+v, want no recent runs, a1 and a3", one)
	}
}

func TestRecordRefusesAFailedRunWithoutItsError(t *testing.T) {
	s := NewStore(openDB(t))
	err := s.Record(context.Background(), Run{ID: "x", Task: "a", Started: time.Now(), Finished: time.Now(), Outcome: OutcomeFailed})
	if err == nil {
		t.Fatal("want the table to refuse a failed run with no error")
	}
}
