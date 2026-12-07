package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// backupDirName is the snapshot directory inside the data directory.
const backupDirName = "backups"

// backupCommand runs the nightly backup job once, now (ADR-00010).
var backupCommand = command{
	name:    "backup",
	summary: "snapshot the database now, upload it and apply retention",
	run: func(ctx context.Context, args []string) error {
		fs := flag.NewFlagSet("backup", flag.ContinueOnError)
		if err := fs.Parse(args); err != nil {
			return err
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return backupNow(ctx, cfg)
	},
}

// backupNow runs the backup task once through a maintenance runner of its
// own, so the run is recorded and logged as a scheduled one is (ADR-00061),
// and returns the run's error when it failed.
func backupNow(ctx context.Context, cfg config.Config) (err error) {
	d, err := db.Open(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := d.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close database: %w", cerr))
		}
	}()
	task, err := backupTask(ctx, cfg, d)
	if err != nil {
		return err
	}
	r, err := maintenance.NewRunner(maintenance.NewStore(d), []maintenance.Task{task}, maintenance.WithLogger(slog.Default()))
	if err != nil {
		return err
	}
	r.Start(ctx)
	defer r.Stop() // before the database closes
	run, err := r.RunWait(ctx, backup.TaskName)
	if err != nil {
		return err
	}
	if run.Outcome == maintenance.OutcomeFailed {
		return fmt.Errorf("backup failed: %s", run.Error)
	}
	return nil
}

// backupTask is the nightly backup as a maintenance task, daily at the
// configured time (GOBBLER_BACKUP_SCHEDULE).
func backupTask(ctx context.Context, cfg config.Config, d *sql.DB) (maintenance.Task, error) {
	r, err := newBackupRunner(cfg, d)
	if err != nil {
		return maintenance.Task{}, err
	}
	if !cfg.Backup.S3.Configured() {
		slog.InfoContext(ctx, "no S3 endpoint configured; backups stay local", "dir", r.Dir)
	}
	return r.Task(cfg.Backup.Schedule)
}

// newBackupRunner wires the job from configuration. Without an S3 endpoint
// snapshots stay local.
func newBackupRunner(cfg config.Config, d *sql.DB) (*backup.Runner, error) {
	r := &backup.Runner{
		DB:         d,
		Dir:        filepath.Join(cfg.Server.DataDir, backupDirName),
		LocalKeep:  cfg.Backup.LocalRetention,
		RemoteKeep: cfg.Backup.RemoteRetention,
	}
	if cfg.Backup.S3.Configured() {
		store, err := backup.NewS3Store(cfg.Backup.S3)
		if err != nil {
			return nil, err
		}
		r.Store = store
		r.Prefix = backup.KeyPrefix(cfg.Backup.S3.Prefix)
	}
	return r, nil
}

// backupStatuses reads the backup's status from the backup task's runs, for
// the Deployment page, the operator overview and the health check.
func backupStatuses(cfg config.Config, d *sql.DB) backup.Statuses {
	return backup.Statuses{Runs: maintenance.NewStore(d), Remote: cfg.Backup.S3.Configured()}
}
