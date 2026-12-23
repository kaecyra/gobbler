package complete_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/catalog/seed"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/recipe/display"
	"github.com/kaecyra/gobbler/internal/shopping"
	"github.com/kaecyra/gobbler/internal/store"
)

// ADR-00064 obligation 6: on its name alone, the shortlist holds the curated
// food of at least 83 of the seed's 85 linked ingredients.
func TestShortlistHoldsTheCuratedFoods(t *testing.T) {
	foods := shippedFoods(t)
	entries, err := seed.Ingredients()
	if err != nil {
		t.Fatal(err)
	}
	linked, held := 0, 0
	for _, in := range entries {
		if in.USDAFDCID == nil {
			continue
		}
		linked++
		for _, f := range complete.Shortlist(in.Name, foods, complete.ShortlistSize) {
			if f.ID == *in.USDAFDCID {
				held++
			}
		}
	}
	if linked < 85 || held < linked-2 {
		t.Errorf("the shortlists hold %d of %d curated foods, want all but 2 of at least 85", held, linked)
	}
}

func TestShortlistIsBoundedAndRepeatable(t *testing.T) {
	foods := shippedFoods(t)
	a, b := complete.Shortlist("red wine vinegar", foods, 5), complete.Shortlist("red wine vinegar", foods, 5)
	if len(a) != 5 || a[0].Description != "Vinegar, red wine" {
		t.Errorf("= %+v, want 5 foods led by the exact one", a)
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("the same name gave two lists")
		}
	}
	if got := complete.Shortlist("quux", foods, 5); len(got) != 0 {
		t.Errorf("a name sharing no word = %+v, want none", got)
	}
}

func shippedFoods(t *testing.T) []usda.Food {
	t.Helper()
	foods, err := usda.ShippedFoods()
	if err != nil {
		t.Fatal(err)
	}
	return foods
}

// fakeLLM answers with what judge says of each item.
type fakeLLM struct {
	judge      func(it complete.Item) complete.Judgement
	err        error
	households []int64
	// before runs first, inside the call.
	before func()
}

func (f *fakeLLM) ClassifyIngredients(ctx context.Context, req complete.Request) (complete.Answer, error) {
	h, _ := household.FromContext(ctx)
	f.households = append(f.households, h.ID)
	if f.before != nil {
		f.before()
	}
	if f.err != nil {
		return complete.Answer{}, f.err
	}
	a := complete.Answer{}
	for _, it := range req.Items {
		j := f.judge(it)
		j.Name = it.Name
		a.Ingredients = append(a.Ingredients, j)
	}
	return a, nil
}

// sure is the judgement of a new grocery item nothing is in doubt about.
func sure(aisle, food string) complete.Judgement {
	return complete.Judgement{Aisle: aisle, AisleSure: true, Food: food, FoodSure: true, SameAs: complete.None, SameAsSure: true, PlainGrocery: true, PlainGrocerySure: true}
}

type world struct {
	d    *sql.DB
	cat  *catalog.Store
	rec  *store.Store
	shop *shopping.Store
	hs   *household.Store
	llm  *fakeLLM
	c    *complete.Completer
	on   bool
	home household.Household
	ctx  context.Context // home's scope
}

