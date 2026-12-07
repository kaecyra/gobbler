package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// densitiesEvery is how often the shipped extract is run over the catalog. An
// interval schedule runs at start-up, so a new deployment, or a new binary
// with a regenerated extract, fills its densities without waiting for a time
// of day; after that, once a day picks up the ingredients ingestion created
// since. The runner runs one task at a time, so it never overlaps the backup.
const densitiesEvery = 24 * time.Hour

// densitiesTask fills missing densities and FDC ids from the FoodData Central
// extract embedded in the binary (ADR-00061). It is the USDA import with its
// rules unchanged: it fills only what is empty, never overwrites a curated
// value, and a second run changes nothing. A failed run is recorded and tried
// at the next run: nothing a person is waiting on depends on it.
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

// fillDensities runs the import over the shipped extract and reports what it
// changed. Offers and partial matches are left out: acting on them is the
// operator's job with import-usda, not a nightly task's.
func fillDensities(ctx context.Context, cat usda.Catalog) (maintenance.Result, error) {
	rep, err := usda.Import(ctx, cat, usda.Shipped())
	if err != nil {
		return maintenance.Result{}, fmt.Errorf("fill densities from the shipped FoodData Central extract: %w", err)
	}
	return maintenance.Result{
		Summary: fmt.Sprintf("Densities filled: %d. Ingredients matched: %d.", rep.Densities, rep.Matched),
		Counts: map[string]int64{
			"densities_filled":    int64(rep.Densities),
			"ingredients_filled":  int64(rep.Filled),
			"ingredients_matched": int64(rep.Matched),
			"foods_checked":       int64(rep.Foods),
			"foods_unmatched":     int64(rep.Unmatched),
		},
	}, nil
}
