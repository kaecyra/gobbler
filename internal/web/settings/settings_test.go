package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/maintenance"
	store "github.com/kaecyra/gobbler/internal/settings"
)

var lastOK = time.Date(2026, 3, 9, 2, 30, 0, 0, time.UTC)

// fakeBackup is a backup status as the page reads it.
type fakeBackup struct {
	status backup.Status
}

func (f *fakeBackup) Read(context.Context) (backup.Status, error) { return f.status, nil }

func render(t *testing.T, v backupView) string {
	t.Helper()
	var b bytes.Buffer
	if err := settingsPage(v, integrationsView{}, maintenanceView{}).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestPageStates(t *testing.T) {
	tests := []struct {
		name    string
		status  backup.Status
		want    []string
		notWant []string
	}{
		{
			name:    "uploaded, latest run ok",
			status:  backup.Status{LastSuccess: lastOK, Destination: backup.DestinationRemote},
			want:    []string{"uploaded to S3"},
			notWant: []string{"Last backup failed", "Local only", "Back up now", "Last successful backup"},
		},
		{
			name:   "latest run failed",
			status: backup.Status{LastSuccess: lastOK, LastError: "upload: access denied", Destination: backup.DestinationRemote},
			want:   []string{"Last backup failed: upload: access denied"},
		},
		{
			name:    "local only",
			status:  backup.Status{LastSuccess: lastOK, Destination: backup.DestinationLocalOnly},
			want:    []string{"Local only", "snapshots stay on this machine"},
			notWant: []string{"uploaded to S3"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := render(t, newBackupView(tc.status))
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("page lacks %q:\n%s", w, got)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(got, w) {
					t.Errorf("page has %q:\n%s", w, got)
				}
			}
		})
	}
}

