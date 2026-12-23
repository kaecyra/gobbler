package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// taskDeps is what the maintenance tasks are built from. A task that needs
// something serve has adds a field here.
type taskDeps struct {
	cfg config.Config
	db  *sql.DB
	// pictures removes expired offered pictures and their objects; nil leaves
	// them alone.
	pictures pictureReaper
	// prices is the OpenRouter price syncer the usage page's Sync now shares.
	prices *llmusage.Syncer
	// completer finishes new ingredients (ADR-00064).
	completer *complete.Completer
}

// maintenanceTasks returns the tasks `gobbler serve` runs (ADR-00061). It is
// the one place a task is registered: the runner, the Deployment page and the
// health check all list what this returns, in this order.
func maintenanceTasks(ctx context.Context, deps taskDeps) ([]maintenance.Task, error) {
	backups, err := backupTask(ctx, deps.cfg, deps.db)
	if err != nil {
		return nil, err
	}
	sweeps, err := sweepsTask(deps.db, deps.pictures)
	if err != nil {
		return nil, err
	}
	prices, err := priceSyncTask(deps.prices)
	if err != nil {
		return nil, err
	}
	densities, err := densitiesTask(deps.db)
	if err != nil {
		return nil, err
	}
	completion, err := completionTask(deps.completer)
	if err != nil {
		return nil, err
	}
	return []maintenance.Task{backups, sweeps, prices, densities, completion}, nil
}

// startMaintenance builds the runner over the registered tasks and starts it.
// Stop it before the database closes. The price syncer's Sync now runs
// through the runner from here on.
func startMaintenance(ctx context.Context, deps taskDeps) (*maintenance.Runner, error) {
	tasks, err := maintenanceTasks(ctx, deps)
	if err != nil {
		return nil, fmt.Errorf("build maintenance tasks: %w", err)
	}
	r, err := maintenance.NewRunner(maintenance.NewStore(deps.db), tasks, maintenance.WithLogger(slog.Default()))
	if err != nil {
		return nil, fmt.Errorf("start maintenance runner: %w", err)
	}
	deps.prices.RunThrough(r)
	r.Start(ctx)
	return r, nil
}
