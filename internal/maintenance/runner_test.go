package maintenance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock is the runner's clock. The loop's every wait is sent on waits, so
// a test that receives from it knows the loop is idle; fire ends the wait.
type fakeClock struct {
	mu    sync.Mutex
	t     time.Time
	waits chan time.Duration
	fire  chan time.Time
	// done is closed when the test ends, so a loop that goes idle again
	// while it stops does not wait for a receiver.
	done chan struct{}
}

func newClock(t time.Time) *fakeClock {
	return &fakeClock{t: t, waits: make(chan time.Duration), fire: make(chan time.Time), done: make(chan struct{})}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	select {
	case c.waits <- d:
	case <-c.done:
	}
	return c.fire
}

// idle waits for the loop to go idle and returns how long it means to wait.
func (c *fakeClock) idle(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.waits:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("the runner did not go idle")
		return 0
	}
}

// logBuffer is a log destination safe for the runner's goroutine.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// lines are the JSON log lines written so far.
func (l *logBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, s := range strings.Split(strings.TrimSpace(l.b.String()), "\n") {
		if s == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatalf("log line %q: %v", s, err)
		}
		out = append(out, m)
	}
	return out
}

func (l *logBuffer) find(t *testing.T, msg, task string) map[string]any {
	t.Helper()
	for _, m := range l.lines(t) {
		if m["msg"] == msg && m["task"] == task {
			return m
		}
	}
	t.Fatalf("no %q log line for %s in:\n%s", msg, task, l.b.String())
	return nil
}

