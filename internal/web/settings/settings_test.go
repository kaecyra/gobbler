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

// fakeBackup is a backup status as the page reads it, with no context, as the
// operator overview reads it too.
type fakeBackup struct {
	status backup.Status
}

func (f *fakeBackup) Status() backup.Status { return f.status }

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
			name:    "never backed up",
			status:  backup.Status{Destination: backup.DestinationRemote},
			want:    []string{"No backup has completed yet.", "uploaded to S3"},
			notWant: []string{"Last successful backup", "Last backup failed"},
		},
		{
			name:    "healthy",
			status:  backup.Status{LastSuccess: lastOK, Destination: backup.DestinationRemote},
			want:    []string{"Last successful backup", "2026-03-09 02:30 UTC", "uploaded to S3"},
			notWant: []string{"No backup has completed", "Last backup failed", "Local only"},
		},
		{
			name:   "last run failed",
			status: backup.Status{LastSuccess: lastOK, LastError: "upload: access denied", Destination: backup.DestinationRemote},
			want:   []string{"Last backup failed: upload: access denied", "2026-03-09 02:30 UTC"},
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
			got := render(t, newBackupView(tc.status, outcomeNone))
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

// backupFixture is the page over a real runner, store and database whose
// backup task runs run, with the backup's status read from the task's runs as
// serve wires it. As in maintenanceFixture, the runner's clock is stopped at
// noon, so only Back up now or Run now runs the task.
func backupFixture(t *testing.T, run func(context.Context) (maintenance.Result, error), secrets ...string) (http.Handler, *maintenance.Store) {
	t.Helper()
	_, _, d := integrationsFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes))
	runs := maintenance.NewStore(d)
	daily, err := maintenance.Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	r, err := maintenance.NewRunner(runs, []maintenance.Task{{Name: backup.TaskName, Schedule: daily, Run: run}},
		maintenance.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		maintenance.WithClock(func() time.Time { return noon }, func(time.Duration) <-chan time.Time { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())
	t.Cleanup(r.Stop)
	statuses := backup.Statuses{Runs: runs, Remote: true}
	return Routes(Deps{Backup: statuses, Secrets: secrets, Integrations: Integrations{Maintenance: r}}), runs
}

func backedUp(context.Context) (maintenance.Result, error) {
	return maintenance.Result{Summary: "1.0 MiB snapshot; 1 kept here"}, nil
}

// backupRuns is how many runs of the backup task are recorded.
func backupRuns(t *testing.T, runs *maintenance.Store) int {
	t.Helper()
	h, err := runs.History(context.Background(), backup.TaskName, 10)
	if err != nil {
		t.Fatal(err)
	}
	return len(h.Recent)
}

func TestBackupNowHTMXShowsOutcome(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		h, runs := backupFixture(t, backedUp)
		rec := serve(h, http.MethodPost, "/backup", true)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || backupRuns(t, runs) != 1 {
			t.Fatalf("status %d runs %d", rec.Code, backupRuns(t, runs))
		}
		if !strings.Contains(body, outcomeOK) || !strings.Contains(body, "2026-06-01 12:00 UTC") || strings.Contains(body, "<html") {
			t.Fatalf("want a fragment with the new status, got %s", body)
		}
	})
	t.Run("failure is a swappable 200 showing the error", func(t *testing.T) {
		h, _ := backupFixture(t, func(context.Context) (maintenance.Result, error) {
			return maintenance.Result{}, errors.New("upload: access denied")
		})
		rec := serve(h, http.MethodPost, "/backup", true)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, outcomeFailed) || !strings.Contains(body, "upload: access denied") {
			t.Fatalf("status %d body %s", rec.Code, body)
		}
	})
}

func TestBackupNowWithoutHTMXRedirects(t *testing.T) {
	h, runs := backupFixture(t, backedUp)
	rec := serve(h, http.MethodPost, "/backup", false)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != Pattern || backupRuns(t, runs) != 1 {
		t.Fatalf("status %d location %q runs %d", rec.Code, rec.Header().Get("Location"), backupRuns(t, runs))
	}
}

// With no backup task registered there is nothing for Back up now to run.
func TestBackupNowWithoutTheBackupTaskIsNotFound(t *testing.T) {
	for name, deps := range map[string]Deps{
		"no runner":       {Backup: &fakeBackup{}},
		"no backup task":  {Backup: &fakeBackup{}, Integrations: Integrations{Maintenance: fixedOverview{{Name: "sweep"}}}},
		"an empty runner": {Backup: &fakeBackup{}, Integrations: Integrations{Maintenance: fixedOverview{}}},
	} {
		t.Run(name, func(t *testing.T) {
			if rec := serve(Routes(deps), http.MethodPost, "/backup", true); rec.Code != http.StatusNotFound {
				t.Fatalf("status %d, want 404", rec.Code)
			}
		})
	}
}

func TestDoubleSubmitStartsOneRun(t *testing.T) {
	entered, gate := make(chan struct{}, 1), make(chan struct{})
	h, runs := backupFixture(t, func(ctx context.Context) (maintenance.Result, error) {
		entered <- struct{}{}
		<-gate
		return backedUp(ctx)
	})
	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- serve(h, http.MethodPost, "/backup", true) }()
	<-entered

	secondDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { secondDone <- serve(h, http.MethodPost, "/backup", true) }()
	select {
	case second := <-secondDone:
		if !strings.Contains(second.Body.String(), outcomeRunning) {
			t.Fatalf("second submit should report a running backup, got %s", second.Body)
		}
	case <-time.After(2 * time.Second):
		close(gate) // do not leave the first run blocked
		t.Fatal("second submit waited for the running backup instead of being refused")
	}
	close(gate)
	if rec := <-first; !strings.Contains(rec.Body.String(), outcomeOK) {
		t.Fatalf("first submit: %s", rec.Body)
	}
	if n := backupRuns(t, runs); n != 1 {
		t.Fatalf("runs = %d, want 1", n)
	}
	// The guard is released: a later submit runs again.
	serve(h, http.MethodPost, "/backup", true)
	if n := backupRuns(t, runs); n != 2 {
		t.Fatalf("runs after release = %d, want 2", n)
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
	// A run that fails with msg leaves it in the status the fragment shows.
	h, _ := backupFixture(t, func(context.Context) (maintenance.Result, error) { return maintenance.Result{}, errors.New(msg) }, keyID, "", secret)
	for _, tc := range []struct {
		name, method, target string
		htmx                 bool
	}{{"fragment", http.MethodPost, "/backup", true}, {"page", http.MethodGet, "/", false}} {
		t.Run(tc.name, func(t *testing.T) {
			body := serve(h, tc.method, tc.target, tc.htmx).Body.String()
			if strings.Contains(body, keyID) || strings.Contains(body, secret) {
				t.Fatalf("response contains a secret:\n%s", body)
			}
			if !strings.Contains(body, "upload &#34;snap.db&#34;") || !strings.Contains(body, "[redacted]") {
				t.Fatalf("the rest of the error should remain, with [redacted] in place of secrets:\n%s", body)
			}
		})
	}
}
