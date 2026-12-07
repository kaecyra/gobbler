package settings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/maintenance"
	store "github.com/kaecyra/gobbler/internal/settings"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// maintenancePath is where a task's Run now and its push URL post, below
// Pattern.
const maintenancePath = Pattern + "/maintenance"

// recentRuns is how many runs of a task the page lists.
const recentRuns = 5

// pushURLField is the push URL input's name.
const pushURLField = "push_url"

// Maintenance is what the page uses from the maintenance runner (ADR-00061).
// *maintenance.Runner satisfies it; the live runner must be passed, so Run now
// queues on the one that runs the schedule.
type Maintenance interface {
	// Tasks are the registered tasks' names.
	Tasks() []string
	Overview(ctx context.Context, recent int) ([]maintenance.Status, error)
	RunNow(task string) error
	// RunWait queues a run as RunNow does and waits for it to end.
	RunWait(ctx context.Context, task string) (maintenance.Run, error)
}

type maintenanceView struct {
	// Problem is a refusal to show above the tasks.
	Problem string
	Tasks   []taskView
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
	// Push is the task's Uptime Kuma push URL, a secret; nil when the page
	// has no settings store. PushAction is where its form posts.
	Push       *secretView
	PushAction string
}

type runView struct {
	Started string
	// Outcome is "ok" or "failed", also the tag's tint.
	Outcome string
	Took    string
	// Summary is the run's summary, or its error when it failed.
	Summary string
}

func (h *handler) maintenanceView(ctx context.Context, problem string) (maintenanceView, error) {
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
			RunAction:  maintenancePath + "/" + st.Name + "/run",
			PushAction: maintenancePath + "/" + st.Name + "/push-url",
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
		if st.LastSuccess != nil {
			tv.LastSuccess = st.LastSuccess.Started.UTC().Format(timeLayout)
		}
		if h.Integrations.Store != nil {
			sec, err := h.secretView(ctx, maintenance.KumaIntegration, SecretField{Name: st.Name, Label: "Uptime Kuma push URL"})
			if err != nil {
				return maintenanceView{}, err
			}
			sec.ClearAction = tv.PushAction + "/clear"
			sec.ClearForm = "clear-push-" + st.Name
			tv.Push = &sec
		}
		v.Tasks = append(v.Tasks, tv)
	}
	return v, nil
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
	h.maintenanceOutcome(w, r, http.StatusOK, "")
}

// savePushURL saves a task's push URL. A blank submit keeps what is stored,
// as for every secret on the page.
func (h *handler) savePushURL(w http.ResponseWriter, r *http.Request) {
	name, ok := h.task(r)
	if !ok || h.Integrations.Store == nil {
		layout.WriteError(w, r, layout.ErrNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		h.maintenanceOutcome(w, r, http.StatusBadRequest, "That form could not be read.")
		return
	}
	raw := strings.TrimSpace(r.PostForm.Get(pushURLField))
	if raw == "" {
		h.maintenanceOutcome(w, r, http.StatusOK, "")
		return
	}
	if len(raw) > store.MaxValueBytes {
		h.maintenanceOutcome(w, r, http.StatusUnprocessableEntity, "The push URL is too long.")
		return
	}
	if err := maintenance.ValidatePushURL(raw); err != nil {
		h.maintenanceOutcome(w, r, http.StatusUnprocessableEntity, "The push URL must be an http or https address.")
		return
	}
	err := h.Integrations.Store.SetSecret(r.Context(), maintenance.KumaField(name), raw)
	switch {
	case errors.Is(err, store.ErrNoKey):
		h.maintenanceOutcome(w, r, http.StatusUnprocessableEntity, "The push URL was not saved: the encryption key is missing. Set the encryption key in the environment and restart.")
		return
	case err != nil:
		layout.WriteError(w, r, fmt.Errorf("save push URL of %s: %w", name, err))
		return
	}
	h.maintenanceOutcome(w, r, http.StatusOK, "")
}

func (h *handler) clearPushURL(w http.ResponseWriter, r *http.Request) {
	name, ok := h.task(r)
	if !ok || h.Integrations.Store == nil {
		layout.WriteError(w, r, layout.ErrNotFound)
		return
	}
	if err := h.Integrations.Store.Clear(r.Context(), maintenance.KumaField(name)); err != nil {
		layout.WriteError(w, r, fmt.Errorf("clear push URL of %s: %w", name, err))
		return
	}
	h.maintenanceOutcome(w, r, http.StatusOK, "")
}

// maintenanceOutcome answers a maintenance post: the maintenance section for
// HTMX, always a 200 since htmx does not swap a 4xx; otherwise a redirect back
// to the page after a success, and the whole page with the problem after a
// refusal.
func (h *handler) maintenanceOutcome(w http.ResponseWriter, r *http.Request, status int, problem string) {
	htmx := r.Header.Get("HX-Request") == "true"
	if !htmx && problem == "" {
		http.Redirect(w, r, Pattern, http.StatusSeeOther)
		return
	}
	mv, err := h.maintenanceView(r.Context(), problem)
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	if htmx {
		layout.Render(w, r, http.StatusOK, maintenanceSection(mv))
		return
	}
	iv, err := h.integrationsView(r.Context(), "", entered{})
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	bv, err := h.view(r.Context())
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	layout.Render(w, r, status, settingsPage(bv, iv, mv))
}