func every(t *testing.T, d time.Duration) Schedule {
	t.Helper()
	s, err := Every(d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type harness struct {
	runner *Runner
	store  *Store
	clock  *fakeClock
	log    *logBuffer
}

func start(t *testing.T, tasks []Task, opts ...Option) harness {
	t.Helper()
	h := harness{store: NewStore(openDB(t)), clock: newClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)), log: &logBuffer{}}
	ids := 0
	opts = append([]Option{
		WithClock(h.clock.Now, h.clock.After),
		WithLogger(slog.New(slog.NewJSONHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		func(r *Runner) {
			r.newID = func() (string, error) { ids++; return "run" + string(rune('0'+ids)), nil }
		},
	}, opts...)
	r, err := NewRunner(h.store, tasks, opts...)
	if err != nil {
		t.Fatal(err)
	}
	h.runner = r
	r.Start(context.Background())
	t.Cleanup(r.Stop)
	t.Cleanup(func() { close(h.clock.done) }) // runs first
	return h
}

func (h harness) overview(t *testing.T) map[string]Status {
	t.Helper()
	sts, err := h.runner.Overview(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Status{}
	for _, s := range sts {
		out[s.Name] = s
	}
	return out
}

// TestDueTasksRunOneAfterTheOther is ADR-00061 obligation 3: two due tasks run
// one after the other, and a failed task records failed with its error and
// does not stop the next.
func TestDueTasksRunOneAfterTheOther(t *testing.T) {
	var mu sync.Mutex
	var events []string
	active, most := 0, 0
	task := func(name string, err error, counts map[string]int64) Task {
		return Task{Name: name, Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) {
			mu.Lock()
			active++
			most = max(most, active)
			events = append(events, name+" start")
			mu.Unlock()
			defer func() {
				mu.Lock()
				active--
				events = append(events, name+" end")
				mu.Unlock()
			}()
			if err != nil {
				return Result{}, err
			}
			return Result{Summary: name + " done", Counts: counts}, nil
		}}
	}
	h := start(t, []Task{
		task("first", errors.New("the disk is full"), nil),
		task("second", nil, map[string]int64{"deleted": 2, "expired": 1}),
	})

	if wait := h.clock.idle(t); wait != time.Hour {
		t.Fatalf("idle wait = %s, want an hour", wait)
	}
	mu.Lock()
	got := strings.Join(events, ", ")
	mu.Unlock()
	if want := "first start, first end, second start, second end"; got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
	if most != 1 {
		t.Fatalf("%d tasks ran at once, want 1", most)
	}

	ov := h.overview(t)
	first, second := ov["first"], ov["second"]
	if len(first.Recent) != 1 || first.Recent[0].Outcome != OutcomeFailed || first.Recent[0].Error != "the disk is full" || first.LastSuccess != nil {
		t.Fatalf("first = %+v, want one failed run with its error", first)
	}
	if len(second.Recent) != 1 || second.Recent[0].Outcome != OutcomeOK || second.Recent[0].Summary != "second done" || second.Recent[0].Counts["deleted"] != 2 {
		t.Fatalf("second = %+v, want one ok run with its summary and counts", second)
	}

	failed := h.log.find(t, "maintenance run failed", "first")
	if failed["level"] != "ERROR" || failed["error"] != "the disk is full" || failed["outcome"] != "failed" || failed["run_id"] == nil || failed["duration_ms"] == nil {
		t.Errorf("failed line = %v", failed)
	}
	finished := h.log.find(t, "maintenance run finished", "second")
	counts, _ := finished["counts"].(map[string]any)
	if finished["level"] != "INFO" || finished["outcome"] != "ok" || counts["deleted"] != float64(2) || counts["expired"] != float64(1) {
		t.Errorf("finished line = %v", finished)
	}
	h.log.find(t, "maintenance run started", "first")
	h.log.find(t, "maintenance run started", "second")

	// An hour on, both are due again.
	h.clock.advance(time.Hour)
	h.clock.fire <- h.clock.Now()
	h.clock.idle(t)
	ov = h.overview(t)
	if len(ov["first"].Recent) != 2 || len(ov["second"].Recent) != 2 {
		t.Fatalf("after an hour: first %d runs, second %d, want 2 each", len(ov["first"].Recent), len(ov["second"].Recent))
	}
}

// A task with RetryAfter is tried again that soon after a failed run,
// scheduled or asked for, and goes back to its schedule after a success.
func TestFailedRunIsRetriedAfterItsRetryInterval(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var runs atomic.Int32
	h := start(t, []Task{{Name: "sync", Schedule: every(t, 24*time.Hour), RetryAfter: time.Hour, Run: func(context.Context) (Result, error) {
		runs.Add(1)
		if fail.Load() {
			return Result{}, errors.New("offline")
		}
		return Result{}, nil
	}}})
	// The start-up run fails: the next is an hour away, not a day.
	if wait := h.clock.idle(t); wait != time.Hour {
		t.Fatalf("after a failed run the wait = %s, want an hour", wait)
	}
	// The retry fails too, and is retried an hour later again.
	h.clock.advance(time.Hour)
	h.clock.fire <- h.clock.Now()
	if wait := h.clock.idle(t); wait != time.Hour {
		t.Fatalf("after a failed retry the wait = %s, want an hour", wait)
	}
	// The next retry succeeds, and the task is back on its daily interval.
	fail.Store(false)
	h.clock.advance(time.Hour)
	h.clock.fire <- h.clock.Now()
	if wait := h.clock.idle(t); wait != 24*time.Hour {
		t.Fatalf("after a successful retry the wait = %s, want 24h", wait)
	}
	// A failed Run now brings the next run forward to the retry...
	fail.Store(true)
	if _, err := h.runner.RunWait(context.Background(), "sync"); err != nil {
		t.Fatal(err)
	}
	if wait := h.clock.idle(t); wait != time.Hour {
		t.Fatalf("after a failed Run now the wait = %s, want an hour", wait)
	}
	// ...and a successful one puts it back on the schedule.
	fail.Store(false)
	if _, err := h.runner.RunWait(context.Background(), "sync"); err != nil {
		t.Fatal(err)
	}
	if wait := h.clock.idle(t); wait != 24*time.Hour {
		t.Fatalf("after a successful Run now the wait = %s, want 24h", wait)
	}
	if n := runs.Load(); n != 5 {
		t.Fatalf("ran %d times, want 5", n)
	}
}

// A run whose result is Pending is recorded ok and brings the next run
// forward to RetryAfter, as a failure does; once a run is done the task is
// back on its schedule.
func TestPendingRunIsRecordedOkAndRunsAgainAfterTheRetry(t *testing.T) {
	var pending atomic.Bool
	pending.Store(true)
	h := start(t, []Task{{Name: "sync", Schedule: every(t, 24*time.Hour), RetryAfter: time.Hour, Run: func(context.Context) (Result, error) {
		return Result{Summary: "not yet", Pending: pending.Load()}, nil
	}}})
	if wait := h.clock.idle(t); wait != time.Hour {
		t.Fatalf("after a pending run the wait = %s, want an hour", wait)
	}
	if r := h.overview(t)["sync"]; len(r.Recent) != 1 || r.Recent[0].Outcome != OutcomeOK || r.LastSuccess == nil {
		t.Fatalf("pending run = %+v, want it recorded ok", r)
	}
	pending.Store(false)
	h.clock.advance(time.Hour)
	h.clock.fire <- h.clock.Now()
	if wait := h.clock.idle(t); wait != 24*time.Hour {
		t.Fatalf("after a run that is done the wait = %s, want 24h", wait)
	}
}

// Without RetryAfter a failed run waits for the next scheduled time.
func TestFailedRunWithoutRetryKeepsTheSchedule(t *testing.T) {
	h := start(t, []Task{{Name: "sweep", Schedule: every(t, 24*time.Hour), Run: func(context.Context) (Result, error) {
		return Result{}, errors.New("offline")
	}}})
	if wait := h.clock.idle(t); wait != 24*time.Hour {
		t.Fatalf("wait = %s, want 24h", wait)
	}
}

func TestDailyTaskWaitsForItsTime(t *testing.T) {
	daily, err := Daily("15:00")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	h := start(t, []Task{{Name: "nightly", Schedule: daily, Run: func(context.Context) (Result, error) { ran++; return Result{}, nil }}})
	if wait := h.clock.idle(t); wait != 3*time.Hour {
		t.Fatalf("wait = %s, want 3h until 15:00", wait)
	}
	h.clock.advance(3 * time.Hour)
	h.clock.fire <- h.clock.Now()
	if wait := h.clock.idle(t); wait != 24*time.Hour {
		t.Fatalf("wait after the run = %s, want a day", wait)
	}
	if ran != 1 {
		t.Fatalf("ran %d times, want 1", ran)
	}
}

func TestRunNowRecordsARun(t *testing.T) {
	daily, err := Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, []Task{{Name: "nightly", Schedule: daily, Run: func(context.Context) (Result, error) {
		return Result{Summary: "did it"}, nil
	}}})
	before := h.clock.idle(t)
	if st := h.overview(t)["nightly"]; len(st.Recent) != 0 || st.Running || st.Queued {
		t.Fatalf("before Run now: %+v, want no runs", st)
	}
	if err := h.runner.RunNow("nightly"); err != nil {
		t.Fatal(err)
	}
	if after := h.clock.idle(t); after != before {
		t.Fatalf("wait after Run now = %s, want the schedule unchanged at %s", after, before)
	}
	st := h.overview(t)["nightly"]
	if len(st.Recent) != 1 || st.Recent[0].Summary != "did it" || st.LastSuccess == nil {
		t.Fatalf("after Run now: %+v, want one ok run", st)
	}
	if err := h.runner.RunNow("nope"); !errors.Is(err, ErrUnknownTask) {
		t.Fatalf("RunNow(nope) = %v, want ErrUnknownTask", err)
	}
}

func TestRunNowWhileRunningQueuesOneMoreRunAndNeverOverlaps(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	h := start(t, []Task{{Name: "slow", Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) {
		if runs.Add(1) == 1 {
			close(entered)
			<-release
		}
		return Result{}, nil
	}}})
	<-entered
	for range 3 {
		if err := h.runner.RunNow("slow"); err != nil {
			t.Fatal(err)
		}
	}
	if st := h.overview(t)["slow"]; !st.Running || !st.Queued {
		t.Fatalf("during the run: %+v, want running and queued", st)
	}
	close(release)
	// The scheduled run, then one queued run for the three asks, before the
	// loop goes idle.
	h.clock.idle(t)
	if n := runs.Load(); n != 2 {
		t.Fatalf("ran %d times, want 2", n)
	}
}

