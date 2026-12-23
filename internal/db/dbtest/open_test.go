package dbtest

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
)

// The copy tests run on is the database the migrations build: the same schema,
// the same version and the same seed.
func TestOpenIsTheMigratedDatabase(t *testing.T) {
	ctx := t.Context()
	want, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = want.Close() })
	if err := db.Migrate(ctx, want, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	got := Open(t)

	for _, q := range []string{
		"SELECT type || name || COALESCE(sql, '') FROM sqlite_master ORDER BY 1",
		"SELECT version_id FROM goose_db_version ORDER BY 1",
		"SELECT name || aisle FROM ingredients ORDER BY 1",
		"SELECT alias FROM ingredient_aliases ORDER BY 1",
	} {
		g, w := rows(t, got, q), rows(t, want, q)
		if len(w) == 0 || !slices.Equal(g, w) {
			t.Errorf("%s: the copy has %d rows, the migrated database %d, or they differ", q, len(g), len(w))
		}
	}
}

// Each test has a database of its own: a write in one is not seen in another.
func TestOpenGivesSeparateDatabases(t *testing.T) {
	a, b := Open(t), Open(t)
	if _, err := a.ExecContext(t.Context(), "INSERT INTO ingredients (name, aisle) VALUES ('zz only in a', 'x')"); err != nil {
		t.Fatal(err)
	}
	if n := rows(t, b, "SELECT name FROM ingredients WHERE name = 'zz only in a'"); len(n) != 0 {
		t.Error("a write to one test database appeared in another")
	}
}

func rows(t *testing.T, d *sql.DB, q string) []string {
	t.Helper()
	r, err := d.QueryContext(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var out []string
	for r.Next() {
		var s string
		if err := r.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
