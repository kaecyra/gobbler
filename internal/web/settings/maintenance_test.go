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

// indexOf is strings.Index, failing the test with s when sub is not in it.
func indexOf(t *testing.T, s, sub string) int {
	t.Helper()
	i := strings.Index(s, sub)
	if i < 0 {
		t.Fatalf("no %s in:\n%s", sub, s)
	}
	return i
}

// after is s from the first sub on, failing the test when sub is not in it.
func after(t *testing.T, s, sub string) string {
	t.Helper()
	return s[indexOf(t, s, sub):]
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
	lastSuccess = lastSuccess[:strings.Index(lastSuccess, "</b>")]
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

// overviewFailing is a runner whose overview cannot be read.
type overviewFailing struct{}

func (overviewFailing) Tasks() []string { return []string{"sweep"} }
func (overviewFailing) Overview(context.Context, int) ([]maintenance.Status, error) {
	return nil, errors.New("database is locked")
}
func (overviewFailing) RunNow(string) error { return nil }

func TestFailedOverviewFailsThePage(t *testing.T) {
	h := Routes(Deps{Backup: &fakeBackup{}, Integrations: Integrations{Maintenance: overviewFailing{}}})
	if rec := serve(h, http.MethodGet, "/", false); rec.Code != http.StatusInternalServerError {
		t.Fatalf("page with an unreadable overview = %d, want 500", rec.Code)
	}
}

func TestRunningAndQueuedAreShown(t *testing.T) {
	sts := []maintenance.Status{{Name: "a", Schedule: "Every hour", Running: true}, {Name: "b", Schedule: "Every hour", Queued: true}}
	h := &handler{Deps: Deps{Integrations: Integrations{Maintenance: fixedOverview(sts)}}}
	v, err := h.maintenanceView(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Tasks[0].State != "Running" || v.Tasks[1].State != "Queued" {
		t.Fatalf("states = %q, %q", v.Tasks[0].State, v.Tasks[1].State)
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

// A run under a second shows as "<1s", not the "0s" rounding gives.
func TestTookText(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "<1s", 400 * time.Millisecond: "<1s", time.Second: "1s", 2600 * time.Millisecond: "3s", 90 * time.Second: "1m30s"} {
		if got := tookText(d); got != want {
			t.Errorf("tookText(%s) = %q, want %q", d, got, want)
		}
	}
}

// The open tab is the task just posted, else the first that failed, else the
// first (docs/ui/design.md, Operator area).
func TestSelectTask(t *testing.T) {
	tasks := func(lasts ...string) []taskView {
		var ts []taskView
		for i, l := range lasts {
			ts = append(ts, taskView{Name: string(rune('a' + i)), Last: maintenance.State(l)})
		}
		return ts
	}
	for _, c := range []struct {
		name   string
		tasks  []taskView
		posted string
		want   int
	}{
		{"posted wins over a failure", tasks("ok", "failed", "ok"), "c", 2},
		{"first failed", tasks("ok", "never", "failed", "failed"), "", 2},
		{"unknown posted falls through", tasks("ok", "failed"), "nope", 1},
		{"first when none failed", tasks("never", "ok"), "", 0},
		{"none", nil, "", -1},
	} {
		if got := selectTask(c.tasks, c.posted); got != c.want {
			t.Errorf("%s: selectTask = %d, want %d", c.name, got, c.want)
		}
	}
}

// tab is the rendered tab button of task.
func tab(t *testing.T, body, task string) string {
	t.Helper()
	i := strings.Index(body, `id="maintenance-tab-`+task+`"`)
	if i < 0 {
		t.Fatalf("no tab for %s:\n%s", task, body)
	}
	start := strings.LastIndex(body[:i], "<button")
	return body[start : i+strings.Index(body[i:], "</button>")]
}

// panelTag is the opening tag of task's panel.
func panelTag(t *testing.T, body, task string) string {
	t.Helper()
	i := strings.Index(body, `data-testid="task-`+task+`"`)
	if i < 0 {
		t.Fatalf("no panel for %s:\n%s", task, body)
	}
	start := strings.LastIndex(body[:i], "<div")
	return body[start : i+strings.Index(body[i:], ">")]
}

// Each task is a tab over its panel, wired by id; the selected tab is the one
// in the tab order and only its panel is shown. The tab's dot and accessible
// name say how the last run went.
func TestMaintenanceTabs(t *testing.T) {
	h, _, runs, _ := maintenanceFixture(t, nil)
	recordRun(t, runs, maintenance.Run{ID: "r1", Task: "sweep", Started: runStart, Outcome: maintenance.OutcomeOK, Summary: "swept 4"})

	body := page(h)
	if !strings.Contains(body, `role="tablist"`) || !strings.Contains(body, `src="/static/tabs.js"`) {
		t.Fatalf("no tab list or tab script:\n%s", body)
	}
	for _, c := range []struct {
		task, dot, name string
		selected        bool
	}{
		{"sweep", `class="dot ok"`, ", last run ok", true},
		{"prices", `class="dot never"`, ", not run yet", false},
	} {
		tb := tab(t, body, c.task)
		for _, want := range []string{`role="tab"`, `aria-controls="maintenance-` + c.task + `"`, c.dot, `aria-hidden="true"`, `<span class="sr">` + c.name + `</span>`} {
			if !strings.Contains(tb, want) {
				t.Errorf("tab %s should have %s:\n%s", c.task, want, tb)
			}
		}
		sel := `aria-selected="false" tabindex="-1"`
		if c.selected {
			sel = `aria-selected="true" tabindex="0"`
		}
		if !strings.Contains(tb, sel) {
			t.Errorf("tab %s should have %s:\n%s", c.task, sel, tb)
		}
		open := panelTag(t, body, c.task)
		for _, want := range []string{`role="tabpanel"`, `id="maintenance-` + c.task + `"`, `aria-labelledby="maintenance-tab-` + c.task + `"`} {
			if !strings.Contains(open, want) {
				t.Errorf("panel %s should have %s:\n%s", c.task, want, open)
			}
		}
		if hidden := strings.Contains(open, " hidden"); hidden == c.selected {
			t.Errorf("panel %s hidden = %v, want %v:\n%s", c.task, hidden, !c.selected, open)
		}
	}

	// A failed last run opens that task's tab, with a failed dot.
	recordRun(t, runs, maintenance.Run{ID: "r2", Task: "prices", Started: runStart, Outcome: maintenance.OutcomeFailed, Error: "x"})
	prices := tab(t, page(h), "prices")
	for _, want := range []string{`aria-selected="true"`, `class="dot failed"`, `<span class="sr">, last run failed</span>`} {
		if !strings.Contains(prices, want) {
			t.Errorf("a failed task's tab should have %s:\n%s", want, prices)
		}
	}

	// Run now's swap keeps the posted task's tab open, over the failed one.
	swapped := postForm(h, "/maintenance/sweep/run", true).Body.String()
	if !strings.Contains(tab(t, swapped, "sweep"), `aria-selected="true"`) || !strings.Contains(tab(t, swapped, "prices"), `aria-selected="false"`) {
		t.Errorf("after Run now of sweep its tab is not the open one:\n%s", swapped)
	}
}
