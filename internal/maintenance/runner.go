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
	// pending are the tasks Run now has queued, each with the callers
	// RunWait has waiting for that run; a queued task with none has an empty
	// slice.
	pending map[string][]chan<- Run
	// running is the task running now; empty when none is.
	running string
	// done is closed when the loop has exited, so a waiter stops waiting.
	done chan struct{}
	stop func()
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
		pending: map[string][]chan<- Run{},
		done:    make(chan struct{}),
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
	go func() {
		defer close(r.done)
		r.loop(ctx)
	}()
	r.mu.Lock()
	r.stop = func() { cancel(); <-r.done }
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
	return r.queue(task, nil)
}

// ErrStopped is returned (wrapped) by RunWait when the runner stopped before
// the run it waited for ended.
var ErrStopped = errors.New("the maintenance runner has stopped")

// RunWait queues a run of the task as RunNow does, and waits for that run to
// end. It returns the run as recorded; a run that failed is a Run with
// OutcomeFailed, not an error. The error is for a run that could not be
// waited for: an unknown task, a runner that stopped, or ctx ending first,
// which leaves the run queued or running.
func (r *Runner) RunWait(ctx context.Context, task string) (Run, error) {
	ch := make(chan Run, 1)
	if err := r.queue(task, ch); err != nil {
		return Run{}, err
	}
	select {
	case run := <-ch:
		return run, nil
	case <-ctx.Done():
		return Run{}, fmt.Errorf("wait for %s: %w", task, ctx.Err())
	case <-r.done:
		return Run{}, fmt.Errorf("wait for %s: %w", task, ErrStopped)
	}
}

// queue marks the task pending, with waiter among those told when the run
// ends unless it is nil, and wakes the loop.
func (r *Runner) queue(task string, waiter chan<- Run) error {
	if !slices.ContainsFunc(r.tasks, func(t Task) bool { return t.Name == task }) {
		return fmt.Errorf("%w: %q", ErrUnknownTask, task)
	}
	r.mu.Lock()
	waiters := r.pending[task]
	if waiters == nil {
		waiters = []chan<- Run{}
	}
	if waiter != nil {
		waiters = append(waiters, waiter)
	}
	r.pending[task] = waiters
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
	Label    string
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
			Name: t.Name, Label: t.label(), Schedule: t.Schedule.String(),
			Running: r.running == t.Name, Queued: r.pending[t.Name] != nil,
			History: hist[t.Name],
		}
	}
	return out, nil
}

func (r *Runner) loop(ctx context.Context) {
	next := make([]time.Time, len(r.tasks))
	// retrying marks a task whose next run is a retry after a failure, so a
	// success in between puts it back on its schedule.
	retrying := make([]bool, len(r.tasks))
	start := r.now()
	for i, t := range r.tasks {
		next[i] = t.Schedule.first(start)
	}
	for {
		for ctx.Err() == nil {
			i, waiters, ok := r.take(next)
			if !ok {
				break
			}
			run, pending := r.runOne(ctx, r.tasks[i])
			for _, w := range waiters {
				w <- run // buffered, one run per waiter
			}
			next[i], retrying[i] = r.tasks[i].after(run, pending, next[i], retrying[i], r.now())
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

// after is when t is due next once run has ended at now. pending is whether
// the run's Result said its work is not done yet; due is when the task was due
// before the run, retrying whether that was a retry. A run that was due moves
// the task on to its next scheduled time. A run that failed or is pending,
// for a task with a RetryAfter, brings it forward to the retry, whether the
// run was due or asked for with Run now. A run that is done puts a retrying
// task back on its schedule.
func (t Task) after(run Run, pending bool, due time.Time, retrying bool, now time.Time) (time.Time, bool) {
	if (run.Outcome == OutcomeFailed || pending) && t.RetryAfter > 0 {
		retry := now.Add(t.RetryAfter)
		if !due.After(run.Started) || retry.Before(due) {
			return retry, true
		}
		return due, retrying
	}
	if !due.After(run.Started) || retrying {
		return t.Schedule.next(now), false
	}
	return due, false
}

// take picks the task to run next and marks it running: the first one Run now
// queued, in registration order, with the callers waiting for it, or else the
// one due earliest. It reports false when none is ready.
func (r *Runner) take(next []time.Time) (int, []chan<- Run, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pick := -1
	var waiters []chan<- Run
	for i, t := range r.tasks {
		if w, ok := r.pending[t.Name]; ok {
			delete(r.pending, t.Name)
			pick, waiters = i, w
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
		return 0, nil, false
	}
	r.running = r.tasks[pick].Name
	return pick, waiters, true
}

// runOne runs t, logs and records the run, prunes old runs and pushes the
// outcome, and returns the run and whether its Result was Pending.
func (r *Runner) runOne(ctx context.Context, t Task) (Run, bool) {
	defer func() {
		r.mu.Lock()
		r.running = ""
		r.mu.Unlock()
	}()
	started := r.now()
	id, err := r.newID()
	if err != nil {
		r.log.ErrorContext(ctx, "maintenance run skipped: no run id", "task", t.Name, "error", err.Error())
		return Run{Task: t.Name, Started: started, Finished: started, Outcome: OutcomeFailed, Error: "the run was skipped: " + err.Error()}, false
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
	return run, run.Outcome == OutcomeOK && res.Pending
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
