package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/kaecyra/gobbler/internal/maintenance"
)

// taskDeps is what the maintenance tasks are built from. A task that needs
// something serve has adds a field here.
type taskDeps struct {
	db *sql.DB
}

// maintenanceTasks returns the tasks `gobbler serve` runs (ADR-00061). It is
// the one place a task is registered: the runner, the Deployment page and the
// Uptime Kuma pushes all list what this returns, in this order.
func maintenanceTasks(taskDeps) ([]maintenance.Task, error) {
	var tasks []maintenance.Task
	return tasks, nil
}

// startMaintenance builds the runner over the registered tasks and starts it.
// Stop it before the database closes. secrets holds the tasks' Uptime Kuma
// push URLs.
func startMaintenance(ctx context.Context, deps taskDeps, secrets maintenance.SecretReader) (*maintenance.Runner, error) {
	tasks, err := maintenanceTasks(deps)
	if err != nil {
		return nil, fmt.Errorf("build maintenance tasks: %w", err)
	}
	r, err := maintenance.NewRunner(maintenance.NewStore(deps.db), tasks,
		maintenance.WithPusher(maintenance.NewKuma(secrets, nil)), maintenance.WithLogger(slog.Default()))
	if err != nil {
		return nil, fmt.Errorf("start maintenance runner: %w", err)
	}
	r.Start(ctx)
	return r, nil
}
