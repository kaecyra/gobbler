package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestTaskRunsDailyAtTheScheduleAndRejectsABadOne(t *testing.T) {
	task, err := (&Runner{}).Task("03:30")
	if err != nil {
		t.Fatal(err)
	}
	if task.Name != TaskName || task.Schedule.String() != "Daily at 03:30" {
		t.Errorf("task = %s %q, want %s daily at 03:30", task.Name, task.Schedule, TaskName)
	}
	if _, err := (&Runner{}).Task("25:00"); err == nil {
		t.Error("a schedule of 25:00 was accepted")
	}
}

func TestRunTaskReportsSizeUploadAndWhatRetentionKept(t *testing.T) {
	d := openSource(t)
	store := newFakeStore()
	store.objects["gobbler/"+SnapshotName(at(1, 0))] = []byte("old")
	store.objects["gobbler/"+SnapshotName(at(2, 0))] = []byte("old")
	r := &Runner{DB: d, Dir: t.TempDir(), Store: store, Prefix: "gobbler/", LocalKeep: 3, RemoteKeep: 2,
		Now: func() time.Time { return at(3, 0) }}

	res, err := r.RunTask(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c := res.Counts
	if c["size_bytes"] <= 0 || c["uploaded"] != 1 || c["kept_local"] != 1 || c["kept_remote"] != 2 {
		t.Errorf("counts = %v, want a size, uploaded, 1 kept here and 2 in S3", c)
	}
	if !strings.Contains(res.Summary, "snapshot, uploaded; 1 kept here, 2 in S3") {
		t.Errorf("summary = %q", res.Summary)
	}
}

func TestRunTaskLocalOnlySaysNothingOfS3(t *testing.T) {
	r := &Runner{DB: openSource(t), Dir: t.TempDir(), LocalKeep: 3, Now: func() time.Time { return at(3, 0) }}
	res, err := r.RunTask(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Counts["kept_remote"]; ok || res.Counts["uploaded"] != 0 || res.Counts["kept_local"] != 1 {
		t.Errorf("counts = %v, want not uploaded, 1 kept here and no remote count", res.Counts)
	}
	if strings.Contains(res.Summary, "S3") || !strings.HasSuffix(res.Summary, "snapshot; 1 kept here") {
		t.Errorf("summary = %q", res.Summary)
	}
}

func TestRunTaskFailsWithTheJobsError(t *testing.T) {
	store := newFakeStore()
	store.putErr = errors.New("connection refused")
	r := &Runner{DB: openSource(t), Dir: t.TempDir(), Store: store, LocalKeep: 1, RemoteKeep: 1,
		Now: func() time.Time { return at(3, 0) }}
	if _, err := r.RunTask(context.Background()); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("RunTask error = %v, want the upload's", err)
	}
}

func TestSizeText(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 bytes", 912: "912 bytes", 1024: "1.0 KiB", 4300: "4.2 KiB",
		31 << 20: "31.0 MiB", 3 << 30: "3.0 GiB", 5 << 40: "5120.0 GiB",
	} {
		if got := sizeText(n); got != want {
			t.Errorf("sizeText(%d) = %q, want %q", n, got, want)
		}
	}
}

// histories is a fixed task history.
type histories struct {
	h   maintenance.History
	err error
}

func (f histories) History(_ context.Context, task string, _ int) (maintenance.History, error) {
	if task != TaskName {
		return maintenance.History{}, errors.New("wrong task " + task)
	}
	return f.h, f.err
}

func TestStatusesReadTheBackupTasksRuns(t *testing.T) {
	ok := maintenance.Run{Task: TaskName, Started: at(2, 0), Outcome: maintenance.OutcomeOK}
	failed := maintenance.Run{Task: TaskName, Started: at(3, 0), Outcome: maintenance.OutcomeFailed, Error: "upload: denied"}
	for name, tc := range map[string]struct {
		h      maintenance.History
		remote bool
		want   Status
	}{
		"never":                  {maintenance.History{}, false, Status{Destination: DestinationLocalOnly}},
		"ok":                     {maintenance.History{Recent: []maintenance.Run{ok}, LastSuccess: &ok}, true, Status{LastSuccess: at(2, 0), Destination: DestinationRemote}},
		"failed after a success": {maintenance.History{Recent: []maintenance.Run{failed}, LastSuccess: &ok, LastFailure: &failed}, true, Status{LastSuccess: at(2, 0), LastError: "upload: denied", Destination: DestinationRemote}},
		"failed, then fixed":     {maintenance.History{Recent: []maintenance.Run{ok}, LastSuccess: &ok, LastFailure: &failed}, false, Status{LastSuccess: at(2, 0), Destination: DestinationLocalOnly}},
	} {
		t.Run(name, func(t *testing.T) {
			s := Statuses{Runs: histories{h: tc.h}, Remote: tc.remote}
			got, err := s.Read(context.Background())
			if err != nil || got != tc.want {
				t.Errorf("Read = %+v, %v, want %+v", got, err, tc.want)
			}
			if got := s.Status(); got != tc.want {
				t.Errorf("Status = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestStatusesReportAFailedRead(t *testing.T) {
	s := Statuses{Runs: histories{err: errors.New("database is locked")}, Remote: true, Log: quietLog()}
	if _, err := s.Read(context.Background()); err == nil {
		t.Error("Read hid the failed read")
	}
	st := s.Status()
	if st.LastError == "" || !st.LastSuccess.IsZero() || st.Destination != DestinationRemote {
		t.Errorf("Status = %+v, want the failed read as the last error", st)
	}
}

// The status reads the runs the maintenance runner records for the task.
func TestStatusesOverTheMaintenanceStore(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	store := maintenance.NewStore(d)
	for i, r := range []maintenance.Run{
		{ID: "a", Task: TaskName, Started: at(1, 0), Finished: at(1, 1), Outcome: maintenance.OutcomeOK},
		{ID: "b", Task: "other", Started: at(2, 0), Finished: at(2, 1), Outcome: maintenance.OutcomeOK},
		{ID: "c", Task: TaskName, Started: at(3, 0), Finished: at(3, 1), Outcome: maintenance.OutcomeFailed, Error: "disk full"},
	} {
		if err := store.Record(context.Background(), r); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	st, err := Statuses{Runs: store}.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.LastSuccess.Equal(at(1, 0)) || st.LastError != "disk full" {
		t.Errorf("status = %+v, want the success at 01:00 and the failure after it", st)
	}
}
