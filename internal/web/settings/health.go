package settings

import (
	"context"
	"log/slog"
	"time"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// Health detail keys and values. The health route is served without
// authentication (ADR-00029), so the entries carry a status word and a
// timestamp and nothing else: never a path, bucket, endpoint or error text.
const (
	HealthBackupKey     = "backup"
	HealthBackupTimeKey = "backup_last_success"

	BackupNever   = "never"
	BackupOK      = "ok"
	BackupFailed  = "failed"
	BackupUnknown = "unknown"

	// HealthTaskPrefix starts each maintenance task's entries: "task.<name>"
	// holds its state and "task.<name>.last_success" the end of its last
	// successful run (ADR-00063).
	HealthTaskPrefix        = "task."
	HealthLastSuccessSuffix = ".last_success"

	// TaskUnknown is a task's state when the runs could not be read.
	TaskUnknown = "unknown"
)

// BackupReader reads the backup's status from the backup task's runs
// (ADR-00061). backup.Statuses satisfies it.
type BackupReader interface {
	Read(ctx context.Context) (backup.Status, error)
}

// TaskHealthReader reads the maintenance tasks' states. *maintenance.Runner
// satisfies it.
type TaskHealthReader interface {
	Tasks() []string
	Health(ctx context.Context) ([]maintenance.TaskHealth, error)
}

// HealthDetails returns the function web.Deps.HealthDetails expects. The status
// is "never" before the first success, "failed" while the last run failed and
// "ok" otherwise; "unknown" when the runs could not be read, which is logged.
// The last success time is RFC 3339 in UTC and present only once there has
// been one.
//
// Every task that tasks reports adds its state and last success under
// HealthTaskPrefix (ADR-00063); tasks may be nil, which adds none. When the runs cannot be read
// every task is "unknown", which is logged.
func HealthDetails(r BackupReader, tasks TaskHealthReader, log *slog.Logger) func(ctx context.Context) map[string]string {
	return func(ctx context.Context) map[string]string {
		d := backupDetails(ctx, r, log)
		if tasks != nil {
			addTaskDetails(ctx, d, tasks, log)
		}
		return d
	}
}

func backupDetails(ctx context.Context, r BackupReader, log *slog.Logger) map[string]string {
	st, err := r.Read(ctx)
	if err != nil {
		log.ErrorContext(ctx, "health check: read backup status", "error", err.Error())
		return map[string]string{HealthBackupKey: BackupUnknown}
	}
	d := map[string]string{HealthBackupKey: BackupOK}
	switch {
	case st.LastError != "":
		d[HealthBackupKey] = BackupFailed
	case st.LastSuccess.IsZero():
		d[HealthBackupKey] = BackupNever
	}
	if !st.LastSuccess.IsZero() {
		d[HealthBackupTimeKey] = st.LastSuccess.UTC().Format(time.RFC3339)
	}
	return d
}

func addTaskDetails(ctx context.Context, d map[string]string, tasks TaskHealthReader, log *slog.Logger) {
	hs, err := tasks.Health(ctx)
	if err != nil {
		log.ErrorContext(ctx, "health check: read maintenance tasks", "error", err.Error())
		for _, name := range tasks.Tasks() {
			d[HealthTaskPrefix+name] = TaskUnknown
		}
		return
	}
	for _, h := range hs {
		d[HealthTaskPrefix+h.Name] = string(h.State)
		if !h.LastSuccess.IsZero() {
			d[HealthTaskPrefix+h.Name+HealthLastSuccessSuffix] = h.LastSuccess.UTC().Format(time.RFC3339)
		}
	}
}
