package operator

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	apicatalog "github.com/kaecyra/gobbler/internal/api/catalog"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// NewIngredientsPattern is where the router mounts NewIngredientRoutes. It sits
// under Pattern, which layout.OperatorPaths lists, so only an operator reaches
// it.
const NewIngredientsPattern = Pattern + "/new-ingredients"

const newIngredientsScript = "/static/new-ingredients.js"

// NewIngredients is what the page uses from the catalog: the operator
// operations of the catalog service, bound to the request's Caller
// (apicatalog.Bound). The service checks the person is an operator (ADR-00043).
type NewIngredients interface {
	OperatorNewIngredients(ctx context.Context) (apicatalog.NewIngredients, error)
	OperatorAddIngredient(ctx context.Context, id int64, aisle string, food int64) error
	OperatorMergeIngredient(ctx context.Context, id int64, name string) error
	OperatorKeepSeparate(ctx context.Context, id int64) error
	OperatorKeepPrivate(ctx context.Context, id int64, aisle string, food int64) error
	OperatorUndoMerge(ctx context.Context, changeID int64) error
}

// NewIngredientsDeps is what the routes need.
type NewIngredientsDeps struct {
	Catalog NewIngredients
}

type newIngredientsHandler struct{ NewIngredientsDeps }

// NewIngredientRoutes returns the operator's page of new ingredients
// (ADR-00064), relative to NewIngredientsPattern: the ones that need a
// decision, each decided in place, and the ones settled automatically. It never
// shows which household an ingredient came from.
func NewIngredientRoutes(d NewIngredientsDeps) chi.Router {
	h := &newIngredientsHandler{d}
	r := chi.NewRouter()
	r.Get("/", h.show)
	r.Post("/{id}/add", h.decide(withFacts(h.Catalog.OperatorAddIngredient)))
	r.Post("/{id}/same", h.decide(func(r *http.Request, id int64) error {
		return h.Catalog.OperatorMergeIngredient(r.Context(), id, r.PostFormValue("name"))
	}))
	r.Post("/{id}/separate", h.decide(func(r *http.Request, id int64) error {
		return h.Catalog.OperatorKeepSeparate(r.Context(), id)
	}))
	r.Post("/{id}/private", h.decide(withFacts(h.Catalog.OperatorKeepPrivate)))
	r.Post("/changes/{id}/undo", h.undo)
	return r
}

// withFacts is a decision that takes the aisle and food on the card.
func withFacts(do func(ctx context.Context, id int64, aisle string, food int64) error) func(r *http.Request, id int64) error {
	return func(r *http.Request, id int64) error {
		food, err := strconv.ParseInt(r.PostFormValue("food"), 10, 64)
		if err != nil || food < 0 {
			return fmt.Errorf("USDA food %q: %w", r.PostFormValue("food"), layout.ErrInvalid)
		}
		return do(r.Context(), id, r.PostFormValue("aisle"), food)
	}
}

func (h *newIngredientsHandler) show(w http.ResponseWriter, r *http.Request) {
	if _, ok := operatorEmail(w, r); !ok {
		return
	}
	h.render(w, r, http.StatusOK, 0, "")
}

// render shows the page. problem, when there is one, goes on ingredient id's
// card, or at the top for id 0 or when no card has that id.
func (h *newIngredientsHandler) render(w http.ResponseWriter, r *http.Request, status int, id int64, problem string) {
	in, err := h.Catalog.OperatorNewIngredients(r.Context())
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	layout.Render(w, r, status, newIngredientsPage(newIngredientsViewOf(in, id, problem, time.Now())))
}

// decide runs one decision and returns to the page. A value the catalog refuses
// is said on the card it was entered on.
func (h *newIngredientsHandler) decide(do func(r *http.Request, id int64) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := operatorAndID(w, r)
		if !ok {
			return
		}
		err := do(r, id)
		if problem := problemOf(err); problem != "" {
			h.render(w, r, layout.StatusFor(err), id, problem)
			return
		}
		if err != nil {
			layout.Fail(w, r, err)
			return
		}
		http.Redirect(w, r, NewIngredientsPattern, http.StatusSeeOther)
	}
}

// undo reverses an automatic merge. Its id is a change's, not an ingredient's,
// so a refusal is said at the top of the page and not on a card.
func (h *newIngredientsHandler) undo(w http.ResponseWriter, r *http.Request) {
	id, ok := operatorAndID(w, r)
	if !ok {
		return
	}
	err := h.Catalog.OperatorUndoMerge(r.Context(), id)
	if errors.Is(err, apicatalog.ErrConflict) {
		h.render(w, r, layout.StatusFor(err), 0, "This merge cannot be undone: the name now belongs to another ingredient.")
		return
	}
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	http.Redirect(w, r, NewIngredientsPattern, http.StatusSeeOther)
}

// operatorAndID admits only an operator and reads the id in the path. It has
// answered the request when it reports false.
func operatorAndID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if _, ok := operatorEmail(w, r); !ok {
		return 0, false
	}
	raw := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		layout.Fail(w, r, fmt.Errorf("id %q: %w", raw, layout.ErrInvalid))
		return 0, false
	}
	return id, true
}

