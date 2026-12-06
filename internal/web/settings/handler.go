package settings

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/backup"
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

// Backup is what the page uses from the backup job. *backup.Runner satisfies
// it; the live Runner must be passed, never a second one, so manual and
// scheduled runs are serialised and the status is the real one (ADR-00010).
type Backup interface {
	StatusReader
	Run(ctx context.Context) (backup.Result, error)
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

// view builds the backup section from the live status with the secrets removed
// from the error.
func (h *handler) view(outcome string) backupView {
	st := h.Backup.Status()
	st.LastError = h.redact(st.LastError)
	return newBackupView(st, outcome)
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
	// running is set while a request-started backup runs, so a double submit
	// does not queue a second run behind the first.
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
	layout.Render(w, r, http.StatusOK, settingsPage(h.view(outcomeNone), iv, mv))
}

func (h *handler) backupNow(w http.ResponseWriter, r *http.Request) {
	outcome := outcomeRunning
	if h.running.CompareAndSwap(false, true) {
		outcome = h.run(r.Context())
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, Pattern, http.StatusSeeOther)
		return
	}
	// A failed backup is a 200: htmx 2 does not swap a 4xx, and the outcome
	// is the content of the response, not a fault of the request.
	layout.Render(w, r, http.StatusOK, backupSection(h.view(outcome)))
}

// run does one backup and releases the guard. The job outlives the request: a
// client that gives up must not leave a half-taken snapshot, so the request
// context's cancellation is detached.
func (h *handler) run(ctx context.Context) string {
	defer h.running.Store(false)
	if _, err := h.Backup.Run(context.WithoutCancel(ctx)); err != nil {
		// The job has already logged the failure and recorded it in Status,
		// which the page shows beside this outcome.
		return outcomeFailed
	}
	return outcomeOK
}
