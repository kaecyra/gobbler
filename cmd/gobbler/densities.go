package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// densitiesEvery is how often the shipped extract is run over the catalog. An
// interval schedule runs at start-up, so a new deployment, or a new binary
// with a regenerated extract, fills its densities without waiting for a time
// of day; after that, once a day picks up the ingredients created since,
// central or a household's own. The runner runs one task at a time, so it
// never overlaps the backup.
const densitiesEvery = 24 * time.Hour

// densitiesTask fills missing densities from the FoodData Central extract
// embedded in the binary (ADR-00061): first the central catalog, which also
// gains FDC ids, then each household's own ingredients, which is where
// ingestion creates them. It fills only what is empty, never overwrites a
// curated value, and a second run changes nothing. A failed run is recorded
// and tried at the next run: nothing a person is waiting on depends on it.
func densitiesTask(d *sql.DB) (maintenance.Task, error) {
	every, err := maintenance.Every(densitiesEvery)
	if err != nil {
		return maintenance.Task{}, err
	}
	cat := catalog.New(d)
	return maintenance.Task{
		Name: usda.TaskName, Label: "Ingredient densities", Schedule: every,
		Run: func(ctx context.Context) (maintenance.Result, error) { return fillDensities(ctx, cat) },
	}, nil
}

// densityCatalog is what the task needs from the catalog (*catalog.Store).
type densityCatalog interface {
	usda.Catalog
	OverlayIngredientHouseholds(ctx context.Context) ([]int64, error)
}

// fillDensities runs the import over the shipped extract for the central
// catalog, then FillOverlay in the scope of each household that has
// ingredients of its own, and reports what it changed. Offers and partial
// matches are left out: acting on them is the operator's job with
// import-usda, not a nightly task's.
func fillDensities(ctx context.Context, cat densityCatalog) (maintenance.Result, error) {
	// The central pass must not run in a household's scope, or its writes
	// would land in that household's overlay.
	central := household.WithoutHousehold(ctx)
	rep, err := usda.Import(central, cat, usda.Shipped())
	if err != nil {
		return maintenance.Result{}, fmt.Errorf("fill densities from the shipped FoodData Central extract: %w", err)
	}
	ids, err := cat.OverlayIngredientHouseholds(central)
	if err != nil {
		return maintenance.Result{}, err
	}
	var own int
	for _, id := range ids {
		hrep, err := usda.FillOverlay(household.WithContext(central, household.Household{ID: id}), cat, usda.Shipped())
		if err != nil {
			return maintenance.Result{}, fmt.Errorf("fill densities of household %d's ingredients: %w", id, err)
		}
		own += hrep.Densities
	}
	return maintenance.Result{
		Summary: fmt.Sprintf("Densities filled: %d central, %d in %d households.", rep.Densities, own, len(ids)),
		Counts: map[string]int64{
			"densities_filled":           int64(rep.Densities),
			"ingredients_filled":         int64(rep.Filled),
			"ingredients_matched":        int64(rep.Matched),
			"foods_checked":              int64(rep.Foods),
			"foods_unmatched":            int64(rep.Unmatched),
			"households_checked":         int64(len(ids)),
			"household_densities_filled": int64(own),
		},
	}, nil
}
