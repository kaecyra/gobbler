package seed_test

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"

	"github.com/kaecyra/gobbler/internal/catalog/seed"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
)

const fdcLinksMigration = "00049_seed-fdc-links.sql"

// The FoodData Central ids ship in migration 00049. If the JSON or the renderer
// changes, this fails until the migration is regenerated with
// `go run ./internal/catalog/seed/genseed -fdc-links`.
func TestMigrationHoldsRenderedFDCLinks(t *testing.T) {
	raw, err := os.ReadFile("../../db/migrations/" + fdcLinksMigration)
	if err != nil {
		t.Fatal(err)
	}
	up, down, err := seed.FDCLinksSQL()
	if err != nil {
		t.Fatal(err)
	}
	upPart, downPart, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("migration has no Down section")
	}
	if up == "" || !strings.Contains(upPart, up) {
		t.Error("migration 00049's Up does not contain FDCLinksSQL's Up")
	}
	if down == "" || !strings.Contains(downPart, down) {
		t.Error("migration 00049's Down does not contain FDCLinksSQL's Down")
	}
}

// ADR-00061 obligation 10: the seed names a FoodData Central id for at least
// these ingredients, and no two ingredients share one (the column is unique).
func TestSeedLinksTheCommonIngredients(t *testing.T) {
	is, err := seed.Ingredients()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*int64{}
	owner := map[int64]string{}
	for _, i := range is {
		byName[i.Name] = i.USDAFDCID
		if i.USDAFDCID == nil {
			continue
		}
		if prev, ok := owner[*i.USDAFDCID]; ok {
			t.Errorf("FDC id %d is on both %q and %q", *i.USDAFDCID, prev, i.Name)
		}
		owner[*i.USDAFDCID] = i.Name
	}
	for _, name := range []string{"all-purpose flour", "granulated sugar", "brown sugar", "butter", "milk", "vegetable oil", "olive oil", "white rice", "salt"} {
		if byName[name] == nil {
			t.Errorf("seed ingredient %q has no FoodData Central id", name)
		}
	}
}

// Migration 00049 links the central seed rows that have no id, leaves a row an
// operator linked and an id another ingredient already holds alone, and Down
// clears only the ids Up set.
func TestMigration00049LinksOnlyUnlinkedSeedRows(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	before := fstest.MapFS{}
	entries, err := fs.ReadDir(db.Migrations(), ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "00049" || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		b, err := fs.ReadFile(db.Migrations(), e.Name())
		if err != nil {
			t.Fatal(err)
		}
		before[e.Name()] = &fstest.MapFile{Data: b}
	}
	if err := db.Migrate(ctx, d, before); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		// The operator linked butter to another food by hand.
		`UPDATE ingredients SET usda_fdc_id = 999001 WHERE household_id IS NULL AND name = 'butter'`,
		// Another ingredient already holds the id the seed gives flour.
		`INSERT INTO ingredients (name, aisle, usda_fdc_id, reviewed) VALUES ('pastry flour', 'baking', 168894, 1)`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatalf("migrating through 00049: %v", err)
	}
	want := map[string]any{"milk": int64(171265), "brown sugar": int64(168833), "butter": int64(999001), "all-purpose flour": nil, "pastry flour": int64(168894)}
	assertLinks(ctx, t, d, want)

	p, err := goose.NewProvider(goose.DialectSQLite3, d, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 48); err != nil {
		t.Fatalf("rolling back 00049: %v", err)
	}
	want["milk"], want["brown sugar"] = nil, nil
	assertLinks(ctx, t, d, want)
}

func assertLinks(ctx context.Context, t *testing.T, d *sql.DB, want map[string]any) {
	t.Helper()
	for name, id := range want {
		var got sql.NullInt64
		if err := d.QueryRowContext(ctx, `SELECT usda_fdc_id FROM ingredients WHERE household_id IS NULL AND name = ?`, name).Scan(&got); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		switch {
		case id == nil && got.Valid:
			t.Errorf("%s: usda_fdc_id = %d, want none", name, got.Int64)
		case id != nil && (!got.Valid || got.Int64 != id.(int64)):
			t.Errorf("%s: usda_fdc_id = %v, want %d", name, got, id)
		}
	}
}
