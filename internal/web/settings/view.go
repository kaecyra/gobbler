package settings

import (
	"github.com/kaecyra/gobbler/internal/backup"
)

// timeLayout is how the last success is shown; UTC, so the page does not
// depend on the server's zone.
const timeLayout = "2006-01-02 15:04 MST"

// backupView is what the backup section shows: where snapshots go, and the
// latest run's error when it failed. The last success and running the backup
// are the backup task's, in the Maintenance section (ADR-00061).
type backupView struct {
	// LastError is the latest run's error when it failed, empty otherwise.
	LastError string
	// Remote reports whether snapshots are also uploaded to S3.
	Remote bool
}

func newBackupView(st backup.Status) backupView {
	return backupView{LastError: st.LastError, Remote: st.Destination == backup.DestinationRemote}
}