// RunWait queues the same run as Run now and returns it as recorded; a failed
// run is a run, not an error.
func TestRunWaitReturnsTheRunItQueued(t *testing.T) {
	daily, err := Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	var fail atomic.Bool
	h := start(t, []Task{{Name: "nightly", Schedule: daily, Run: func(context.Context) (Result, error) {
		if fail.Load() {
			return Result{}, errors.New("disk full")
		}
		return Result{Summary: "did it", Counts: map[string]int64{"n": 1}}, nil
	}}})
	h.clock.idle(t)
	ctx := context.Background()
	run, err := h.runner.RunWait(ctx, "nightly")
	if err != nil {
		t.Fatal(err)
	}
	if run.Outcome != OutcomeOK || run.Summary != "did it" || run.ID == "" {
		t.Fatalf("run = %+v, want the ok run", run)
	}
	h.clock.idle(t)
	fail.Store(true)
	run, err = h.runner.RunWait(ctx, "nightly")
	if err != nil {
		t.Fatal(err)
	}
	if run.Outcome != OutcomeFailed || run.Error != "disk full" {
		t.Fatalf("run = %+v, want the failed run with its error", run)
	}
	h.clock.idle(t)
	if st := h.overview(t)["nightly"]; len(st.Recent) != 2 {
		t.Fatalf("recorded %d runs, want 2", len(st.Recent))
	}
	if _, err := h.runner.RunWait(ctx, "nope"); !errors.Is(err, ErrUnknownTask) {
		t.Fatalf("RunWait(nope) = %v, want ErrUnknownTask", err)
	}
}

