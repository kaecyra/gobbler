package backup

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/kaecyra/gobbler/internal/maintenance"
)

// TaskName is the backup's maintenance task (ADR-00061): it keys the runs the
// backup's status is read from, and its Run now.
const TaskName = "backup"

// statusReadTimeout bounds the read behind Statuses.Status, which has no
// context of its own to end it.
const statusReadTimeout = 5 * time.Second

// Task is the backup as a maintenance task, due daily at hhmm ("HH:MM", the
// container's time zone): the nightly backup of ADR-00010.
func (r *Runner) Task(hhmm string) (maintenance.Task, error) {
	schedule, err := maintenance.Daily(hhmm)
	if err != nil {
		return maintenance.Task{}, fmt.Errorf("backup schedule: %w", err)
	}
	return maintenance.Task{Name: TaskName, Label: "Backup", Schedule: schedule, Run: r.RunTask}, nil
}

// RunTask runs the backup once and reports the snapshot's size, whether it was
// uploaded and how many snapshots retention kept.
func (r *Runner) RunTask(ctx context.Context) (maintenance.Result, error) {
	res, err := r.Run(ctx)
	if err != nil {
		return maintenance.Result{}, err
	}
	uploaded := int64(0)
	summary := fmt.Sprintf("%s snapshot; %d kept here", sizeText(res.Size), res.LocalKept)
	if res.Uploaded {
		uploaded = 1
		summary = fmt.Sprintf("%s snapshot, uploaded; %d kept here, %d in S3", sizeText(res.Size), res.LocalKept, res.RemoteKept)
	}
	counts := map[string]int64{"size_bytes": res.Size, "uploaded": uploaded, "kept_local": int64(res.LocalKept)}
	if r.Store != nil {
		counts["kept_remote"] = int64(res.RemoteKept)
	}
	return maintenance.Result{Summary: summary, Counts: counts}, nil
}

// sizeText is a byte count as a person reads it: 912 bytes, 4.2 KiB, 31.0 MiB.
func sizeText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d bytes", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 2; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMG"[exp])
}

// Histories reads a task's recorded runs. *maintenance.Store satisfies it.
type Histories interface {
	History(ctx context.Context, task string, recent int) (maintenance.History, error)
}

// Statuses reads the backup's status from the backup task's runs.
type Statuses struct {
	Runs Histories
	// Remote reports whether a remote store is configured.
	Remote bool
	// Log receives a failed read in Status; nil is slog.Default().
	Log *slog.Logger
}

// Read reads the status: the last success, and the latest run's error when
// it failed.
func (s Statuses) Read(ctx context.Context) (Status, error) {
	st := Status{Destination: s.destination()}
	h, err := s.Runs.History(ctx, TaskName, 1)
	if err != nil {
		return Status{}, fmt.Errorf("read the backup's runs: %w", err)
	}
	if h.LastSuccess != nil {
		st.LastSuccess = h.LastSuccess.Started
	}
	if len(h.Recent) > 0 && h.Recent[0].Outcome == maintenance.OutcomeFailed {
		st.LastError = h.Recent[0].Error
	}
	return st, nil
}

// Status is Read for a caller with no context of its own, the operator
// overview. A read that fails is logged and reported as the last error, so
// the overview does not claim a backup it cannot see.
func (s Statuses) Status() Status {
	ctx, cancel := context.WithTimeout(context.Background(), statusReadTimeout)
	defer cancel()
	st, err := s.Read(ctx)
	if err != nil {
		log := s.Log
		if log == nil {
			log = slog.Default()
		}
		log.ErrorContext(ctx, "read backup status", "error", err.Error())
		st = Status{Destination: s.destination(), LastError: "The backup's runs could not be read."}
	}
	return st
}

func (s Statuses) destination() string {
	if s.Remote {
		return DestinationRemote
	}
	return DestinationLocalOnly
}
