package maintenance

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/kaecyra/gobbler/internal/randcode"
)

// ErrUnknownTask is returned (wrapped) by RunNow for a name no task has.
var ErrUnknownTask = errors.New("no such maintenance task")

// runIDLength is the length of a run_id: base62, enough that two runs never
// share one in the retention window.
const runIDLength = 12

// Pusher reports a run's outcome to a task's monitor. *Kuma satisfies it.
type Pusher interface {
	// Push reports the outcome when the task has a monitor, and returns
	// whether it had one.
	Push(ctx context.Context, task string, outcome Outcome, msg string, took time.Duration) (bool, error)
}

// Runner runs the tasks, one at a time. Create it with NewRunner, then Start
// it; Stop it before the database closes.
type Runner struct {
	tasks []Task
	store *Store
	push  Pusher
	log   *slog.Logger
	now   func() time.Time
	after func(d time.Duration) <-chan time.Time
	newID func() (string, error)

	// wake tells the loop a Run now was asked for.
	wake chan struct{}

	mu sync.Mutex
	// pending are the tasks Run now has queued.
	pending map[string]bool
	// running is the task running now; empty when none is.
	running string
	stop    func()
}

// Option changes a Runner from its defaults.
type Option func(*Runner)

// WithPusher reports each run's outcome through p.
func WithPusher(p Pusher) Option { return func(r *Runner) { r.push = p } }

// WithLogger logs to l instead of slog.Default().
func WithLogger(l *slog.Logger) Option { return func(r *Runner) { r.log = l } }

// WithClock replaces the clock: now tells the time, and after returns a
// channel that receives once d has passed. For tests.
func WithClock(now func() time.Time, after func(d time.Duration) <-chan time.Time) Option {
	return func(r *Runner) { r.now, r.after = now, after }
}

// NewRunner returns a runner of tasks that records into store. Task names must
// be unique.
func NewRunner(store *Store, tasks []Task, opts ...Option) (*Runner, error) {
	seen := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		if err := t.validate(); err != nil {
			return nil, err
		}
		if seen[t.Name] {
			return nil, fmt.Errorf("task %s is registered twice", t.Name)
		}
		seen[t.Name] = true
	}
	r := &Runner{
		tasks: slices.Clone(tasks), store: store, log: slog.Default(),
		now: time.Now, after: time.After,
		newID:   func() (string, error) { return randcode.New(rand.Reader, runIDLength) },
		wake:    make(chan struct{}, 1),
		pending: map[string]bool{},
		stop:    func() {},
	}
	for _, o := range opts {
		o(r)
	}
	return r, nil
}

// Start runs the schedule in the background until ctx ends or Stop is called.
// Call it once.
func (r *Runner) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.loop(ctx)
	}()
	r.mu.Lock()
	r.stop = func() { cancel(); <-done }
	r.mu.Unlock()
}

// Stop ends the schedule and waits for a run in progress, so the database can
// close. The run's context is cancelled; it is recorded as it ends.
func (r *Runner) Stop() {
	r.mu.Lock()
	stop := r.stop
	r.mu.Unlock()
	stop()
}

// RunNow queues a run of the task. It runs once the run in progress, if any,
// ends; asking again before it starts queues nothing more.
func (r *Runner) RunNow(task string) error {
	if !slices.ContainsFunc(r.tasks, func(t Task) bool { return t.Name == task }) {
		return fmt.Errorf("%w: %q", ErrUnknownTask, task)
	}
	r.mu.Lock()
	r.pending[task] = true
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default: // the loop has a wake-up waiting already
	}
	return nil
}

// Tasks are the tasks' names, in registration order.
func (r *Runner) Tasks() []string {
	names := make([]string, len(r.tasks))
	for i, t := range r.tasks {
		names[i] = t.Name
	}
	return names
}

// Status is a task as the Deployment page shows it.
type Status struct {
	Name     string
	Schedule string
	// Running is true while the task runs, Queued while a Run now waits.
	Running, Queued bool
	History
}

// Overview returns every task in registration order with its latest recent
// runs and its last success.
func (r *Runner) Overview(ctx context.Context, recent int) ([]Status, error) {
	if len(r.tasks) == 0 {
		return nil, nil
	}
	hist, err := r.store.Histories(ctx, r.Tasks(), recent)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Status, len(r.tasks))
	for i, t := range r.tasks {
		out[i] = Status{
			Name: t.Name, Schedule: t.Schedule.String(),
			Running: r.running == t.Name, Queued: r.pending[t.Name],
			History: hist[t.Name],
		}
	}
	return out, nil
}