func newWorld(t *testing.T) *world {
	t.Helper()
	bg := context.Background()
	d, err := db.Open(bg, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(bg, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	w := &world{d: d, cat: catalog.New(d), rec: store.New(d), hs: household.New(d), llm: &fakeLLM{}, on: true}
	w.rec.RegisterMergeHooks(w.cat)
	w.shop = shopping.New(d, w.rec, w.cat)
	w.shop.RegisterMergeHooks(w.cat)
	w.c = &complete.Completer{
		Catalog: w.cat, Classifier: w.llm, Suspensions: w.hs, Foods: shippedFoods(t), Log: slog.New(slog.DiscardHandler),
		Available: func(context.Context) bool { return w.on },
	}
	w.home, w.ctx = w.household(t, "home")
	// Saving a recipe needs a verified person.
	w.ctx = household.WithContext(verified(t), w.home)
	return w
}

// verified is the context of a request the auth middleware let through.
func verified(t *testing.T) context.Context {
	t.Helper()
	a, err := auth.New(config.Config{Server: config.Server{ListenAddr: "127.0.0.1:0", DataDir: t.TempDir(), DevAuthBypass: true}})
	if err != nil {
		t.Fatal(err)
	}
	var got context.Context
	a.Middleware(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = context.WithoutCancel(r.Context()) })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if got == nil {
		t.Fatal("the auth middleware did not pass the request on")
	}
	return got
}

func (w *world) household(t *testing.T, name string) (household.Household, context.Context) {
	t.Helper()
	h, err := w.hs.Create(context.Background(), name, name+"@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return h, household.WithContext(context.Background(), h)
}

func (w *world) arrive(ctx context.Context, t *testing.T, name string) int64 {
	t.Helper()
	in, err := w.cat.CreateIngredient(ctx, catalog.Ingredient{Name: name, Aisle: catalog.Uncategorised})
	if err != nil {
		t.Fatal(err)
	}
	return in.ID
}

func (w *world) run(t *testing.T) complete.Report {
	t.Helper()
	rep, err := w.c.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestADensityIsTheExtractsOwn(t *testing.T) {
	w := newWorld(t)
	id := w.arrive(w.ctx, t, "zz red wine vinegar")
	vinegar := complete.Shortlist("zz red wine vinegar", w.c.Foods, 1)[0]
	w.llm.judge = func(complete.Item) complete.Judgement {
		return sure("oils & vinegars", strconv.FormatInt(vinegar.ID, 10))
	}
	if rep := w.run(t); rep.Added != 1 {
		t.Fatalf("report = %+v", rep)
	}
	in, err := w.cat.GetIngredient(context.Background(), id)
	if err != nil || in.DensityGPerML == nil || *in.DensityGPerML != vinegar.DensityGPerML {
		t.Errorf("= %+v, %v, want density %v", in, err, vinegar.DensityGPerML)
	}
	if len(w.llm.households) != 1 || w.llm.households[0] != w.home.ID {
		t.Errorf("the call ran for households %v, want %d", w.llm.households, w.home.ID)
	}
}

// Obligation 4: while it waits, an ingredient has its guessed aisle and no food,
// so Weight leaves a cup of it a volume; added, a cup is grams.
func TestWeightDoesNotConvertAWaitingIngredient(t *testing.T) {
	w := newWorld(t)
	bg := context.Background()
	id := w.arrive(w.ctx, t, "zz red wine vinegar")
	vinegar := complete.Shortlist("zz red wine vinegar", w.c.Foods, 1)[0]
	w.llm.judge = func(complete.Item) complete.Judgement {
		j := sure("oils & vinegars", strconv.FormatInt(vinegar.ID, 10))
		j.FoodSure = false
		return j
	}
	if rep := w.run(t); rep.Waiting != 1 {
		t.Fatalf("report = %+v", rep)
	}
	opts, err := display.ParseOptions("", "", display.UnitsWeight, recipe.Recipe{})
	if err != nil {
		t.Fatal(err)
	}
	cup := func() string {
		t.Helper()
		l, err := display.NewLineBuilder(w.cat, opts).Build(w.ctx, recipe.IngredientLine{
			Amount:     quantity.Amount{Qty: quantity.Exact(quantity.Int(1)), Unit: quantity.MustUnit("cup")},
			Ingredient: recipe.IngredientID(id), Rule: quantity.RuleLinear,
		})
		if err != nil {
			t.Fatal(err)
		}
		return l.Head
	}
	in, err := w.cat.GetIngredient(w.ctx, id)
	if err != nil || in.Aisle != "oils & vinegars" || in.DensityGPerML != nil || in.USDAID != nil {
		t.Errorf("waiting = %+v, %v, want the guessed aisle, no food and no density", in, err)
	}
	if got := cup(); !strings.Contains(got, "ml") {
		t.Errorf("a cup of it in Weight = %q, want a volume", got)
	}
	if err := w.cat.AddWaitingIngredient(bg, id, in.Aisle, vinegar.ID, &vinegar.DensityGPerML); err != nil {
		t.Fatal(err)
	}
	if got := cup(); !strings.Contains(got, " g") {
		t.Errorf("a cup of it once added = %q, want grams", got)
	}
}

// Obligation 3: an answer naming anything off its lists changes nothing, and
// neither does one that does not judge the ingredient.
func TestAnAnswerOffTheListsChangesNothing(t *testing.T) {
	for name, j := range map[string]complete.Judgement{
		"aisle":      sure("zz aisle", complete.None),
		"food":       sure("produce", "1"),
		"no food id": sure("produce", ""),
		"ingredient": {Aisle: "produce", Food: complete.None, SameAs: "zz nothing", SameAsSure: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			id := w.arrive(w.ctx, t, "zz thing")
			w.llm.judge = func(complete.Item) complete.Judgement { return j }
			if rep := w.run(t); rep.Failed != 1 || rep.Added+rep.Merged+rep.Waiting != 0 {
				t.Errorf("report = %+v, want one failure", rep)
			}
			in, err := w.cat.GetIngredient(w.ctx, id)
			if err != nil || in.Central || in.Aisle != catalog.Uncategorised || in.DensityGPerML != nil {
				t.Errorf("= %+v, %v, want it untouched", in, err)
			}
			if q, _ := w.cat.QueuedIngredients(w.ctx); len(q) != 1 || q[0].Attempts != 1 {
				t.Errorf("queued = %+v, want one attempt counted", q)
			}
		})
	}
}

func TestAFailedCallIsRetriedThenHandedOver(t *testing.T) {
	w := newWorld(t)
	w.arrive(w.ctx, t, "zz thing")
	w.llm.err = errors.New("overloaded")
	for i := range 3 {
		due, err := w.c.Due(context.Background())
		if err != nil || due != (i == 0) {
			t.Errorf("before run %d: due = %v, %v; only an untried ingredient starts a run", i+1, due, err)
		}
		if _, err := w.c.Run(context.Background()); err == nil {
			t.Fatal("a run whose call failed reported success")
		}
	}
	if n, _ := w.cat.CountWaitingIngredients(w.ctx, false); n != 1 {
		t.Errorf("waiting = %d, want 1 after three failures", n)
	}
}

func TestNothingIsJudgedWithoutAProvider(t *testing.T) {
	w := newWorld(t)
	w.arrive(w.ctx, t, "zz thing")
	w.on = false
	if rep := w.run(t); !rep.Off {
		t.Errorf("report = %+v, want Off", rep)
	}
	if due, err := w.c.Due(context.Background()); due || err != nil {
		t.Errorf("due = %v, %v, want no run", due, err)
	}
	if q, _ := w.cat.QueuedIngredients(w.ctx); len(q) != 1 || q[0].Attempts != 0 {
		t.Errorf("queued = %+v, want it untried", q)
	}
}

func TestASuspendedHouseholdsIngredientsStayQueued(t *testing.T) {
	w := newWorld(t)
	other, otherCtx := w.household(t, "other")
	w.arrive(w.ctx, t, "zz mine")
	w.arrive(otherCtx, t, "zz theirs")
	if err := w.hs.Suspend(context.Background(), w.home.ID); err != nil {
		t.Fatal(err)
	}
	w.llm.judge = func(complete.Item) complete.Judgement { return sure("produce", complete.None) }
	if rep := w.run(t); rep.Added != 1 {
		t.Errorf("report = %+v, want the other household's one", rep)
	}
	if len(w.llm.households) != 1 || w.llm.households[0] != other.ID {
		t.Errorf("calls ran for %v, want only %d", w.llm.households, other.ID)
	}
	if q, _ := w.cat.QueuedIngredients(w.ctx); len(q) != 1 || q[0].Name != "zz mine" || q[0].Attempts != 0 {
		t.Errorf("queued = %+v, want the suspended household's, untried", q)
	}
	// Nothing judging ingredients does not bring it to the operator either.
	if n, err := w.cat.CountWaitingIngredients(context.Background(), true); err != nil || n != 0 {
		t.Errorf("the operator is asked about %d of them, %v, want none", n, err)
	}
	if err := w.hs.Unsuspend(context.Background(), w.home.ID); err != nil {
		t.Fatal(err)
	}
	if rep := w.run(t); rep.Added != 1 {
		t.Errorf("after unsuspending, report = %+v, want it added", rep)
	}
}

// A household suspended while its call is made has the call refused: that is no
// failure, for the run or for the ingredients.
func TestARefusalForSuspensionCountsNoFailure(t *testing.T) {
	w := newWorld(t)
	w.arrive(w.ctx, t, "zz mine")
	w.llm.err = errors.New("this household is suspended")
	w.llm.before = func() {
		if err := w.hs.Suspend(context.Background(), w.home.ID); err != nil {
			t.Fatal(err)
		}
	}
	if rep := w.run(t); rep.Failed != 0 {
		t.Errorf("report = %+v, want no failure", rep)
	}
	if q, _ := w.cat.QueuedIngredients(w.ctx); len(q) != 1 || q[0].Attempts != 0 {
		t.Errorf("queued = %+v, want it untried", q)
	}
}

// Obligation 5: a merge moves the recipe lines, and undoing it moves back those
// still there. A recipe saved since keeps the surviving ingredient.
func TestUndoMovesBackTheLinesNobodyEdited(t *testing.T) {
	w := newWorld(t)
	id := w.arrive(w.ctx, t, "zz cracked pepper")
	r := func(name string) recipe.Recipe {
		return recipe.Recipe{Name: name, Components: []recipe.Component{{
			Lines: []recipe.IngredientLine{{Ingredient: recipe.IngredientID(id), Rule: quantity.RuleLinear, Raw: "some cracked pepper"}},
			Steps: []recipe.Step{{ID: "s", Text: "Season."}},
		}}}
	}
	untouched, err := w.rec.Create(w.ctx, r("Untouched"))
	if err != nil {
		t.Fatal(err)
	}
	edited, err := w.rec.Create(w.ctx, r("Edited"))
	if err != nil {
		t.Fatal(err)
	}
	// Everything else that can point at it: the pantry, a list's item and its
	// check, and a proposed edit waiting for review.
	list, err := w.shop.CreateList(w.ctx, "Week")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.shop.AddToPantry(w.ctx, recipe.IngredientID(id)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.shop.AddManualItem(w.ctx, list.ID, shopping.ManualItem{Ingredient: recipe.IngredientID(id)}); err != nil {
		t.Fatal(err)
	}
	if err := w.shop.SetChecked(w.ctx, list.ID, shopping.ItemKey("i:"+strconv.FormatInt(id, 10)), true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.rec.ProposeEdit(w.ctx, untouched, 1, r("Proposed"), store.Provenance{Person: auth.DevEmail}); err != nil {
		t.Fatal(err)
	}
	others := func(ing int64) (n int) {
		t.Helper()
		err := w.d.QueryRow(`SELECT (SELECT count(*) FROM shopping_pantry WHERE ingredient_id = ?1)
			+ (SELECT count(*) FROM shopping_manual_items WHERE ingredient_id = ?1)
			+ (SELECT count(*) FROM shopping_checks WHERE item_key = 'i:' || ?1)
			+ (SELECT count(*) FROM proposal_ingredients WHERE ingredient_id = ?1)`, ing).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := others(id); n != 4 {
		t.Fatalf("%d other rows point at it before the merge, want 4", n)
	}
	w.llm.judge = func(complete.Item) complete.Judgement {
		return complete.Judgement{Aisle: complete.None, Food: complete.None, SameAs: "black pepper", SameAsSure: true}
	}
	if rep := w.run(t); rep.Merged != 1 {
		t.Fatalf("report = %+v", rep)
	}
	line := func(recipeID int64) recipe.IngredientLine {
		t.Helper()
		got, err := w.rec.Get(w.ctx, recipeID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Components[0].Lines[0]
	}
	pepper := line(untouched).Ingredient
	if pepper == recipe.IngredientID(id) || line(untouched).Raw != "some cracked pepper" {
		t.Fatalf("line = %+v, want it moved with its wording kept", line(untouched))
	}
	again, err := w.rec.Get(w.ctx, edited)
	if err != nil {
		t.Fatal(err)
	}
	again.Description = "Saved since."
	if err := w.rec.Update(w.ctx, edited, again); err != nil {
		t.Fatal(err)
	}

	changes, err := w.cat.IngredientChanges(w.ctx, 1)
	if err != nil || len(changes) != 1 {
		t.Fatal(changes, err)
	}
	if err := w.cat.UndoMerge(context.Background(), changes[0].ID); err != nil {
		t.Fatal(err)
	}
	back, _, err := w.cat.MatchIngredient(w.ctx, "zz cracked pepper")
	if err != nil {
		t.Fatal(err)
	}
	if got := line(untouched); int64(got.Ingredient) != back.ID || got.Raw != "some cracked pepper" {
		t.Errorf("the untouched line = %+v, want ingredient %d", got, back.ID)
	}
	if onPepper, onBack := others(int64(pepper)), others(back.ID); onPepper != 4 || onBack != 0 {
		t.Errorf("other rows: %d on black pepper and %d on the restored one, want all 4 left where the merge put them", onPepper, onBack)
	}
	if got := line(edited); got.Ingredient != pepper {
		t.Errorf("the edited recipe's line = %+v, want it left on black pepper", got)
	}
	calls := len(w.llm.households)
	if rep := w.run(t); rep.Merged != 0 || len(w.llm.households) != calls {
		t.Errorf("it was judged again: %+v", rep)
	}
}

func TestDecodeAnswerIsStrict(t *testing.T) {
	for _, raw := range []string{"", "[]", `{}`, `{"ingredients":[{"name":"a","density":1}]}`, `{"ingredients":[]} and more`} {
		if _, err := complete.DecodeAnswer([]byte(raw)); !errors.Is(err, complete.ErrInvalidAnswer) {
			t.Errorf("DecodeAnswer(%q) = %v, want ErrInvalidAnswer", raw, err)
		}
	}
}

func TestDescribeListsWhatAnAnswerMayName(t *testing.T) {
	req := complete.Request{Aisles: []string{"produce"}, Existing: []string{"onion"}, Items: []complete.Item{
		{Name: "red onion", Foods: []usda.Food{{ID: 7, Description: "Onions, raw", DensityGPerML: 0.5}}}, {Name: "quux"},
	}}
	got := req.Describe()
	for _, want := range []string{"- produce", "- onion", `"red onion"`, "7 Onions, raw", `"quux"`, "no USDA food listed"} {
		if !strings.Contains(got, want) {
			t.Errorf("the question lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "0.5") {
		t.Error("the question carries a density")
	}
}