// Two callers waiting on one queued run both get it; one that gives up stops
// waiting and leaves the run to finish.
func TestRunWaitSharesOneQueuedRunAndCanGiveUp(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	h := start(t, []Task{{Name: "slow", Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) {
		if runs.Add(1) == 1 {
			close(entered)
			<-release
		}
		return Result{}, nil
	}}})
	<-entered
	gone, giveUp := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() { _, err := h.runner.RunWait(gone, "slow"); gaveUp <- err }()
	waited := make(chan Run, 2)
	for range 2 {
		go func() {
			run, err := h.runner.RunWait(context.Background(), "slow")
			if err != nil {
				t.Error(err)
			}
			waited <- run
		}()
	}
	giveUp()
	if err := <-gaveUp; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait = %v, want context.Canceled", err)
	}
	for h.overview(t)["slow"].Queued == false {
		time.Sleep(time.Millisecond)
	}
	close(release)
	a, b := <-waited, <-waited
	if a.ID == "" || a.ID != b.ID {
		t.Fatalf("waiters got runs %q and %q, want the same queued run", a.ID, b.ID)
	}
	h.clock.idle(t)
	if n := runs.Load(); n != 2 {
		t.Fatalf("ran %d times, want the scheduled run and one queued run", n)
	}
}

func TestRunWaitEndsWhenTheRunnerStops(t *testing.T) {
	daily, err := Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(NewStore(openDB(t)), []Task{{Name: "nightly", Schedule: daily, Run: func(context.Context) (Result, error) { return Result{}, nil }}})
	if err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())
	r.Stop()
	if _, err := r.RunWait(context.Background(), "nightly"); !errors.Is(err, ErrStopped) {
		t.Fatalf("RunWait after Stop = %v, want ErrStopped", err)
	}
}

// Stop cancels the run in progress, waits for it, and the run is recorded as
// failed with the cancellation before Stop returns, so before serve closes the
// database.
func TestStopCancelsTheRunInProgressAndRecordsIt(t *testing.T) {
	entered := make(chan struct{})
	h := start(t, []Task{{Name: "long", Schedule: every(t, time.Hour), Run: func(ctx context.Context) (Result, error) {
		close(entered)
		<-ctx.Done()
		return Result{}, ctx.Err()
	}}})
	<-entered
	h.runner.Stop()
	r := h.overview(t)["long"].Recent
	if len(r) != 1 || r[0].Outcome != OutcomeFailed || r[0].Error != context.Canceled.Error() {
		t.Fatalf("runs after Stop = %+v, want one failed run with %q", r, context.Canceled)
	}
	failed := h.log.find(t, "maintenance run failed", "long")
	if failed["error"] != context.Canceled.Error() {
		t.Errorf("failed line = %v", failed)
	}
}

