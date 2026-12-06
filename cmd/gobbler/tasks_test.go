package main

import (
	"testing"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/settings"
)

// The runner starts over the registered tasks against the real table, lists
// them, and stops.
func TestStartMaintenanceListsTheRegisteredTasks(t *testing.T) {
	ctx := testContext(t)
	d, err := db.Open(ctx, serveConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	secrets, err := settings.New(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := startMaintenance(ctx, taskDeps{db: d}, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	want, err := maintenanceTasks(taskDeps{db: d})
	if err != nil {
		t.Fatal(err)
	}
	sts, err := r.Overview(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(sts) != len(want) {
		t.Fatalf("the runner lists %d tasks, want the %d registered", len(sts), len(want))
	}
	for i, st := range sts {
		if st.Name != want[i].Name {
			t.Errorf("task %d = %s, want %s", i, st.Name, want[i].Name)
		}
	}
}
