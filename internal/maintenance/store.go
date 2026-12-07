package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/maintenance/maintenancedb"
)

// RetainRuns is how long a run's row is kept. The runner deletes older rows
// after each run.
const RetainRuns = 90 * 24 * time.Hour

// MaxErrorBytes bounds a recorded error, so one runaway message cannot fill
// the table.
const MaxErrorBytes = 1000

// timeFormat is how times are stored: UTC, fixed width, so text comparison
// orders them.
const timeFormat = "2006-01-02T15:04:05Z"

func stamp(t time.Time) string { return t.UTC().Format(timeFormat) }

// Outcome is how a run ended.
type Outcome string

// The outcomes a run can have.
const (
	OutcomeOK     Outcome = "ok"
	OutcomeFailed Outcome = "failed"
)

// Run is one recorded run of a task.
type Run struct {
	// ID is the run_id the run's log lines carry.
	ID       string
	Task     string
	Started  time.Time
	Finished time.Time
	Outcome  Outcome
	Summary  string
	Counts   map[string]int64
	// Error is why the run failed; empty when it did not.
	Error string
}

// Store keeps the maintenance runs. Create it with NewStore.
type Store struct {
	db *sql.DB
	q  *maintenancedb.Queries
}

// NewStore returns a store over d.
func NewStore(d *sql.DB) *Store {
	return &Store{db: d, q: maintenancedb.New(d)}
}

// Record stores r.
func (s *Store) Record(ctx context.Context, r Run) error {
	counts := r.Counts
	if counts == nil {
		counts = map[string]int64{}
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		return fmt.Errorf("encode counts of %s run %s: %w", r.Task, r.ID, err)
	}
	return db.WithTx(ctx, s.db, s.q, func(q *maintenancedb.Queries, _ *sql.Tx) error {
		err := q.InsertRun(ctx, maintenancedb.InsertRunParams{
			RunID: r.ID, Task: r.Task, StartedAt: stamp(r.Started), FinishedAt: stamp(r.Finished),
			Outcome: string(r.Outcome), Summary: r.Summary, Counts: string(encoded), Error: truncate(r.Error, MaxErrorBytes),
		})
		return db.WrapWrite(fmt.Sprintf("record %s run %s", r.Task, r.ID), err, nil)
	})
}

// Prune deletes the runs that started more than RetainRuns before now, and
// returns how many.
func (s *Store) Prune(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := db.WithTx(ctx, s.db, s.q, func(q *maintenancedb.Queries, _ *sql.Tx) error {
		var err error
		n, err = q.PruneRuns(ctx, stamp(now.Add(-RetainRuns)))
		return db.WrapWrite("prune maintenance runs", err, nil)
	})
	return n, err
}

// History is what is recorded about one task.
type History struct {
	// Recent are the latest runs, newest first.
	Recent []Run
	// LastSuccess is the latest run that ended ok; nil when none has.
	LastSuccess *Run
	// LastFailure is the latest run that failed; nil when none has.
	LastFailure *Run
}

// Histories reads the latest recent runs and the last success of each task,
// from one snapshot.
func (s *Store) Histories(ctx context.Context, tasks []string, recent int) (map[string]History, error) {
	out := make(map[string]History, len(tasks))
	err := db.WithReadTx(ctx, s.db, s.q, func(q *maintenancedb.Queries, _ *sql.Tx) error {
		for _, task := range tasks {
			rows, err := q.RecentRuns(ctx, maintenancedb.RecentRunsParams{Task: task, Limit: int64(recent)})
			if err != nil {
				return fmt.Errorf("read recent runs of %s: %w", task, err)
			}
			var h History
			for _, row := range rows {
				r, err := runOf(row)
				if err != nil {
					return err
				}
				h.Recent = append(h.Recent, r)
			}
			success, err := q.LastSuccess(ctx, task)
			if h.LastSuccess, err = optionalRun(maintenancedb.RecentRunsRow(success), err); err != nil {
				return fmt.Errorf("read last success of %s: %w", task, err)
			}
			failure, err := q.LastFailure(ctx, task)
			if h.LastFailure, err = optionalRun(maintenancedb.RecentRunsRow(failure), err); err != nil {
				return fmt.Errorf("read last failure of %s: %w", task, err)
			}
			out[task] = h
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// History reads the latest recent runs, the last success and the last failure
// of one task.
func (s *Store) History(ctx context.Context, task string, recent int) (History, error) {
	hs, err := s.Histories(ctx, []string{task}, recent)
	if err != nil {
		return History{}, err
	}
	return hs[task], nil
}

// optionalRun is the run a query for at most one row read: nil when it found
// none.
func optionalRun(row maintenancedb.RecentRunsRow, err error) (*Run, error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	r, err := runOf(row)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func runOf(row maintenancedb.RecentRunsRow) (Run, error) {
	r := Run{ID: row.RunID, Task: row.Task, Outcome: Outcome(row.Outcome), Summary: row.Summary, Error: row.Error}
	var err error
	if r.Started, err = time.Parse(timeFormat, row.StartedAt); err != nil {
		return Run{}, fmt.Errorf("run %s: stored start %q: %w", row.RunID, row.StartedAt, err)
	}
	if r.Finished, err = time.Parse(timeFormat, row.FinishedAt); err != nil {
		return Run{}, fmt.Errorf("run %s: stored end %q: %w", row.RunID, row.FinishedAt, err)
	}
	if err := json.Unmarshal([]byte(row.Counts), &r.Counts); err != nil {
		return Run{}, fmt.Errorf("run %s: stored counts: %w", row.RunID, err)
	}
	return r, nil
}

// truncate cuts s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
