package settings

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/backup"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Pattern is where the router mounts Routes. It sits under the operator
// area, which layout.OperatorPaths keeps to an operator alone (ADR-00018).
const Pattern = layout.OperatorPath + "/settings"

// LegacyPattern is where the page used to be. The router answers a GET there
// with a permanent redirect to Pattern, so old bookmarks still arrive.
const LegacyPattern = "/settings"

// Backup is what the page reads of the backup: its status, which
// backup.Statuses reads from the backup task's runs (ADR-00061). A Backup that
// is also a BackupReader is read with the request's context. The backup is
// run from its task's Run now in the Maintenance section, the same job as the
// schedule.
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
func (h *handler) view(ctx context.Context) (backupView, error) {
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
	return newBackupView(st), nil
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
	bv, err := h.view(r.Context())
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	layout.Render(w, r, http.StatusOK, settingsPage(bv, iv, mv))
}
