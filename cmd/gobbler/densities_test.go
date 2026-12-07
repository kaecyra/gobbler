package main

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/recipe/display"
)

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
	ctx := testContext(t)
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
	if !strings.HasPrefix(first.Summary, fmt.Sprintf("Densities filled: %d.", first.Counts["densities_filled"])) {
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

type failingCatalog struct{ usda.Catalog }

func (failingCatalog) MatchIngredient(context.Context, string) (catalog.Ingredient, bool, error) {
	return catalog.Ingredient{}, false, fmt.Errorf("catalog is down")
}

// ADR-00061 obligation 10: after one run on a fresh database, a cup of each
// common ingredient the seed links renders in grams in Weight mode, through
// the same line builder the recipe page uses.
func TestDensitiesTaskMakesWeightModeShowGrams(t *testing.T) {
	ctx := testContext(t)
	d := migratedTestDB(t)
	cat := catalog.New(d)
	task, err := densitiesTask(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Run(ctx); err != nil {
		t.Fatal(err)
	}
	opts, err := display.ParseOptions("", "", display.UnitsWeight, recipe.Recipe{})
	if err != nil {
		t.Fatal(err)
	}
	lines := display.NewLineBuilder(cat, opts)
	cup := quantity.Amount{Qty: quantity.Exact(quantity.Int(1)), Unit: quantity.MustUnit("cup")}
	for _, name := range []string{"all-purpose flour", "granulated sugar", "brown sugar", "butter", "milk", "vegetable oil", "olive oil", "white rice", "salt"} {
		in := ingredientNamed(ctx, t, cat, name)
		l, err := lines.Build(ctx, recipe.IngredientLine{Amount: cup, Ingredient: recipe.IngredientID(in.ID), Rule: quantity.RuleLinear})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(l.Head, " g "+name) {
			t.Errorf("1 cup %s in Weight mode = %q, want grams", name, l.Text)
		}
		t.Logf("1 cup %s -> %s", name, l.Text)
	}
}
