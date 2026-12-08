package settings

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/maintenance"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// maintenancePath is where a task's Run now posts, below Pattern.
const maintenancePath = Pattern + "/maintenance"

// recentRuns is how many runs of a task the page lists.
const recentRuns = 5

// tabsScriptPath switches the Integrations and Maintenance tabs.
const tabsScriptPath = "/static/tabs.js"

// lastRunText is what a tab's dot says, for its accessible name.
func lastRunText(last maintenance.State) string {
	if last == maintenance.StateNever {
		return ", not run yet"
	}
	return ", last run " + string(last)
}

// Maintenance is what the page uses from the maintenance runner (ADR-00061).
// *maintenance.Runner satisfies it; the live runner must be passed, so Run now
// queues on the one that runs the schedule.
type Maintenance interface {
	// Tasks are the registered tasks' names.
	Tasks() []string
	Overview(ctx context.Context, recent int) ([]maintenance.Status, error)
	RunNow(task string) error
}

type maintenanceView struct {
	// Problem is a refusal to show above the tasks.
	Problem string
	// Tasks are in registration order, one tab each; exactly one is Selected.
	Tasks []taskView
}

type taskView struct {
	// Name keys the task's forms and ids; Label is what the page calls it.
	Name, Label, Schedule string
	// State is "Running", "Queued" or empty.
	State string
	// Recent are the latest runs, newest first; the first is the last run.
	Recent []runView
	// LastSuccess is when the last ok run started; empty when none has.
	LastSuccess string
	RunAction   string
	// Last is the last run's outcome, ok or failed, or never when the task
	// has not run; it tints the tab's dot.
	Last maintenance.State
	// Selected marks the task whose tab is open (selectTask).
	Selected bool
	// Backup is where snapshots go and the last error, on the backup task's
	// tab alone.
	Backup *backupView
}

type runView struct {
	Started string
	// Outcome is "ok" or "failed", also the tag's tint.
	Outcome string
	Took    string
	// Summary is the run's summary, or its error when it failed.
	Summary string
}

// maintenanceView is the section with the tab of posted open, when it names
// a task; otherwise selectTask chooses.
func (h *handler) maintenanceView(ctx context.Context, problem, posted string) (maintenanceView, error) {
	v := maintenanceView{Problem: problem}
	if h.Integrations.Maintenance == nil {
		return v, nil
	}
	sts, err := h.Integrations.Maintenance.Overview(ctx, recentRuns)
	if err != nil {
		return maintenanceView{}, fmt.Errorf("read maintenance tasks: %w", err)
	}
	for _, st := range sts {
		tv := taskView{
			Name: st.Name, Label: st.Label, Schedule: st.Schedule,
			RunAction: maintenancePath + "/" + st.Name + "/run",
			Last:      maintenance.StateNever,
		}
		switch {
		case st.Running:
			tv.State = "Running"
		case st.Queued:
			tv.State = "Queued"
		}
		for _, r := range st.Recent {
			tv.Recent = append(tv.Recent, h.runView(r))
		}
		if len(st.Recent) > 0 {
			tv.Last = maintenance.StateOK
			if st.Recent[0].Outcome == maintenance.OutcomeFailed {
				tv.Last = maintenance.StateFailed
			}
		}
		if st.LastSuccess != nil {
			tv.LastSuccess = st.LastSuccess.Started.UTC().Format(timeLayout)
		}
		if st.Name == backup.TaskName {
			bv, err := h.backupView(ctx)
			if err != nil {
				return maintenanceView{}, fmt.Errorf("read backup status: %w", err)
			}
			tv.Backup = &bv
		}
		v.Tasks = append(v.Tasks, tv)
	}
	if i := selectTask(v.Tasks, posted); i >= 0 {
		v.Tasks[i].Selected = true
	}
	return v, nil
}

// selectTask is the index of the tab to open: the task whose Run now was just
// posted, so the tab the person was on survives the section's swap; otherwise
// the first task whose last run failed; otherwise the first task. It is -1
// only when there are no tasks.
func selectTask(tasks []taskView, posted string) int {
	if i := slices.IndexFunc(tasks, func(t taskView) bool { return t.Name == posted }); i >= 0 {
		return i
	}
	if i := slices.IndexFunc(tasks, func(t taskView) bool { return t.Last == maintenance.StateFailed }); i >= 0 {
		return i
	}
	if len(tasks) == 0 {
		return -1
	}
	return 0
}

func (h *handler) runView(r maintenance.Run) runView {
	v := runView{
		Started: r.Started.UTC().Format(timeLayout),
		Outcome: string(r.Outcome),
		Took:    tookText(r.Finished.Sub(r.Started)),
		Summary: r.Summary,
	}
	if r.Outcome == maintenance.OutcomeFailed {
		// A task's error may quote a configured credential, as the backup's can.
		v.Summary = h.redact(r.Error)
	}
	return v
}

// tookText is how long a run took, to the second; "<1s" for a run that took
// less, which rounding would show as 0s.
func tookText(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	return d.Round(time.Second).String()
}

// task returns the name in the URL when it is a registered task.
func (h *handler) task(r *http.Request) (string, bool) {
	if h.Integrations.Maintenance == nil {
		return "", false
	}
	name := chi.URLParam(r, "task")
	return name, slices.Contains(h.Integrations.Maintenance.Tasks(), name)
}

func (h *handler) runTask(w http.ResponseWriter, r *http.Request) {
	name, ok := h.task(r)
	if !ok {
		layout.WriteError(w, r, layout.ErrNotFound)
		return
	}
	if err := h.Integrations.Maintenance.RunNow(name); err != nil {
		layout.WriteError(w, r, fmt.Errorf("run %s now: %w", name, err))
		return
	}
	h.maintenanceOutcome(w, r, http.StatusOK, "", name)
}

// maintenanceOutcome answers a maintenance post: the maintenance section for
// HTMX, always a 200 since htmx does not swap a 4xx; otherwise a redirect back
// to the page after a success, and the whole page with the problem after a
// refusal. The section opens the tab of task, the one posted.
func (h *handler) maintenanceOutcome(w http.ResponseWriter, r *http.Request, status int, problem, task string) {
	htmx := r.Header.Get("HX-Request") == "true"
	if !htmx && problem == "" {
		http.Redirect(w, r, Pattern, http.StatusSeeOther)
		return
	}
	if htmx {
		mv, err := h.maintenanceView(r.Context(), problem, task)
		if err != nil {
			layout.WriteError(w, r, err)
			return
		}
		layout.Render(w, r, http.StatusOK, maintenanceSection(mv))
		return
	}
	p, err := h.pageView(r.Context(), pageInput{maintenanceProblem: problem, task: task})
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	layout.Render(w, r, status, settingsPage(p))
}
