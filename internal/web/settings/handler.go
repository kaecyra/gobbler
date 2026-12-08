package settings

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Pattern is where the router mounts Routes. It sits under the operator
// area, which layout.OperatorPaths keeps to an operator alone (ADR-00018).
const Pattern = layout.OperatorPath + "/settings"

// LegacyPattern is where the page used to be. The router answers a GET there
// with a permanent redirect to Pattern, so old bookmarks still arrive.
const LegacyPattern = "/settings"

// Deps is what the routes need.
type Deps struct {
	// Backup reads the backup's status, which backup.Statuses reads from the
	// backup task's runs (ADR-00061). The backup is run from its task's Run
	// now in the Maintenance section, the same job as the schedule.
	Backup BackupReader
	// Secrets are the configured credential values (S3 access key id and
	// secret access key). Each occurrence in the backup's last error and in a
	// maintenance run's error is replaced before the page shows it, so the
	// page does not depend on the job's error text being clean.
	Secrets []string
	// Integrations are the integration secrets the page lists (ADR-00057).
	// The zero value shows none.
	Integrations Integrations
	// Logger receives a feature state that could not be read; nil means
	// slog.Default().
	Logger *slog.Logger
}

// Routes returns the routes of the settings page, relative to Pattern.
func Routes(d Deps) chi.Router {
	h := &handler{Deps: d}
	r := chi.NewRouter()
	r.Get("/", h.show)
	r.Post("/secrets/{integration}/{field}/clear", h.clearSecret)
	r.Post("/values/{integration}", h.saveValues)
	r.Post("/maintenance/{task}/run", h.runTask)
	r.Post("/features/signup", h.toggleSignup)
	return r
}

const redactedText = "[redacted]"

// backupView is where snapshots go and the backup's last error, with the
// secrets removed from it, for the backup task's tab.
func (h *handler) backupView(ctx context.Context) (backupView, error) {
	st, err := h.Backup.Read(ctx)
	if err != nil {
		return backupView{}, err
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

func (h *handler) logger() *slog.Logger {
	if h.Logger == nil {
		return slog.Default()
	}
	return h.Logger
}

// pageView is everything the page shows.
type pageView struct {
	Features     featuresView
	Integrations integrationsView
	Maintenance  maintenanceView
}

// pageInput is what a post leaves for the page drawn in answer: a refusal to
// show in its panel, the integration posted (whose tab opens) with the values
// typed into its form when it was refused, and the task whose tab opens.
type pageInput struct {
	featuresProblem, integrationsProblem, maintenanceProblem string
	entered                                                  entered
	task                                                     string
}

// pageView reads the whole page. The Features rows are read first: the
// integration tabs' dots are their states.
func (h *handler) pageView(ctx context.Context, in pageInput) (pageView, error) {
	fv := h.featuresView(ctx, in.featuresProblem)
	iv, err := h.integrationsView(ctx, in.integrationsProblem, in.entered, fv)
	if err != nil {
		return pageView{}, err
	}
	mv, err := h.maintenanceView(ctx, in.maintenanceProblem, in.task)
	if err != nil {
		return pageView{}, err
	}
	return pageView{Features: fv, Integrations: iv, Maintenance: mv}, nil
}

func (h *handler) show(w http.ResponseWriter, r *http.Request) {
	p, err := h.pageView(r.Context(), pageInput{})
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	layout.Render(w, r, http.StatusOK, settingsPage(p))
}
