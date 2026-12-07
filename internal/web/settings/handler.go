package settings

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/maintenance"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Pattern is where the router mounts Routes. It sits under the operator
// area, which layout.OperatorPaths keeps to an operator alone (ADR-00018).
const Pattern = layout.OperatorPath + "/settings"

// backupPath is where "back up now" posts.
const backupPath = Pattern + "/backup"

// LegacyPattern is where the page used to be. The router answers a GET there
// with a permanent redirect to Pattern, so old bookmarks still arrive.
const LegacyPattern = "/settings"

// Backup is what the page reads of the backup: its status, which
// backup.Statuses reads from the backup task's runs (ADR-00061). A Backup that
// is also a BackupReader is read with the request's context. "Back up now"
// queues the backup task on the maintenance runner, so it runs the same job
// as the schedule, one run at a time.
type Backup interface {
	StatusReader
}

// Deps is what the routes need.
type Deps struct {
	Backup Backup
	// Secrets are the configured credential values (S3 access key id and
	// secret access key). Each occurrence in the backup's last error and in a
	// maintenance run's error is replaced before the page shows it, so the
	// page does not depend on the job's error text being clean.
	Secrets []string
	// Integrations are the integration secrets the page lists (ADR-00057).
	// The zero value shows none.
	Integrations Integrations
}

// Routes returns the routes of the settings page, relative to Pattern.
func Routes(d Deps) chi.Router {
	h := &handler{Deps: d}
	r := chi.NewRouter()
	r.Get("/", h.show)
	r.Post("/backup", h.backupNow)
	r.Post("/secrets/{integration}/{field}/clear", h.clearSecret)
	r.Post("/values/{integration}", h.saveValues)
	r.Post("/maintenance/{task}/run", h.runTask)
	r.Post("/maintenance/{task}/push-url", h.savePushURL)
	r.Post("/maintenance/{task}/push-url/clear", h.clearPushURL)
	return r
}

const redactedText = "[redacted]"

// view builds the backup section from the backup's status with the secrets
// removed from the error.
func (h *handler) view(ctx context.Context, outcome string) (backupView, error) {
	var st backup.Status
	if r, ok := h.Backup.(BackupReader); ok {
		var err error
		if st, err = r.Read(ctx); err != nil {
			return backupView{}, err
		}
	} else {
		st = h.Backup.Status()
	}
	st.LastError = h.redact(st.LastError)
	return newBackupView(st, outcome), nil
}

// redact replaces each configured secret in s. Longer secrets go first so one
// that contains another is replaced whole.
func (h *handler) redact(s string) string {
	secrets := slices.DeleteFunc(slices.Clone(h.Secrets), func(s string) bool { return s == "" })
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	for _, sec := range secrets {
		s = strings.ReplaceAll(s, sec, redactedText)
	}
	return s
}

type handler struct {
	Deps
	// running is set while a request waits for the backup it queued, so a
	// double submit does not queue a second run behind the first.
	running atomic.Bool
}

func (h *handler) show(w http.ResponseWriter, r *http.Request) {
	iv, err := h.integrationsView(r.Context(), "", entered{})
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	mv, err := h.maintenanceView(r.Context(), "")
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	bv, err := h.view(r.Context(), outcomeNone)
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	layout.Render(w, r, http.StatusOK, settingsPage(bv, iv, mv))
}

// backupNow runs the backup task through the maintenance runner and waits for
// its run (ADR-00061). The run belongs to the runner, so a client that gives
// up stops only the wait, never the backup.
func (h *handler) backupNow(w http.ResponseWriter, r *http.Request) {
	if h.Integrations.Maintenance == nil || !slices.Contains(h.Integrations.Maintenance.Tasks(), backup.TaskName) {
		layout.WriteError(w, r, layout.ErrNotFound)
		return
	}
	outcome := outcomeRunning
	if h.running.CompareAndSwap(false, true) {
		run, err := h.Integrations.Maintenance.RunWait(r.Context(), backup.TaskName)
		h.running.Store(false)
		if err != nil {
			layout.WriteError(w, r, fmt.Errorf("back up now: %w", err))
			return
		}
		// A failed run is recorded with its error, which the section shows
		// beside this outcome.
		outcome = outcomeOK
		if run.Outcome == maintenance.OutcomeFailed {
			outcome = outcomeFailed
		}
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, Pattern, http.StatusSeeOther)
		return
	}
	bv, err := h.view(r.Context(), outcome)
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	// A failed backup is a 200: htmx 2 does not swap a 4xx, and the outcome
	// is the content of the response, not a fault of the request.
	layout.Render(w, r, http.StatusOK, backupSection(bv))
}
