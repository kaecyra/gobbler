package main

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/recipe/display"
)

// taskContext bounds a test that runs the densities task. One pass reads the
// whole extract and matches each food: a second or two alone, but several
// times that while the rest of the suite runs in parallel, so testContext's
// ten seconds are too tight.
func taskContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func migratedTestDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := testContext(t)
	d, err := db.Open(ctx, serveConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	return d
}

// ingredientRows is every ingredient as one line, keyed by name, so two runs
// can be compared field by field.
func ingredientRows(ctx context.Context, t *testing.T, cat *catalog.Store) map[string]string {
	t.Helper()
	all, err := cat.ListIngredients(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, in := range all {
		var density, fdc any
		if in.DensityGPerML != nil {
			density = *in.DensityGPerML
		}
		if in.USDAID != nil {
			fdc = *in.USDAID
		}
		out[in.Name] = fmt.Sprintf("%s|%q|%v|%v|%v", in.Aisle, in.Aliases, density, fdc, in.Reviewed)
	}
	return out
}

func ingredientNamed(ctx context.Context, t *testing.T, cat *catalog.Store, name string) catalog.Ingredient {
	t.Helper()
	in, ok, err := cat.MatchIngredient(ctx, name)
	if err != nil || !ok {
		t.Fatalf("seeded ingredient %q: ok %v, err %v", name, ok, err)
	}
	return in
}

// catalog-densities fills a missing density from the shipped extract, leaves a
// curated density unchanged, and changes nothing on a second run (ADR-00061
// obligation 7).
func TestDensitiesTaskFillsMissingKeepsCuratedAndIsIdempotent(t *testing.T) {
	ctx := taskContext(t)
	d := migratedTestDB(t)
	cat := catalog.New(d)

	honey := ingredientNamed(ctx, t, cat, "honey")
	if honey.DensityGPerML != nil {
		t.Fatalf("seeded honey already has a density %v; the test needs it missing", *honey.DensityGPerML)
	}
	curated := 1.5
	molasses := ingredientNamed(ctx, t, cat, "molasses")
	molasses.DensityGPerML = &curated
	if err := cat.UpdateIngredient(ctx, molasses); err != nil {
		t.Fatal(err)
	}

	task, err := densitiesTask(d)
	if err != nil {
		t.Fatal(err)
	}
	first, err := task.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	honey = ingredientNamed(ctx, t, cat, "honey")
	if honey.DensityGPerML == nil || *honey.DensityGPerML <= 1 || *honey.DensityGPerML >= 2 {
		t.Errorf("honey density = %v, want the extract's (about 1.43 g/ml)", honey.DensityGPerML)
	}
	if honey.USDAID == nil {
		t.Error("honey was given a density but no FDC id")
	}
	molasses = ingredientNamed(ctx, t, cat, "molasses")
	if molasses.DensityGPerML == nil || *molasses.DensityGPerML != curated {
		t.Errorf("curated molasses density = %v, want %v unchanged", molasses.DensityGPerML, curated)
	}
	if first.Counts["densities_filled"] < 1 || first.Counts["foods_checked"] == 0 {
		t.Errorf("first run counts = %v", first.Counts)
	}
	if !strings.HasPrefix(first.Summary, fmt.Sprintf("Densities filled: %d central,", first.Counts["densities_filled"])) {
		t.Errorf("first run summary = %q", first.Summary)
	}

	before := ingredientRows(ctx, t, cat)
	second, err := task.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after := ingredientRows(ctx, t, cat); !maps.Equal(before, after) {
		for name, row := range after {
			if before[name] != row {
				t.Errorf("second run changed %s: %s -> %s", name, before[name], row)
			}
		}
	}
	if second.Counts["densities_filled"] != 0 || second.Counts["ingredients_filled"] != 0 {
		t.Errorf("second run counts = %v, want nothing filled", second.Counts)
	}
}

// A broken catalog fails the run with the cause, rather than recording an
// empty success.
func TestDensitiesTaskFailsWhenTheCatalogFails(t *testing.T) {
	_, err := fillDensities(testContext(t), failingCatalog{})
	if err == nil || !strings.Contains(err.Error(), "catalog is down") {
		t.Fatalf("err = %v, want the catalog's error", err)
	}
}

type failingCatalog struct{ densityCatalog }

func (failingCatalog) MatchIngredient(context.Context, string) (catalog.Ingredient, bool, error) {
	return catalog.Ingredient{}, false, fmt.Errorf("catalog is down")
}

// ADR-00061 obligation 10, checked against an independent reference: after
// one run on a fresh database, "1 cup" of each staple renders in Weight mode,
// through the line builder the recipe page uses, as the food's own USDA cup
// weight (its "1 cup" portion in the extract) rounded the way the page rounds
// grams. The density need not come from that cup portion, so this catches a
// density taken from a coarse teaspoon or tablespoon.
func TestDensitiesTaskWeighsACupAsUSDADoes(t *testing.T) {
	ctx := taskContext(t)
	d := migratedTestDB(t)
	cat := catalog.New(d)
	task, err := densitiesTask(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Run(ctx); err != nil {
		t.Fatal(err)
	}
	cupGrams := usdaCupGrams(t)
	opts, err := display.ParseOptions("", "", display.UnitsWeight, recipe.Recipe{})
	if err != nil {
		t.Fatal(err)
	}
	lines := display.NewLineBuilder(cat, opts)
	build := func(in catalog.Ingredient, a quantity.Amount) string {
		t.Helper()
		l, err := lines.Build(ctx, recipe.IngredientLine{Amount: a, Ingredient: recipe.IngredientID(in.ID), Rule: quantity.RuleLinear})
		if err != nil {
			t.Fatal(err)
		}
		return l.Head
	}
	for _, name := range []string{
		"all-purpose flour", "granulated sugar", "brown sugar", "butter", "milk", "olive oil",
		"vegetable oil", "white rice", "salt", "honey", "sour cream", "ketchup",
	} {
		t.Run(name, func(t *testing.T) {
			in := ingredientNamed(ctx, t, cat, name)
			if in.USDAID == nil {
				t.Fatalf("%s has no FDC id", name)
			}
			ref, ok := cupGrams[*in.USDAID]
			if !ok {
				t.Fatalf("FDC %d has no 1-cup portion in the extract", *in.USDAID)
			}
			got := build(in, quantity.Amount{Qty: quantity.Exact(quantity.Int(1)), Unit: quantity.MustUnit("cup")})
			// The reference in grams, rounded by the same builder.
			want := build(in, quantity.Amount{Qty: quantity.Exact(rat(t, ref)), Unit: quantity.MustUnit("g")})
			if got != want {
				t.Errorf("1 cup %s = %q, want %q (USDA: %s g a cup)", name, got, want, ref)
			}
			t.Logf("1 cup %s = %s (USDA cup: %s g)", name, got, ref)
		})
	}
}

// usdaCupGrams reads the gram weight of each food's "1 cup" portion (packed for
// brown sugar) from the shipped extract.
func usdaCupGrams(t *testing.T) map[int64]string {
	t.Helper()
	f, err := usda.Shipped().Open("food_portion.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]string{}
	for _, r := range recs[1:] { // fdc_id,seq_num,amount,measure_unit_id,portion_description,modifier,gram_weight
		if r[2] != "1" || (r[5] != "cup" && r[5] != "cup packed") {
			continue
		}
		id, err := strconv.ParseInt(r[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		out[id] = r[6]
	}
	return out
}

func rat(t *testing.T, s string) quantity.Rat {
	t.Helper()
	r, err := quantity.ParseRat(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A household's own ingredient, which is where ingestion puts a new one, gets
// its density from a food of the same name; another household's rows and the
// central catalog are not touched by that household's pass; and the task's
// second run changes nothing.
func TestDensitiesTaskFillsHouseholdIngredients(t *testing.T) {
	ctx := taskContext(t)
	d := migratedTestDB(t)
	cat := catalog.New(d)
	hs := household.New(d)
	a, err := hs.Create(ctx, "a", "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	b, err := hs.Create(ctx, "b", "b@example.com")
	if err != nil {
		t.Fatal(err)
	}
	inA, inB := household.WithContext(ctx, a), household.WithContext(ctx, b)
	mk := func(ctx context.Context, name string) catalog.Ingredient {
		t.Helper()
		in, err := cat.CreateIngredient(ctx, catalog.Ingredient{Name: name, Aisle: "baking"})
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	lardA, lardB, central := mk(inA, "lard"), mk(inB, "lard"), mk(ctx, "potato flour")

	// Household a's pass alone.
	rep, err := usda.FillOverlay(inA, cat, usda.Shipped())
	if err != nil {
		t.Fatal(err)
	}
	got := func(ctx context.Context, in catalog.Ingredient) catalog.Ingredient {
		t.Helper()
		out, err := cat.GetIngredient(ctx, in.ID)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if a := got(inA, lardA); a.DensityGPerML == nil || a.USDAID != nil {
		t.Errorf("household a's lard = density %v, FDC id %v; want a density and no id", a.DensityGPerML, a.USDAID)
	}
	if b := got(inB, lardB); b.DensityGPerML != nil {
		t.Errorf("household b's lard got density %v from household a's pass", *b.DensityGPerML)
	}
	if c := got(ctx, central); c.DensityGPerML != nil || c.USDAID != nil {
		t.Errorf("central potato flour changed by household a's pass: %+v", c)
	}
	if rep.Densities != 1 {
		t.Errorf("household a's pass filled %d densities, want 1", rep.Densities)
	}

	// The task fills the rest, then a second run changes nothing.
	task, err := densitiesTask(d)
	if err != nil {
		t.Fatal(err)
	}
	first, err := task.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got(inB, lardB).DensityGPerML == nil || got(ctx, central).DensityGPerML == nil {
		t.Error("the task left household b's lard or central potato flour without a density")
	}
	if first.Counts["household_densities_filled"] != 1 || first.Counts["households_checked"] != 2 {
		t.Errorf("first run counts = %v, want household b's lard filled in 2 households", first.Counts)
	}
	second, err := task.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.Counts["household_densities_filled"] != 0 || second.Counts["densities_filled"] != 0 {
		t.Errorf("second run counts = %v, want nothing filled", second.Counts)
	}
}
