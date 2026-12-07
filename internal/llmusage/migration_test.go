package llmusage_test

import (
	"context"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/db/dbtest"
)

// usageMigration is the migration that adds the call record and the price
// table (ADR-00058 obligation 1): the only place its number is written in a
// test, so renumbering it changes one literal.
const usageMigration = "00043"

// The migration applies over the schema as it stood before it, and the schema
// refuses the rows the package must never write: an error with no message or a
// message on a success, a negative cost, and a price whose source and sync time
// disagree.
func TestUsageMigrationAddsTablesThatRefuseInconsistentRows(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, dbtest.MigrationsBelow(usageMigration)); err != nil {
		t.Fatalf("migrate to before %s: %v", usageMigration, err)
	}
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatalf("migrate over %s: %v", usageMigration, err)
	}
	const call = `INSERT INTO llm_calls (called_at, task, provider, model, input_tokens, output_tokens, latency_ms, outcome, error, cost_micros) VALUES ('2026-01-01T00:00:00Z', 'text', 'claude', 'm', 0, 0, 0, `
	for name, stmt := range map[string]string{
		"a success with an error":    call + `'ok', 'boom', NULL)`,
		"a failure with no error":    call + `'error', NULL, NULL)`,
		"a negative cost":            call + `'ok', NULL, -1)`,
		"an unknown outcome":         call + `'maybe', NULL, NULL)`,
		"a manual price with a sync": `INSERT INTO llm_prices VALUES ('claude', 'm', 1, 1, 'manual', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		"a synced price with none":   `INSERT INTO llm_prices VALUES ('claude', 'm', 1, 1, 'openrouter', NULL, '2026-01-01T00:00:00Z')`,
	} {
		if _, err := d.ExecContext(ctx, stmt); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, stmt := range map[string]string{
		"a success":       call + `'ok', NULL, 12)`,
		"a failure":       call + `'error', 'boom', NULL)`,
		"an unpriced one": call + `'ok', NULL, NULL)`,
	} {
		if _, err := d.ExecContext(ctx, stmt); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

// dropSyncMigration is the migration that drops llm_price_sync once the sync's
// status is read from maintenance_runs (ADR-00061 obligation 1).
const dropSyncMigration = 48

// The migration drops the old sync status table, and rolling it back puts the
// table back as 00043 made it, empty and still holding one row at most.
func TestDropSyncMigrationDropsTheStatusTableAndRollsBack(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	p, err := goose.NewProvider(goose.DialectSQLite3, d, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	exists := func() bool {
		var n int
		if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'llm_price_sync'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if _, err := p.UpTo(ctx, dropSyncMigration-1); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("llm_price_sync is missing before the migration")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO llm_price_sync (id, last_success_at) VALUES (1, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, dropSyncMigration); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if exists() {
		t.Fatal("llm_price_sync survived the migration")
	}
	if _, err := p.DownTo(ctx, dropSyncMigration-1); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if !exists() {
		t.Fatal("rolling back did not recreate llm_price_sync")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO llm_price_sync (id) VALUES (2)`); err == nil {
		t.Error("the recreated table accepted a second row")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO llm_price_sync (id, last_failure_at, last_error) VALUES (1, '2026-01-01T00:00:00Z', 'offline')`); err != nil {
		t.Errorf("the recreated table refused its one row: %v", err)
	}
}