func serve(h http.Handler, method, target string, htmx bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(url.Values{}.Encode()))
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestShowRendersPage(t *testing.T) {
	f := &fakeBackup{status: backup.Status{LastSuccess: lastOK, Destination: backup.DestinationLocalOnly}}
	rec := serve(Routes(Deps{Backup: f}), http.MethodGet, "/", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<h1>Deployment</h1>") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

// backupFixture is the page over a real runner, store and database with the
// backup task, whose run fails with failure when it is set, and the backup's
// status read from the task's runs as serve wires it. As in
// maintenanceFixture, the runner's clock is stopped at noon, so only Run now
// runs the task.
func backupFixture(t *testing.T, failure error, secrets ...string) (http.Handler, *maintenance.Runner) {
	t.Helper()
	_, _, d := integrationsFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes))
	runs := maintenance.NewStore(d)
	daily, err := maintenance.Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	run := func(context.Context) (maintenance.Result, error) {
		if failure != nil {
			return maintenance.Result{}, failure
		}
		return maintenance.Result{Summary: "1.0 MiB snapshot; 1 kept here"}, nil
	}
	r, err := maintenance.NewRunner(runs, []maintenance.Task{{Name: backup.TaskName, Label: "Backup", Schedule: daily, Run: run}},
		maintenance.WithLogger(quietLog()),
		maintenance.WithClock(func() time.Time { return noon }, func(time.Duration) <-chan time.Time { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())
	t.Cleanup(r.Stop)
	statuses := backup.Statuses{Runs: runs, Remote: true}
	return Routes(Deps{Backup: statuses, Secrets: secrets, Integrations: Integrations{Maintenance: r}}), r
}

// The backup section has no last success and no button of its own: the
// backup task's entry in the Maintenance section has both, and its Run now
// runs the backup (ADR-00061). After a run the section shows its error, if
// any, and the task's entry its last success.
func TestTheBackupIsRunAndReportedThroughItsTask(t *testing.T) {
	h, r := backupFixture(t, nil)
	body := page(h)
	if strings.Contains(body, "Back up now") || strings.Contains(body, "Last successful backup") || strings.Contains(body, `action="/operator/settings/backup"`) {
		t.Fatalf("the backup section still has its own last success or button:\n%s", body)
	}
	if !strings.Contains(body, `action="/operator/settings/maintenance/backup/run"`) {
		t.Fatalf("the backup task has no Run now:\n%s", body)
	}
	if _, err := r.RunWait(context.Background(), backup.TaskName); err != nil {
		t.Fatal(err)
	}
	entry := section(t, page(h), backup.TaskName)
	lastSuccess := entry[strings.Index(entry, `data-testid="task-last-success"`):]
	if !strings.Contains(lastSuccess[:strings.Index(lastSuccess, "</dd>")], "2026-06-01 12:00 UTC") {
		t.Errorf("the backup task's last success is not the run:\n%s", entry)
	}
	if rec := serve(h, http.MethodPost, "/backup", true); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("the old back up now route answers %d", rec.Code)
	}
}

type staticStatus backup.Status

func (s staticStatus) Read(context.Context) (backup.Status, error) { return backup.Status(s), nil }

type failingStatus struct{}

func (failingStatus) Read(context.Context) (backup.Status, error) {
	return backup.Status{}, errors.New("database is locked")
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestHealthDetails(t *testing.T) {
	tests := []struct {
		name   string
		status BackupReader
		want   map[string]string
	}{
		{"never", staticStatus{}, map[string]string{"backup": "never"}},
		{"ok", staticStatus{LastSuccess: lastOK}, map[string]string{"backup": "ok", "backup_last_success": "2026-03-09T02:30:00Z"}},
		{"failed keeps the last success", staticStatus{LastSuccess: lastOK, LastError: "x"}, map[string]string{"backup": "failed", "backup_last_success": "2026-03-09T02:30:00Z"}},
		{"failed before any success", staticStatus{LastError: "x"}, map[string]string{"backup": "failed"}},
		{"unreadable", failingStatus{}, map[string]string{"backup": "unknown"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := HealthDetails(tc.status, quietLog())(context.Background())
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

// The health check reads the backup's last success from the backup task's
// runs (ADR-00061).
func TestHealthDetailsReadTheBackupTasksRuns(t *testing.T) {
	_, _, d := integrationsFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes))
	runs := maintenance.NewStore(d)
	details := HealthDetails(backup.Statuses{Runs: runs}, quietLog())
	if got := details(context.Background()); got[HealthBackupKey] != BackupNever {
		t.Fatalf("before any run: %v", got)
	}
	recordRun(t, runs, maintenance.Run{ID: "b1", Task: backup.TaskName, Started: lastOK, Outcome: maintenance.OutcomeOK})
	recordRun(t, runs, maintenance.Run{ID: "s1", Task: "sweeps", Started: lastOK.Add(time.Hour), Outcome: maintenance.OutcomeFailed, Error: "x"})
	if got := details(context.Background()); got[HealthBackupKey] != BackupOK || got[HealthBackupTimeKey] != "2026-03-09T02:30:00Z" {
		t.Fatalf("after a backup, and another task failing: %v", got)
	}
	recordRun(t, runs, maintenance.Run{ID: "b2", Task: backup.TaskName, Started: lastOK.Add(24 * time.Hour), Outcome: maintenance.OutcomeFailed, Error: "disk full"})
	if got := details(context.Background()); got[HealthBackupKey] != BackupFailed || got[HealthBackupTimeKey] != "2026-03-09T02:30:00Z" {
		t.Fatalf("after a failed backup: %v", got)
	}
}

// When the backup task's runs cannot be read, the health check says
// "unknown" with no time, rather than guessing ok or failed.
func TestHealthDetailsSayUnknownWhenTheRunsCannotBeRead(t *testing.T) {
	_, _, d := integrationsFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes))
	runs := maintenance.NewStore(d)
	recordRun(t, runs, maintenance.Run{ID: "b1", Task: backup.TaskName, Started: lastOK, Outcome: maintenance.OutcomeOK})
	if _, err := d.Exec(`DROP TABLE maintenance_runs`); err != nil {
		t.Fatal(err)
	}
	got := HealthDetails(backup.Statuses{Runs: runs}, quietLog())(context.Background())
	if len(got) != 1 || got[HealthBackupKey] != BackupUnknown {
		t.Fatalf("details = %v, want only backup=unknown", got)
	}
}

// The health route is unauthenticated (ADR-00029): whatever the job recorded,
// only a status word and a timestamp may come out.
func TestHealthDetailsLeakNothing(t *testing.T) {
	secrets := []string{"/data/backups/db-2026.sqlite", "my-bucket", "https://s3.example.internal:9000", "AccessDenied: invalid key"}
	st := staticStatus{
		LastSuccess: lastOK,
		LastError:   strings.Join(secrets, " "),
		Destination: backup.DestinationRemote,
	}
	b, err := json.Marshal(HealthDetails(st, quietLog())(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		if strings.Contains(string(b), s) {
			t.Errorf("health detail leaks %q: %s", s, b)
		}
	}
	var got map[string]string
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for k := range got {
		if k != HealthBackupKey && k != HealthBackupTimeKey {
			t.Errorf("unexpected health key %q", k)
		}
	}
}

func TestErrorShownWithSecretsRedacted(t *testing.T) {
	const keyID, secret = "AKIAE2EKEYID", "s3cr3t/Value+xyz"
	msg := `upload "snap.db": Put "http://s3.local/b/snap.db": 403 InvalidAccessKeyId ` + keyID + ` signature ` + secret + ` for ` + keyID
	// A run that fails with msg leaves it in the backup section and the
	// task's runs table.
	h, r := backupFixture(t, errors.New(msg), keyID, "", secret)
	if _, err := r.RunWait(context.Background(), backup.TaskName); err != nil {
		t.Fatal(err)
	}
	body := page(h)
	if strings.Contains(body, keyID) || strings.Contains(body, secret) {
		t.Fatalf("response contains a secret:\n%s", body)
	}
	backupSection := body[strings.Index(body, `data-testid="backup"`):]
	backupSection = backupSection[:strings.Index(backupSection, "</section>")]
	for name, part := range map[string]string{"backup section": backupSection, "runs table": section(t, body, backup.TaskName)} {
		if !strings.Contains(part, "upload &#34;snap.db&#34;") || !strings.Contains(part, "[redacted]") {
			t.Errorf("the %s should keep the rest of the error, with [redacted] in place of secrets:\n%s", name, part)
		}
	}
}
