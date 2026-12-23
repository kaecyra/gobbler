package operator

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/api/caller"
	apicatalog "github.com/kaecyra/gobbler/internal/api/catalog"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/store"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Foods of the shipped extract.
const (
	paprikaFood = 171329
	fishSauce   = 174531
	hoisinSauce = 172886
)

type newIngredientsFixture struct {
	t     *testing.T
	d     *sql.DB
	cat   *catalog.Store
	svc   *apicatalog.Service
	alpha context.Context
}

func newNewIngredientsFixture(t *testing.T) *newIngredientsFixture {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	cat, rec, hs := catalog.New(d), store.New(d), household.New(d)
	rec.RegisterMergeHooks(cat)
	// The operator is the dev identity, who is a member of no household here.
	svc, err := apicatalog.New(apicatalog.Deps{Catalog: cat, Members: hs, Uses: rec, Operators: config.Operator{Emails: []string{auth.DevEmail}}})
	if err != nil {
		t.Fatal(err)
	}
	h, err := hs.Create(ctx, "Alpha Secret Household", "alpha@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return &newIngredientsFixture{t: t, d: d, cat: cat, svc: svc, alpha: household.WithContext(ctx, h)}
}

// arrived is an ingredient a recipe brought to alpha, judged as g says.
func (f *newIngredientsFixture) arrived(name string, g catalog.Guess, density *float64) catalog.Ingredient {
	f.t.Helper()
	in, err := f.cat.CreateIngredient(f.alpha, catalog.Ingredient{Name: name, Aisle: catalog.Uncategorised})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.cat.CompleteIngredient(context.Background(), catalog.Queued{ID: in.ID, Name: name}, g, density); err != nil {
		f.t.Fatal(err)
	}
	return in
}

func (f *newIngredientsFixture) central(name string) catalog.Ingredient {
	f.t.Helper()
	in, ok, err := f.cat.MatchIngredient(context.Background(), name)
	if err != nil || !ok {
		f.t.Fatalf("central %q: %v, %v", name, ok, err)
	}
	return in
}

func (f *newIngredientsFixture) do(operator bool, method, target string, form url.Values) *httptest.ResponseRecorder {
	f.t.Helper()
	root := chi.NewRouter()
	root.Mount(NewIngredientsPattern, NewIngredientRoutes(NewIngredientsDeps{Catalog: f.svc.Bind(caller.FromContext)}))
	req := httptest.NewRequest(method, NewIngredientsPattern+target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctx := verified(f.t, req)
	if operator {
		ctx = layout.WithOperator(ctx)
	}
	w := httptest.NewRecorder()
	root.ServeHTTP(w, req.WithContext(ctx))
	return w
}

// verified returns req's context after the auth middleware, in dev-bypass
// mode, has put a verified identity on it.
func verified(t *testing.T, req *http.Request) context.Context {
	t.Helper()
	a, err := auth.New(config.Config{Server: config.Server{ListenAddr: "127.0.0.1:0", DataDir: t.TempDir(), DevAuthBypass: true}})
	if err != nil {
		t.Fatal(err)
	}
	var got context.Context
	a.Middleware(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Context() })).
		ServeHTTP(httptest.NewRecorder(), req)
	if got == nil {
		t.Fatal("auth middleware did not pass the request on")
	}
	return got
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func ptr(v float64) *float64 { return &v }

func TestThePageAsksOneQuestionPerIngredientAndNamesNoHouseholdOrRecipe(t *testing.T) {
	f := newNewIngredientsFixture(t)
	tomato := f.central("tomato")
	f.arrived("roma tomato", catalog.Guess{SameAs: tomato.ID, Aisle: "produce", AisleSure: true}, nil)
	paprika := f.arrived("hot smoked paprika", catalog.Guess{Aisle: "spices & seasonings", AisleSure: true, FoodID: paprikaFood, SameSure: true}, ptr(0.46))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h, _ := household.FromContext(f.alpha)
	if _, err := store.New(f.d).Create(household.WithContext(verified(t, req), h), recipe.Recipe{Name: "Hidden Goulash", Components: []recipe.Component{{
		Lines: []recipe.IngredientLine{{Ingredient: recipe.IngredientID(paprika.ID), Rule: quantity.RuleLinear, Raw: "paprika"}},
		Steps: []recipe.Step{{ID: "s", Text: "Stew."}},
	}}}); err != nil {
		t.Fatal(err)
	}
	// Another household has it too: the operator is told before adding it.
	other, err := household.New(f.d).Create(context.Background(), "Beta Secret Household", "beta@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cat.CreateIngredient(household.WithContext(context.Background(), other), catalog.Ingredient{Name: "hot smoked paprika", Aisle: "x", Reviewed: true}); err != nil {
		t.Fatal(err)
	}

	w := f.do(true, http.MethodGet, "/", nil)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("= %d\n%s", w.Code, body)
	}
	for _, want := range []string{
		`data-testid="waiting-count">2<`, "Is this the same as tomato?", "Same as tomato", "in no recipe", "in 1 recipe", "from 1 other household", "Keep private",
		`<option value="spices &amp; seasonings" selected>Spices &amp; seasonings</option>`,
		`selected>Spices, paprika?</option>`, `109 g</output>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(body, "Secret") || strings.Contains(body, "Goulash") {
		t.Error("the page names a household or a recipe")
	}
}

func TestEachDecisionIsMadeInPlace(t *testing.T) {
	f := newNewIngredientsFixture(t)
	tomato := f.central("tomato")
	doubt := catalog.Guess{SameAs: tomato.ID, Aisle: "produce", AisleSure: true, FoodSure: true, Plain: true, PlainSure: true}
	roma, plum := f.arrived("roma tomato", doubt, nil), f.arrived("plum tomato", doubt, nil)
	sauce := f.arrived("zz golden sauce", catalog.Guess{SameSure: true}, nil)
	ragu := f.arrived("zz tomato thing", catalog.Guess{SameSure: true}, nil)

	for path, form := range map[string]url.Values{
		"/" + itoa(roma.ID) + "/same": {"name": {"tomato"}},
		"/" + itoa(plum.ID) + "/add":  {"aisle": {"produce"}, "food": {"0"}},
		"/" + itoa(sauce.ID) + "/add": {"aisle": {"condiments & sauces"}, "food": {itoa(fishSauce)}},
		"/" + itoa(ragu.ID) + "/same": {"name": {"Tomatoes"}},
	} {
		w := f.do(true, http.MethodPost, path, form)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != NewIngredientsPattern {
			t.Fatalf("%s = %d to %q\n%s", path, w.Code, w.Header().Get("Location"), w.Body)
		}
	}
	for name, want := range map[string]int64{"roma tomato": tomato.ID, "zz tomato thing": tomato.ID, "plum tomato": plum.ID, "zz golden sauce": sauce.ID} {
		in, ok, err := f.cat.MatchIngredient(f.alpha, name)
		if err != nil || !ok || in.ID != want || !in.Central {
			t.Errorf("%q finds %+v, %v, %v, want central %d", name, in, ok, err, want)
		}
	}
	// Kept separate, an ingredient asks for its aisle and food; kept private it
	// is asked about no more.
	rosa := f.arrived("zz rosa's sauce", doubt, nil)
	private := "/" + itoa(rosa.ID) + "/private"
	if body := f.do(true, http.MethodGet, "/", nil).Body.String(); strings.Contains(body, private) {
		t.Error("the same-ingredient question offers Keep private")
	}
	if w := f.do(true, http.MethodPost, "/"+itoa(rosa.ID)+"/separate", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("separate = %d", w.Code)
	}
	if body := f.do(true, http.MethodGet, "/", nil).Body.String(); !strings.Contains(body, private) || !strings.Contains(body, "/"+itoa(rosa.ID)+"/add") {
		t.Error("kept separate, it does not offer the three decisions")
	}
	if w := f.do(true, http.MethodPost, private, url.Values{"aisle": {"baking"}, "food": {itoa(fishSauce)}}); w.Code != http.StatusSeeOther {
		t.Fatalf("private = %d", w.Code)
	}
	if in, ok, err := f.cat.MatchIngredient(f.alpha, "zz rosa's sauce"); err != nil || !ok || in.Central || in.Aisle != "baking" || cupWeight(in.DensityGPerML) != "288 g" {
		t.Errorf("kept private = %+v, %v, %v, want the household's own as the card said", in, ok, err)
	}
	if in := f.central("zz golden sauce"); in.USDAID == nil || *in.USDAID != fishSauce || cupWeight(in.DensityGPerML) != "288 g" {
		t.Errorf("the added sauce = %+v, want the fish sauce's id and density", in)
	}
	if body := f.do(true, http.MethodGet, "/", nil).Body.String(); !strings.Contains(body, `data-testid="none-waiting"`) {
		t.Error("something still waits")
	}
}

// A value the catalog refuses is said on its own card and changes nothing.
func TestARefusedDecisionIsShownOnItsCard(t *testing.T) {
	f := newNewIngredientsFixture(t)
	in := f.arrived("zz sauce", catalog.Guess{SameSure: true}, nil)
	for path, form := range map[string]url.Values{
		"/add":  {"aisle": {""}, "food": {"0"}},
		"/same": {"name": {"zz nothing"}},
	} {
		w := f.do(true, http.MethodPost, "/"+itoa(in.ID)+path, form)
		if w.Code != http.StatusBadRequest || strings.Count(w.Body.String(), `data-testid="problem"`) != 1 {
			t.Errorf("%s = %d, want 400 with one message", path, w.Code)
		}
	}
	if w := f.do(true, http.MethodPost, "/987654/separate", nil); w.Code != http.StatusNotFound {
		t.Errorf("an unknown ingredient = %d, want 404", w.Code)
	}
	if n, err := f.cat.CountWaitingIngredients(context.Background(), false); err != nil || n != 1 {
		t.Errorf("waiting = %d, %v, want it still there", n, err)
	}
}

func TestWhatWasSettledAutomaticallyIsListedAndAMergeUndone(t *testing.T) {
	f := newNewIngredientsFixture(t)
	pepper := f.central("black pepper")
	f.arrived("gochujang", catalog.Guess{Aisle: "condiments & sauces", AisleSure: true, FoodSure: true, SameSure: true, Plain: true, PlainSure: true}, nil)
	f.arrived("cracked pepper", catalog.Guess{SameAs: pepper.ID, SameSure: true}, nil)

	body := f.do(true, http.MethodGet, "/", nil).Body.String()
	for _, want := range []string{"gochujang", "Not in USDA", "Same as black pepper", ">Today<", `href="/operator/ingredients/`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	_, after, _ := strings.Cut(body, NewIngredientsPattern+"/changes/")
	change, _, _ := strings.Cut(after, "/undo")
	if w := f.do(true, http.MethodPost, "/changes/"+change+"/undo", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("undo = %d\n%s", w.Code, w.Body)
	}
	if body := f.do(true, http.MethodGet, "/", nil).Body.String(); !strings.Contains(body, "Is this the same as black pepper?") {
		t.Error("the undone merge does not wait for a decision")
	}
	if w := f.do(true, http.MethodPost, "/changes/"+change+"/undo", nil); w.Code != http.StatusNotFound {
		t.Errorf("undoing it again = %d, want 404", w.Code)
	}
}

// The card shows the food and density a person entered ahead of the guess, and
// submitting it unchanged leaves both as they are.
func TestAnUntouchedCardKeepsWhatAPersonEntered(t *testing.T) {
	const unlisted = 999999999 // no food of the shipped extract
	guess := catalog.Guess{Aisle: "baking", AisleSure: true, FoodID: fishSauce, SameSure: true}
	for name, c := range map[string]struct {
		guess   catalog.Guess
		density *float64
		food    int64
		weight  string
	}{
		"a food and density, and a guess":  {guess, ptr(0.5), hoisinSauce, "118 g"},
		"a food and density, and no guess": {catalog.Guess{SameSure: true}, ptr(0.5), hoisinSauce, "118 g"},
		"a density and no food":            {guess, ptr(0.5), 0, "118 g"},
		"a food outside the extract":       {guess, nil, unlisted, ""},
	} {
		for _, action := range []string{"private", "add"} {
			t.Run(name+", "+action, func(t *testing.T) {
				f := newNewIngredientsFixture(t)
				// The name shares a word with the guess, so its food is offered.
				in := f.arrived("zz fish sauce", c.guess, ptr(1.2173))
				edited, err := f.cat.GetIngredient(f.alpha, in.ID)
				if err != nil {
					t.Fatal(err)
				}
				edited.Aisle, edited.DensityGPerML, edited.Reviewed = "baking", c.density, true
				if c.food != 0 {
					edited.USDAID = &c.food
				}
				if err := f.cat.UpdateIngredient(f.alpha, edited); err != nil {
					t.Fatal(err)
				}

				body := f.do(true, http.MethodGet, "/", nil).Body.String()
				if !strings.Contains(body, c.weight+"</output>") {
					t.Errorf("the card does not show %q for a cup", c.weight)
				}
				w := f.do(true, http.MethodPost, "/"+itoa(in.ID)+"/"+action, url.Values{"aisle": {"baking"}, "food": {selectedFood(t, body)}})
				if w.Code != http.StatusSeeOther {
					t.Fatalf("%s = %d\n%s", action, w.Code, w.Body)
				}
				got, err := f.cat.GetIngredient(f.alpha, in.ID)
				if err != nil {
					t.Fatal(err)
				}
				if cupWeight(got.DensityGPerML) != c.weight || (got.USDAID == nil) != (c.food == 0) || (got.USDAID != nil && *got.USDAID != c.food) {
					t.Errorf("= %+v, want the person's food %d and density", got, c.food)
				}
			})
		}
	}
}

// selectedFood is what the page's only card submits as its food: the selected
// option, or the first when none is.
func selectedFood(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, `name="food"`)
	if !ok {
		t.Fatal("the page has no food select")
	}
	list, _, _ := strings.Cut(rest, "</select>")
	for _, o := range strings.Split(list, "<option ")[1:] {
		tag, _, _ := strings.Cut(o, ">")
		if strings.HasSuffix(tag, " selected") {
			_, v, _ := strings.Cut(tag, `value="`)
			id, _, _ := strings.Cut(v, `"`)
			return id
		}
	}
	return "0"
}

