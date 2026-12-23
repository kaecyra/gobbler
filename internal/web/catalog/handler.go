// Package catalog is a household's ingredient catalog: the list, with a filter,
// and an edit form (ADR-00008). It has nothing to review: a new ingredient
// completes itself, or waits for the operator (ADR-00064).
// Persistence belongs to internal/catalog, reached through
// internal/api/catalog (ADR-00043); this package is the page over them. A
// household edits its own overlay entries freely and, for a central entry, only
// its own aliases and aisle (ADR-00018). It never creates an ingredient:
// creation stays on the ingest review screen. It is mounted from internal/web
// (ADR-00012).
package catalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/api/caller"
	apicatalog "github.com/kaecyra/gobbler/internal/api/catalog"
	apirecipes "github.com/kaecyra/gobbler/internal/api/recipes"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Pattern is where the router mounts Routes.
const Pattern = "/catalog"

// maxFormBytes bounds a form body; an ingredient is a few short fields.
const maxFormBytes = 64 << 10

// Catalog is what the routes use from the catalog. The router gives it the
// catalog service bound to the request's Caller (apicatalog.Bound), so every
// call is checked for membership there, not here.
type Catalog interface {
	ListIngredients(ctx context.Context) ([]apicatalog.Ingredient, error)
	GetIngredient(ctx context.Context, id int64) (apicatalog.Ingredient, error)
	UpdateIngredient(ctx context.Context, in apicatalog.Ingredient) error
}

// RecipeUses counts, per ingredient, how many of the household's recipes use
// it (*apirecipes.Service satisfies it). It is the list page's "Used in"
// column.
type RecipeUses interface {
	RecipeCountsByIngredient(ctx context.Context, c apirecipes.Caller) (map[int64]int64, error)
}

// Deps is what the routes need.
type Deps struct {
	Catalog Catalog
	Recipes RecipeUses
}

// Routes returns the routes of the page, relative to Pattern.
func Routes(d Deps) chi.Router {
	h := &handler{Deps: d}
	r := chi.NewRouter()
	r.Get("/", h.list)
	r.Get("/{id}", h.editShow)
	r.Post("/{id}", h.editSave)
	return r
}

type handler struct{ Deps }

// idParam parses a positive ingredient id; anything else is a bad request.
func idParam(s string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("ingredient id %q: %w", s, layout.ErrInvalid)
	}
	return id, nil
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	all, err := h.Catalog.ListIngredients(ctx)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("list ingredients: %w", err))
		return
	}
	uses, err := h.Recipes.RecipeCountsByIngredient(ctx, caller.FromContext(ctx))
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("count recipes by ingredient: %w", err))
		return
	}
	layout.Render(w, r, http.StatusOK, listPage(newListView(q, all, uses)))
}

func (h *handler) editShow(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(chi.URLParam(r, "id"))
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	in, err := h.Catalog.GetIngredient(r.Context(), id)
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	h.renderEdit(w, r, http.StatusOK, formFrom(in))
}

func (h *handler) editSave(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(chi.URLParam(r, "id"))
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	if !parseForm(w, r) {
		return
	}
	f := formFromRequest(id, r)
	// A person has now settled it, so completion leaves it alone (ADR-00064).
	f.Reviewed = true
	in, problems := f.ingredient()
	if len(problems) > 0 {
		f.Problems = problems
		h.renderEdit(w, r, http.StatusBadRequest, f)
		return
	}
	if err := h.Catalog.UpdateIngredient(r.Context(), in); err != nil {
		if field, msg, ok := inlineMessage(err); ok {
			f.Problems = map[string]string{field: msg}
			h.renderEdit(w, r, layout.StatusFor(err), f)
			return
		}
		layout.WriteError(w, r, fmt.Errorf("save ingredient %d: %w", id, err))
		return
	}
	http.Redirect(w, r, Pattern, http.StatusSeeOther)
}

func (h *handler) renderEdit(w http.ResponseWriter, r *http.Request, status int, f formView) {
	all, err := h.Catalog.ListIngredients(r.Context())
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("list ingredients: %w", err))
		return
	}
	f.Aisles = aislesOf(all)
	layout.Render(w, r, status, editPage(f))
}

// parseForm bounds and parses the body, answering a malformed one itself.
func parseForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		layout.WriteError(w, r, fmt.Errorf("read form: %w", errors.Join(layout.ErrInvalid, err)))
		return false
	}
	return true
}