// problemOf is what to tell the operator about a decision the catalog refused,
// empty for no error and for one that is not about the decision.
func problemOf(err error) string {
	switch {
	case errors.Is(err, apicatalog.ErrConflict):
		return "The catalog already has an ingredient with this name or alias. Choose \"Same as another ingredient\"."
	case errors.Is(err, apicatalog.ErrInvalid):
		return "Choose an aisle, a food and an ingredient from the lists."
	}
	return ""
}

// cupMillilitres is the US cup the USDA portions are in.
const cupMillilitres = 236.5882365

// cupWeight is what a cup weighs, empty without a density.
func cupWeight(density *float64) string {
	if density == nil {
		return ""
	}
	return strconv.FormatFloat(math.Round(*density*cupMillilitres), 'f', 0, 64) + " g"
}

type newIngredientsView struct {
	Problem   string
	Waiting   []waitingView
	Automatic []changeView
	Aisles    []string
	Existing  []string
}

// waitingView is one card. SameAs asks whether it is that ingredient; without
// one the card asks for the facts.
type waitingView struct {
	ID      int64
	Name    string
	Recipes string
	Problem string
	SameAs  string
	// Merges says how many duplicates adding it merges, empty for none.
	Merges    string
	Aisle     string
	AisleSure bool
	Foods     []foodView
	FoodSure  bool
	// Weight is what a cup of the selected food weighs, NoFoodWeight what one
	// weighs with none: the density a person entered, which then stands.
	Weight       string
	NoFoodWeight string
}

type foodView struct {
	ID       string
	Label    string
	Weight   string
	Selected bool
}

// changeView is one row of what was settled automatically. SameAs is set for a
// merge, which can be undone.
type changeView struct {
	ID     int64
	Name   string
	SameAs string
	Aisle  string
	Weight string
	When   string
	Edit   string
}

func newIngredientsViewOf(in apicatalog.NewIngredients, id int64, problem string, now time.Time) newIngredientsView {
	v := newIngredientsView{Problem: problem, Aisles: in.Aisles, Existing: in.Existing}
	for _, w := range in.Waiting {
		card := waitingViewOf(w)
		if card.ID == id {
			card.Problem, v.Problem = problem, ""
		}
		v.Waiting = append(v.Waiting, card)
	}
	for _, c := range in.Automatic {
		row := changeView{ID: c.ID, Name: c.Ingredient.Name, Aisle: layout.Capitalize(c.Ingredient.Aisle), Weight: cupWeight(c.Ingredient.DensityGPerML),
			When: layout.Capitalize(layout.Ago(c.At.In(now.Location()), now)), Edit: fmt.Sprintf("%s/ingredients/%d", Pattern, c.Ingredient.ID)}
		if c.Merged != "" {
			row.Name, row.SameAs = c.Merged, c.Ingredient.Name
		}
		v.Automatic = append(v.Automatic, row)
	}
	return v
}

// waitingViewOf fills the card in with the food and density a person gave the
// ingredient, ahead of the guess, so an untouched card changes neither.
func waitingViewOf(w apicatalog.WaitingIngredient) waitingView {
	in := w.Ingredient
	card := waitingView{
		ID: in.ID, Name: in.Name, Recipes: recipesText(w.Recipes), SameAs: w.SameAs, Merges: mergesText(w.Duplicates),
		Aisle: in.Aisle, AisleSure: w.Guess.AisleSure, FoodSure: w.Guess.FoodSure,
	}
	if in.Reviewed {
		card.NoFoodWeight = cupWeight(in.DensityGPerML)
	}
	selected := w.Guess.FoodID
	switch {
	case in.USDAID != nil:
		selected, card.FoodSure = *in.USDAID, true
	case card.NoFoodWeight != "":
		selected, card.FoodSure = 0, true
	}
	if selected == 0 {
		card.Weight = card.NoFoodWeight
	}
	for _, f := range w.Foods {
		density := &f.DensityGPerML
		if in.USDAID != nil && f.ID == *in.USDAID && (in.DensityGPerML != nil || f.DensityGPerML == 0) {
			density = in.DensityGPerML
		}
		food := foodView{ID: strconv.FormatInt(f.ID, 10), Label: f.Description, Weight: cupWeight(density), Selected: f.ID == selected}
		if food.Selected {
			card.Weight = food.Weight
			if !card.FoodSure {
				food.Label += "?"
			}
		}
		card.Foods = append(card.Foods, food)
	}
	return card
}

func recipesText(n int64) string {
	switch n {
	case 0:
		return "in no recipe"
	case 1:
		return "in 1 recipe"
	}
	return "in " + strconv.FormatInt(n, 10) + " recipes"
}

func mergesText(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "Adding it also merges the same ingredient from 1 other household."
	}
	return "Adding it also merges the same ingredient from " + strconv.Itoa(n) + " other households."
}

func (w waitingView) path(action string) string {
	return NewIngredientsPattern + "/" + strconv.FormatInt(w.ID, 10) + "/" + action
}

// field names one of the card's inputs, unique on the page.
func (w waitingView) field(name string) string {
	return strings.Join([]string{name, strconv.FormatInt(w.ID, 10)}, "-")
}

func hasAisle(aisles []string, aisle string) bool { return slices.Contains(aisles, aisle) }
