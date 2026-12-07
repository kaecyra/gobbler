package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
)

// The backup command takes a snapshot through the backup task and records the
// run, so the Deployment page and the health check see it as they see a
// scheduled one.
func TestBackupNowWritesLocalSnapshotAndRecordsTheRun(t *testing.T) {
	ctx := context.Background()
	cfg := config.Config{}
	cfg.Server.DataDir = t.TempDir()
	cfg.Backup = config.Backup{Schedule: "03:30", LocalRetention: 3, RemoteRetention: 3}
	d, err := db.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	if err := backupNow(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Server.DataDir, backupDirName))
	if err != nil {
		t.Fatal(err)
	}
	var snaps int
	for _, e := range entries {
		if backup.IsSnapshotName(e.Name()) {
			snaps++
		}
	}
	if snaps != 1 {
		t.Fatalf("backup dir holds %v, want one snapshot", entries)
	}

	d, err = db.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	st, err := backupStatuses(cfg, d).Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.LastSuccess.IsZero() || st.LastError != "" || st.Destination != backup.DestinationLocalOnly {
		t.Fatalf("status after the command = %+v, want a recorded local success", st)
	}
}

// A run that fails makes the command fail with the run's error.
func TestBackupNowFailsWithTheRunsError(t *testing.T) {
	cfg := config.Config{}
	cfg.Server.DataDir = t.TempDir()
	cfg.Backup = config.Backup{Schedule: "03:30", LocalRetention: 3, RemoteRetention: 3}
	// The backup directory is a file, so no snapshot can be written into it.
	if err := os.WriteFile(filepath.Join(cfg.Server.DataDir, backupDirName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := backupNow(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "backup failed") {
		t.Fatalf("backupNow = %v, want the failed run's error", err)
	}
}

func TestBackupTaskRejectsBadEndpointAndSchedule(t *testing.T) {
	cfg := config.Config{}
	cfg.Backup.S3.Endpoint = "ftp://x"
	if _, err := backupTask(context.Background(), cfg, nil); err == nil {
		t.Fatal("want error for unsupported endpoint scheme")
	}
	cfg = config.Config{}
	cfg.Backup.Schedule = "25:00"
	if _, err := backupTask(context.Background(), cfg, nil); err == nil {
		t.Fatal("want error for a schedule of 25:00")
	}
}

// The backup task keeps GOBBLER_BACKUP_SCHEDULE's meaning: daily at that time.
func TestBackupTaskRunsDailyAtTheConfiguredTime(t *testing.T) {
	cfg := config.Config{}
	cfg.Server.DataDir = t.TempDir()
	cfg.Backup = config.Backup{Schedule: "04:15", LocalRetention: 3, RemoteRetention: 3}
	task, err := backupTask(context.Background(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if task.Name != backup.TaskName || task.Schedule.String() != "Daily at 04:15" {
		t.Fatalf("task = %s %q, want %s daily at 04:15", task.Name, task.Schedule, backup.TaskName)
	}
}