// A change's id is not an ingredient's: a refused undo is said at the top, not
// on the waiting ingredient that happens to have the same number.
func TestARefusedUndoIsSaidAtTheTop(t *testing.T) {
	f := newNewIngredientsFixture(t)
	bg := context.Background()
	f.arrived("cracked pepper", catalog.Guess{SameAs: f.central("black pepper").ID, SameSure: true}, nil)
	bystander := f.arrived("zz bystander", catalog.Guess{SameSure: true}, nil)
	changes, err := f.cat.IngredientChanges(bg, 1)
	if err != nil || len(changes) != 1 {
		t.Fatalf("changes = %+v, %v", changes, err)
	}
	if _, err := f.d.Exec(`PRAGMA foreign_keys = OFF; UPDATE ingredient_changes SET id = ?; PRAGMA foreign_keys = ON`, bystander.ID); err != nil {
		t.Fatal(err)
	}
	// Its name became central since the merge.
	if _, err := f.cat.CreateIngredient(bg, catalog.Ingredient{Name: "cracked pepper", Aisle: "x", Reviewed: true}); err != nil {
		t.Fatal(err)
	}
	w := f.do(true, http.MethodPost, "/changes/"+itoa(bystander.ID)+"/undo", nil)
	top, cards, _ := strings.Cut(w.Body.String(), `data-testid="waiting"`)
	if w.Code != http.StatusConflict || !strings.Contains(top, "This merge cannot be undone") || strings.Contains(cards, `data-testid="problem"`) {
		t.Errorf("= %d, want 409 with the message above the cards\n%s", w.Code, w.Body)
	}
}

func TestNobodyButTheOperatorReachesThePage(t *testing.T) {
	f := newNewIngredientsFixture(t)
	in := f.arrived("zz sauce", catalog.Guess{SameSure: true}, nil)
	for method, path := range map[string]string{http.MethodGet: "/", http.MethodPost: "/" + itoa(in.ID) + "/separate"} {
		if w := f.do(false, method, path, nil); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "zz sauce") {
			t.Errorf("%s %s = %d, want 403", method, path, w.Code)
		}
	}
}