func (r *Runner) loop(ctx context.Context) {
	next := make([]time.Time, len(r.tasks))
	start := r.now()
	for i, t := range r.tasks {
		next[i] = t.Schedule.first(start)
	}
	for {
		for ctx.Err() == nil {
			i, ok := r.take(next)
			if !ok {
				break
			}
			started := r.runOne(ctx, r.tasks[i])
			if !next[i].After(started) {
				next[i] = r.tasks[i].Schedule.next(r.now())
			}
		}
		if ctx.Err() != nil {
			return
		}
		var timer <-chan time.Time
		if len(next) > 0 {
			timer = r.after(max(slices.MinFunc(next, func(a, b time.Time) int { return a.Compare(b) }).Sub(r.now()), 0))
		}
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-timer:
		}
	}
}

// take picks the task to run next and marks it running: the first one Run now
// queued, in registration order, or else the one due earliest. It reports
// false when none is ready.
func (r *Runner) take(next []time.Time) (int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pick := -1
	for i, t := range r.tasks {
		if r.pending[t.Name] {
			delete(r.pending, t.Name)
			pick = i
			break
		}
	}
	if pick < 0 {
		now := r.now()
		for i := range r.tasks {
			if !next[i].After(now) && (pick < 0 || next[i].Before(next[pick])) {
				pick = i
			}
		}
	}
	if pick < 0 {
		return 0, false
	}
	r.running = r.tasks[pick].Name
	return pick, true
}

// runOne runs t, logs and records the run, prunes old runs and pushes the
// outcome, and returns when the run started.
func (r *Runner) runOne(ctx context.Context, t Task) time.Time {
	defer func() {
		r.mu.Lock()
		r.running = ""
		r.mu.Unlock()
	}()
	started := r.now()
	id, err := r.newID()
	if err != nil {
		r.log.ErrorContext(ctx, "maintenance run skipped: no run id", "task", t.Name, "error", err.Error())
		return started
	}
	r.log.InfoContext(ctx, "maintenance run started", "task", t.Name, "run_id", id)
	res, err := call(ctx, t)
	finished := r.now()
	run := Run{ID: id, Task: t.Name, Started: started, Finished: finished, Outcome: OutcomeOK, Summary: res.Summary, Counts: res.Counts}
	if err != nil {
		run.Outcome, run.Error, run.Summary, run.Counts = OutcomeFailed, err.Error(), "", nil
		if run.Error == "" {
			// A failed run always carries its error; the table insists.
			run.Error = "the task failed without saying why"
		}
	}
	took := finished.Sub(started)
	attrs := []any{"task", t.Name, "run_id", id, "outcome", string(run.Outcome), "duration_ms", took.Milliseconds(), countsAttr(run.Counts)}
	if err != nil {
		r.log.ErrorContext(ctx, "maintenance run failed", append(attrs, "error", err.Error())...)
	} else {
		r.log.InfoContext(ctx, "maintenance run finished", attrs...)
	}

	// A run cut short by shutdown is still recorded, as failed.
	rec := context.WithoutCancel(ctx)
	if err := r.store.Record(rec, run); err != nil {
		r.log.ErrorContext(ctx, "maintenance run not recorded", "task", t.Name, "run_id", id, "error", err.Error())
	}
	if n, err := r.store.Prune(rec, finished); err != nil {
		r.log.ErrorContext(ctx, "prune maintenance runs failed; trying again after the next run", "error", err.Error())
	} else if n > 0 {
		r.log.DebugContext(ctx, "pruned maintenance runs", "deleted", n)
	}

	if r.push != nil {
		msg := run.Summary
		if msg == "" {
			msg = string(run.Outcome)
		}
		// The push reports the run; it never changes the run's outcome.
		if _, err := r.push.Push(ctx, t.Name, run.Outcome, msg, took); err != nil {
			r.log.WarnContext(ctx, "uptime kuma push failed", "task", t.Name, "run_id", id, "error", err.Error())
		}
	}
	return started
}

// call runs t, turning a panic into an error so one broken task cannot take
// the server down.
func call(ctx context.Context, t Task) (res Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("task panicked: %v", p)
		}
	}()
	return t.Run(ctx)
}

// countsAttr is the counts as one group, in name order, so they cannot collide
// with the line's own keys.
func countsAttr(counts map[string]int64) slog.Attr {
	attrs := make([]any, 0, len(counts))
	for _, k := range slices.Sorted(maps.Keys(counts)) {
		attrs = append(attrs, slog.Int64(k, counts[k]))
	}
	return slog.Group("counts", attrs...)
}
