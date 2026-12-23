package main

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/llmusage"
)

// serve's tasks: the backup, the proposal and picture sweeps and the price
// sync (ADR-00061 obligation 2), the densities from the shipped extract, and
// the completion of new ingredients (ADR-00064),
// each with the schedule its setting gives.
func TestServeRegistersItsMaintenanceTasks(t *testing.T) {
	cfg := serveConfig(t)
	cfg.Backup = config.Backup{Schedule: "02:45", LocalRetention: 1, RemoteRetention: 1}
	tasks, err := maintenanceTasks(testContext(t), taskDeps{cfg: cfg, prices: llmusage.NewSyncer(nil, "", nil)})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, task := range tasks {
		got = append(got, fmt.Sprintf("%s (%s): %s, retry %s", task.Name, task.Label, task.Schedule, task.RetryAfter))
	}
	// The price sync retries a failure within the hour, as the hourly check
	// that ran it before the runner did; the others wait for their schedule.
	want := []string{
		backup.TaskName + " (Backup): Daily at 02:45, retry 0s",
		sweepsTaskName + " (Draft and picture clean-up): Every hour, retry 0s",
		llmusage.TaskName + " (LLM price sync): Every 24 hours, retry 1h0m0s",
		usda.TaskName + " (Ingredient densities): Every 24 hours, retry 0s",
		complete.TaskName + " (New ingredients): Every hour, retry 0s",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("tasks = %q, want %q", got, want)
	}
}

func TestMaintenanceTasksRefuseABadBackupSchedule(t *testing.T) {
	cfg := serveConfig(t)
	cfg.Backup.Schedule = "3am"
	if _, err := maintenanceTasks(testContext(t), taskDeps{cfg: cfg, prices: llmusage.NewSyncer(nil, "", nil)}); err == nil {
		t.Fatal("a backup schedule of 3am was accepted")
	}
}

// The runner starts over the registered tasks against the real table, lists
// them, and stops.
func TestStartMaintenanceListsTheRegisteredTasks(t *testing.T) {
	ctx := testContext(t)
	cfg := serveConfig(t)
	cfg.Backup = config.Backup{Schedule: "03:00", LocalRetention: 1, RemoteRetention: 1}
	d, err := db.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	// An OpenRouter that cannot be reached: the price sync due at start-up
	// has nothing to price and fetches nothing.
	deps := taskDeps{cfg: cfg, db: d, prices: llmusage.NewSyncer(llmusage.New(d, nil), "http://127.0.0.1:1", nil),
		completer: &complete.Completer{Available: func(context.Context) bool { return false }}}
	r, err := startMaintenance(ctx, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	want, err := maintenanceTasks(ctx, deps)
	if err != nil {
		t.Fatal(err)
	}
	sts, err := r.Overview(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(sts) != len(want) || len(want) != 5 {
		t.Fatalf("the runner lists %d tasks, want the %d registered", len(sts), len(want))
	}
	for i, st := range sts {
		if st.Name != want[i].Name {
			t.Errorf("task %d = %s, want %s", i, st.Name, want[i].Name)
		}
	}
	// Sync now on the usage page runs the price sync task and is recorded.
	if err := deps.prices.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := llmusage.New(d, nil).SyncStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.LastSuccess.IsZero() {
		t.Error("a Sync now through the runner left no recorded run")
	}
}
