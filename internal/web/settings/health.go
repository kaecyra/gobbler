package settings

import (
	"context"
	"log/slog"
	"time"

	"github.com/kaecyra/gobbler/internal/backup"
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
)

// StatusReader reads the backup's status with no context, as the operator
// overview does. backup.Statuses satisfies it.
type StatusReader interface {
	Status() backup.Status
}

// BackupReader reads the backup's status from the backup task's runs
// (ADR-00061). backup.Statuses satisfies it.
type BackupReader interface {
	Read(ctx context.Context) (backup.Status, error)
}

// HealthDetails returns the function web.Deps.HealthDetails expects. The status
// is "never" before the first success, "failed" while the last run failed and
// "ok" otherwise; "unknown" when the runs could not be read, which is logged.
// The last success time is RFC 3339 in UTC and present only once there has
// been one.
func HealthDetails(r BackupReader, log *slog.Logger) func(ctx context.Context) map[string]string {
	return func(ctx context.Context) map[string]string {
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
}
