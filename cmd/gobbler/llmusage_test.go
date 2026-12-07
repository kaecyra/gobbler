package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// stepClock is a runner clock a test moves by hand. Each wait the runner
// starts is sent on waits, so receiving from it means the runner is idle;
// sending on fire ends the wait.
type stepClock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan time.Duration
	fire  chan time.Time
	done  chan struct{}
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) After(d time.Duration) <-chan time.Time {
	select {
	case c.waits <- d:
	case <-c.done:
	}
	return c.fire
}

func (c *stepClock) idle(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.waits:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("the runner did not go idle")
		return 0
	}
}

// step moves the clock on by d and ends the runner's wait.
func (c *stepClock) step(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	c.fire <- c.Now()
}

// The price sync keeps the old hourly check's cadence (ADR-00058): with no
// model to price its run is ok but pending, so it runs again within the hour;
// once a model is chosen that run prices it; then it waits a day.
func TestPriceSyncRetriesWithinTheHourUntilAModelIsChosen(t *testing.T) {
	ctx := testContext(t)
	d, err := db.Open(ctx, serveConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	listing, err := os.ReadFile("../../internal/llmusage/testdata/openrouter_models.json")
	if err != nil {
		t.Fatal(err)
	}
	openRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(listing)
	}))
	t.Cleanup(openRouter.Close)

	usage := llmusage.New(d, nil)
	task, err := priceSyncTask(llmusage.NewSyncer(usage, openRouter.URL, slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	clock := &stepClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), waits: make(chan time.Duration), fire: make(chan time.Time), done: make(chan struct{})}
	runs := maintenance.NewStore(d)
	r, err := maintenance.NewRunner(runs, []maintenance.Task{task},
		maintenance.WithClock(clock.Now, clock.After), maintenance.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())
	t.Cleanup(r.Stop)
	t.Cleanup(func() { close(clock.done) }) // runs first

	// Start-up: no model, so nothing is priced; the run is ok and the next is
	// an hour away.
	if wait := clock.idle(t); wait != time.Hour {
		t.Fatalf("with no model to price the wait = %s, want an hour", wait)
	}
	h, err := runs.History(ctx, llmusage.TaskName, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Recent) != 1 || h.Recent[0].Outcome != maintenance.OutcomeOK {
		t.Fatalf("start-up run = %+v, want one ok run", h.Recent)
	}

	// A model is used; the run an hour later prices it.
	if err := usage.Record(ctx, llmusage.Call{Task: llm.TaskText, Provider: llm.ProviderClaude, Model: "fixture-claude-model", Input: 1, Output: 1}); err != nil {
		t.Fatal(err)
	}
	clock.step(time.Hour)
	if wait := clock.idle(t); wait != 24*time.Hour {
		t.Fatalf("after pricing a model the wait = %s, want 24h", wait)
	}
	prices, err := usage.Prices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(prices) != 1 || prices[0].Price == nil {
		t.Fatalf("prices = %+v, want the used model priced by the hourly run", prices)
	}
}