func TestPanickingTaskIsRecordedAsFailed(t *testing.T) {
	h := start(t, []Task{
		{Name: "broken", Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) { panic("oops") }},
		{Name: "after", Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) { return Result{}, nil }},
	})
	h.clock.idle(t)
	ov := h.overview(t)
	if r := ov["broken"].Recent; len(r) != 1 || r[0].Outcome != OutcomeFailed || !strings.Contains(r[0].Error, "oops") {
		t.Fatalf("broken = %+v, want a failed run naming the panic", r)
	}
	if len(ov["after"].Recent) != 1 {
		t.Fatal("the task after a panic did not run")
	}
}

// fakePusher records pushes and fails with err.
type fakePusher struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (p *fakePusher) Push(_ context.Context, task string, outcome Outcome, msg string, _ time.Duration) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, task+" "+string(outcome)+" "+msg)
	return true, p.err
}

// TestFailedPushIsLoggedAndLeavesTheOutcome is ADR-00061 obligation 5.
func TestFailedPushIsLoggedAndLeavesTheOutcome(t *testing.T) {
	tests := []struct {
		name    string
		runErr  error
		pushErr error
		want    Outcome
		push    string
	}{
		{"ok run, push fails", nil, errors.New("connection refused"), OutcomeOK, "task ok all good"},
		{"failed run, push fails", errors.New("boom"), errors.New("connection refused"), OutcomeFailed, "task failed failed"},
		{"ok run, push works", nil, nil, OutcomeOK, "task ok all good"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePusher{err: tc.pushErr}
			h := start(t, []Task{{Name: "task", Schedule: every(t, time.Hour), Run: func(context.Context) (Result, error) {
				return Result{Summary: "all good"}, tc.runErr
			}}}, WithPusher(p))
			h.clock.idle(t)
			r := h.overview(t)["task"].Recent
			if len(r) != 1 || r[0].Outcome != tc.want {
				t.Fatalf("runs = %+v, want one %s run", r, tc.want)
			}
			if len(p.calls) != 1 || p.calls[0] != tc.push {
				t.Fatalf("pushes = %q, want %q", p.calls, tc.push)
			}
			logged := false
			for _, m := range h.log.lines(t) {
				if m["msg"] == "uptime kuma push failed" {
					logged = true
					if m["level"] != "WARN" || m["task"] != "task" || m["run_id"] == nil || m["error"] != "connection refused" {
						t.Errorf("push failure line = %v", m)
					}
				}
			}
			if logged != (tc.pushErr != nil) {
				t.Fatalf("push failure logged = %v, want %v", logged, tc.pushErr != nil)
			}
		})
	}
}

func TestNewRunnerRefusesBadTasks(t *testing.T) {
	ok := func(context.Context) (Result, error) { return Result{}, nil }
	hourly, err := Every(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		tasks []Task
	}{
		{"bad name", []Task{{Name: "Not OK", Schedule: hourly, Run: ok}}},
		{"empty name", []Task{{Name: "", Schedule: hourly, Run: ok}}},
		{"no schedule", []Task{{Name: "a", Run: ok}}},
		{"no run", []Task{{Name: "a", Schedule: hourly}}},
		{"twice", []Task{{Name: "a", Schedule: hourly, Run: ok}, {Name: "a", Schedule: hourly, Run: ok}}},
		{"negative retry", []Task{{Name: "a", Schedule: hourly, Run: ok, RetryAfter: -time.Minute}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewRunner(nil, tc.tasks); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func TestRunnerWithNoTasksStartsAndStops(t *testing.T) {
	r, err := NewRunner(NewStore(openDB(t)), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())
	r.Stop()
	sts, err := r.Overview(context.Background(), 5)
	if err != nil || len(sts) != 0 {
		t.Fatalf("Overview = %v, %v; want nothing", sts, err)
	}
}

func TestStopBeforeStartIsSafe(t *testing.T) {
	r, err := NewRunner(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Stop()
}

// The overview names each task by its label, or by its name when it has none.
func TestOverviewLabelsTheTasks(t *testing.T) {
	daily, err := Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context) (Result, error) { return Result{}, nil }
	h := start(t, []Task{{Name: "backup", Label: "Backup", Schedule: daily, Run: ok}, {Name: "plain", Schedule: daily, Run: ok}})
	h.clock.idle(t)
	ov := h.overview(t)
	if ov["backup"].Label != "Backup" || ov["plain"].Label != "plain" {
		t.Fatalf("labels = %q, %q, want Backup and plain", ov["backup"].Label, ov["plain"].Label)
	}
}
