package settings

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/maintenance"
	store "github.com/kaecyra/gobbler/internal/settings"
)

var runStart = time.Date(2026, 6, 1, 3, 0, 0, 0, time.UTC)

// noon is the fixture runner's stopped clock.
var noon = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// maintenanceFixture is the page over a real runner, store and database with
// two tasks, "sweep" and "prices", both daily at 03:00. The runner's clock is
// stopped at noon and its timer never fires, so the 03:00 runs never come due
// and only Run now runs a task, whatever the time the test runs at.
func maintenanceFixture(t *testing.T, key []byte, secrets ...string) (http.Handler, *maintenance.Runner, *maintenance.Store, *store.Store) {
	t.Helper()
	_, s, d := integrationsFixture(t, key)
	runs := maintenance.NewStore(d)
	daily, err := maintenance.Daily("03:00")
	if err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context) (maintenance.Result, error) {
		return maintenance.Result{Summary: "swept 2", Counts: map[string]int64{"deleted": 2}}, nil
	}
	r, err := maintenance.NewRunner(runs, []maintenance.Task{
		{Name: "sweep", Schedule: daily, Run: ok},
		{Name: "prices", Schedule: daily, Run: ok},
	}, maintenance.WithClock(func() time.Time { return noon }, func(time.Duration) <-chan time.Time { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	r.Start(context.Background())
	t.Cleanup(r.Stop)
	h := Routes(Deps{Backup: &fakeBackup{}, Secrets: secrets, Integrations: Integrations{Store: s, Sections: []Section{testSection}, Maintenance: r}})
	return h, r, runs, s
}

func recordRun(t *testing.T, s *maintenance.Store, r maintenance.Run) {
	t.Helper()
	if r.Finished.IsZero() {
		r.Finished = r.Started.Add(3 * time.Second)
	}
	if err := s.Record(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

// section is the part of body for one task.
func section(t *testing.T, body, task string) string {
	t.Helper()
	i := strings.Index(body, `data-testid="task-`+task+`"`)
	if i < 0 {
		t.Fatalf("no task %s on the page:\n%s", task, body)
	}
	rest := body[i:]
	if j := strings.Index(rest[1:], `<div class="task"`); j >= 0 {
		rest = rest[:j+1]
	}
	return rest
}

// ADR-00061 obligation 4: the page lists each task with its last run and its
// last success.
func TestMaintenanceListsTasksWithLastRunAndLastSuccess(t *testing.T) {
	h, _, runs, _ := maintenanceFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes), "AKIDSECRET")
	recordRun(t, runs, maintenance.Run{ID: "r1", Task: "sweep", Started: runStart, Outcome: maintenance.OutcomeOK, Summary: "swept 4"})
	recordRun(t, runs, maintenance.Run{ID: "r2", Task: "sweep", Started: runStart.Add(time.Hour), Outcome: maintenance.OutcomeFailed, Error: "upload with AKIDSECRET refused"})

	body := page(h)
	if !strings.Contains(body, `data-testid="maintenance"`) || !strings.Contains(body, ">Maintenance</h2>") {
		t.Fatalf("no maintenance section:\n%s", body)
	}
	sweep := section(t, body, "sweep")
	// The last run is the first row of the runs table, newest first; there is
	// no separate last-run line repeating it.
	if strings.Contains(sweep, `data-testid="task-last-run"`) {
		t.Errorf("the task has a last-run line beside its runs table:\n%s", sweep)
	}
	lastRun := sweep[strings.Index(sweep, `data-testid="task-run"`):]
	lastRun = lastRun[:strings.Index(lastRun, "</tr>")]
	for _, want := range []string{"2026-06-01 04:00 UTC", `class="tag failed"`, "upload with [redacted] refused"} {
		if !strings.Contains(lastRun, want) {
			t.Errorf("the first run row should show %q:\n%s", want, lastRun)
		}
	}
	lastSuccess := sweep[strings.Index(sweep, `data-testid="task-last-success"`):]
	lastSuccess = lastSuccess[:strings.Index(lastSuccess, "</dd>")]
	if !strings.Contains(lastSuccess, "2026-06-01 03:00 UTC") {
		t.Errorf("last success should be the ok run:\n%s", lastSuccess)
	}
	if n := strings.Count(sweep, `data-testid="task-run"`); n != 2 {
		t.Errorf("sweep lists %d runs, want 2", n)
	}
	for _, want := range []string{"Daily at 03:00", "swept 4", "3s", `action="/operator/settings/maintenance/sweep/run"`} {
		if !strings.Contains(sweep, want) {
			t.Errorf("sweep should show %q", want)
		}
	}
	if strings.Contains(body, "AKIDSECRET") {
		t.Error("the page shows a configured credential from a run's error")
	}

	prices := section(t, body, "prices")
	for _, want := range []string{`data-testid="task-last-success">Never`} {
		if !strings.Contains(strings.Join(strings.Fields(prices), ""), strings.ReplaceAll(want, " ", "")) {
			t.Errorf("a task that never ran should show %s:\n%s", want, prices)
		}
	}
	if strings.Contains(prices, `data-testid="task-runs"`) {
		t.Error("a task that never ran should list no runs table")
	}
}

func TestNoTasksShowNoMaintenanceSection(t *testing.T) {
	r, err := maintenance.NewRunner(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, deps := range map[string]Deps{
		"no runner":     {Backup: &fakeBackup{}},
		"runner, empty": {Backup: &fakeBackup{}, Integrations: Integrations{Maintenance: r}},
	} {
		body := serve(Routes(deps), http.MethodGet, "/", false).Body.String()
		if strings.Contains(body, "Maintenance") || strings.Contains(body, `id="maintenance"`) {
			t.Errorf("%s: the page shows a maintenance section with no task registered", name)
		}
		if rec := postForm(Routes(deps), "/maintenance/sweep/run", false); rec.Code != http.StatusNotFound {
			t.Errorf("%s: Run now of no task = %d, want 404", name, rec.Code)
		}
	}
}

// ADR-00061 obligation 4: Run now records a run.
func TestRunNowRecordsARun(t *testing.T) {
	h, r, _, _ := maintenanceFixture(t, nil)
	for _, htmx := range []bool{false, true} {
		rec := postForm(h, "/maintenance/sweep/run", htmx)
		switch {
		case !htmx && (rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != Pattern):
			t.Fatalf("Run now without script: %d to %q", rec.Code, rec.Header().Get("Location"))
		case htmx && (rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="maintenance"`) || strings.Contains(rec.Body.String(), "<html")):
			t.Fatalf("Run now with htmx: %d\n%s", rec.Code, rec.Body)
		}
		deadline := time.Now().Add(5 * time.Second)
		want := 1
		if htmx {
			want = 2
		}
		for {
			sts, err := r.Overview(context.Background(), 5)
			if err != nil {
				t.Fatal(err)
			}
			if len(sts[0].Recent) == want {
				if sts[0].Recent[0].Summary != "swept 2" || len(sts[1].Recent) != 0 {
					t.Fatalf("after Run now: %+v", sts)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("Run now recorded %d runs, want %d", len(sts[0].Recent), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if rec := postForm(h, "/maintenance/nope/run", false); rec.Code != http.StatusNotFound {
		t.Fatalf("Run now of an unknown task = %d, want 404", rec.Code)
	}
}

// The push URL is a write-only secret: it is saved, kept by a blank submit,
// cleared, and never sent back.
func TestPushURLIsWriteOnly(t *testing.T) {
	const pushURL = "https://kuma.lab/api/push/T0kenValue123?status=up&msg=OK&ping="
	ctx := context.Background()
	h, _, _, s := maintenanceFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes))
	field := maintenance.KumaField("sweep")

	body := section(t, page(h), "sweep")
	if !strings.Contains(body, `name="push_url"`) || !strings.Contains(body, "Not set") {
		t.Fatalf("the task should offer an empty push URL field:\n%s", body)
	}

	var bodies []string
	rec := postForm(h, "/maintenance/sweep/push-url", false, "push_url", pushURL)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d", rec.Code)
	}
	bodies = append(bodies, rec.Body.String())
	if got, err := s.Secret(ctx, field); err != nil || got != pushURL {
		t.Fatalf("stored = %q, %v", got, err)
	}
	if other, _ := s.SecretState(ctx, maintenance.KumaField("prices")); other != store.StateUnset {
		t.Fatal("saving one task's push URL set another's")
	}
	rec = postForm(h, "/maintenance/sweep/push-url", true, "push_url", "")
	bodies = append(bodies, rec.Body.String(), page(h))
	if got, _ := s.Secret(ctx, field); got != pushURL {
		t.Fatalf("a blank submit changed the push URL to %q", got)
	}
	sweep := section(t, page(h), "sweep")
	for _, want := range []string{" Saved</span>", `placeholder="` + savedPlaceholder + `"`, `<form id="clear-push-sweep"`} {
		if !strings.Contains(sweep, want) {
			t.Errorf("a saved push URL should show %s", want)
		}
	}
	for _, b := range bodies {
		if strings.Contains(b, "T0kenValue123") {
			t.Fatalf("a response contains the push URL:\n%s", b)
		}
	}

	rec = postForm(h, "/maintenance/sweep/push-url/clear", true)
	if rec.Code != http.StatusOK || !strings.Contains(section(t, rec.Body.String(), "sweep"), "Not set") {
		t.Fatalf("clear: %d\n%s", rec.Code, rec.Body)
	}
	if st, _ := s.SecretState(ctx, field); st != store.StateUnset {
		t.Fatalf("after clear state = %v", st)
	}
	if rec := postForm(h, "/maintenance/nope/push-url", false, "push_url", pushURL); rec.Code != http.StatusNotFound {
		t.Fatalf("push URL of an unknown task = %d, want 404", rec.Code)
	}
	if rec := postForm(h, "/maintenance/nope/push-url/clear", false); rec.Code != http.StatusNotFound {
		t.Fatalf("clear of an unknown task = %d, want 404", rec.Code)
	}
}

func TestPushURLRefusals(t *testing.T) {
	tests := []struct {
		name   string
		key    []byte
		value  string
		status int
		want   string
	}{
		{"not a URL", bytes.Repeat([]byte{1}, store.KeyBytes), "kuma.lab/api/push/abc", http.StatusUnprocessableEntity, "must be an http or https address"},
		{"too long", bytes.Repeat([]byte{1}, store.KeyBytes), "https://kuma.lab/" + strings.Repeat("a", store.MaxValueBytes), http.StatusUnprocessableEntity, "too long"},
		{"no key", nil, "https://kuma.lab/api/push/abc", http.StatusUnprocessableEntity, "encryption key is missing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _, s := maintenanceFixture(t, tc.key)
			rec := postForm(h, "/maintenance/sweep/push-url", false, "push_url", tc.value)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("%d, want %d with %q:\n%s", rec.Code, tc.status, tc.want, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "api/push/abc") {
				t.Fatal("the refusal repeats the push URL")
			}
			rec = postForm(h, "/maintenance/sweep/push-url", true, "push_url", tc.value)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-testid="maintenance-problem"`) {
				t.Fatalf("htmx refusal: %d\n%s", rec.Code, rec.Body)
			}
			if st, err := s.SecretState(context.Background(), maintenance.KumaField("sweep")); err != nil || st != store.StateUnset {
				t.Fatalf("a refused push URL was stored: %v %v", st, err)
			}
		})
	}
}

// overviewFailing is a runner whose overview cannot be read.
type overviewFailing struct{}

func (overviewFailing) Tasks() []string { return []string{"sweep"} }
func (overviewFailing) Overview(context.Context, int) ([]maintenance.Status, error) {
	return nil, errors.New("database is locked")
}
func (overviewFailing) RunNow(string) error { return nil }
func (overviewFailing) RunWait(context.Context, string) (maintenance.Run, error) {
	return maintenance.Run{}, nil
}

func TestFailedOverviewFailsThePage(t *testing.T) {
	h := Routes(Deps{Backup: &fakeBackup{}, Integrations: Integrations{Maintenance: overviewFailing{}}})
	if rec := serve(h, http.MethodGet, "/", false); rec.Code != http.StatusInternalServerError {
		t.Fatalf("page with an unreadable overview = %d, want 500", rec.Code)
	}
}

func TestRunningAndQueuedAreShown(t *testing.T) {
	sts := []maintenance.Status{{Name: "a", Schedule: "Every hour", Running: true}, {Name: "b", Schedule: "Every hour", Queued: true}}
	h := &handler{Deps: Deps{Integrations: Integrations{Maintenance: fixedOverview(sts)}}}
	v, err := h.maintenanceView(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Tasks[0].State != "Running" || v.Tasks[1].State != "Queued" {
		t.Fatalf("states = %q, %q", v.Tasks[0].State, v.Tasks[1].State)
	}
	if v.Tasks[0].Push != nil {
		t.Fatal("with no settings store the page should offer no push URL field")
	}
}

type fixedOverview []maintenance.Status

func (f fixedOverview) Tasks() []string {
	names := make([]string, len(f))
	for i, st := range f {
		names[i] = st.Name
	}
	return names
}
func (f fixedOverview) Overview(context.Context, int) ([]maintenance.Status, error) {
	return f, nil
}
func (f fixedOverview) RunNow(string) error { return nil }
func (f fixedOverview) RunWait(context.Context, string) (maintenance.Run, error) {
	return maintenance.Run{}, nil
}

// A run under a second shows as "<1s", not the "0s" rounding gives.
func TestTookText(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "<1s", 400 * time.Millisecond: "<1s", time.Second: "1s", 2600 * time.Millisecond: "3s", 90 * time.Second: "1m30s"} {
		if got := tookText(d); got != want {
			t.Errorf("tookText(%s) = %q, want %q", d, got, want)
		}
	}
}
