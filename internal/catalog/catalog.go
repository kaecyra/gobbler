// Package catalog is the store for the canonical ingredient catalog, units and
// equipment (ADR-00008, ADR-00005). It owns the SQL for those tables, written
// in queries/ and generated into catalogdb by sqlc (ADR-00014), matching
// of free text to a canonical entry, and the transactional merge of two
// ingredients, in two layers: the central catalog every household reads and a
// per-household overlay (ADR-00018). Ingredient calls act in the scope of the
// household on the context (scope.go). The schema and the curated seed arrive through the migration
// in internal/db/migrations; the seed data itself lives in internal/catalog/seed.
//
// Nothing here creates a catalog entry as a side effect of matching: a match
// that finds nothing returns false, and creation is always an explicit call
// (ADR-00008 obligation 3).
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kaecyra/gobbler/internal/catalog/catalogdb"
	"github.com/kaecyra/gobbler/internal/db"
)

// Uncategorised is the aisle of an ingredient nobody has filed yet: what one
// created from a recipe has until it is completed (ADR-00064). It is the
// shopping list's name for it (shopping.Uncategorised), which internal/ingest's
// tests pin.
const Uncategorised = "uncategorised"

// ErrNotFound is returned when an entry looked up by id does not exist.
var ErrNotFound = errors.New("catalog entry not found")

// ErrConflict is returned when a name or alias is already taken by another
// entry of the same kind.
var ErrConflict = errors.New("catalog name or alias already in use")

// ErrInvalid is returned when an entry fails validation before it is stored.
var ErrInvalid = errors.New("invalid catalog entry")

// ErrCentral is returned when a household tries to change a central entry
// beyond its own aliases and aisle, or to merge one away (ADR-00018). It always
// arrives wrapped in ErrInvalid, so it maps to a bad request.
var ErrCentral = errors.New("central catalog entries are curated by the operator")

func errCentral(what string) error {
	return fmt.Errorf("%w: %w: %s", ErrInvalid, ErrCentral, what)
}

// Store reads and writes the catalog. It is safe for concurrent use.
type Store struct {
	db *sql.DB
	q  *catalogdb.Queries

	// mergeHooks run inside the ingredient merge transaction. See
	// OnIngredientMerge.
	mergeHooks []MergeHook
	// lineKeepers record and restore what an undoable merge moves. See
	// OnUndoableMerge.
	lineKeepers []LineKeeper
}

// New returns a Store over d, which must already be migrated.
func New(d *sql.DB) *Store { return &Store{db: d, q: catalogdb.New(d)} }

// normalize is the stored and compared form of a name or alias: trimmed,
// lower-case, runs of whitespace collapsed to one space.
func normalize(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// normalizeAliases normalizes, drops empties and duplicates, and rejects an
// alias equal to the entry's own name.
func normalizeAliases(name string, aliases []string) []string {
	seen := map[string]bool{name: true}
	var out []string
	for _, a := range aliases {
		a = normalize(a)
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

// validateName rejects names that are empty or carry a qualifier: ingredient
// names exclude preparation ("melted butter" is "butter" plus "melted").
func validateName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: name is empty", ErrInvalid)
	}
	if strings.ContainsAny(name, ",()") {
		return fmt.Errorf("%w: name %q carries a qualifier; store the bare name", ErrInvalid, name)
	}
	return nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// wrapWrite maps a UNIQUE or PRIMARY KEY violation to ErrConflict and wraps
// anything else, including CHECK, NOT NULL and foreign key failures, as it is.
func wrapWrite(what string, err error) error {
	return db.WrapWrite(what, err, ErrConflict, db.ConstraintUnique, db.ConstraintPrimaryKey)
}

// withTx runs fn in one transaction over the generated queries.
func (s *Store) withTx(ctx context.Context, fn func(q *catalogdb.Queries, tx *sql.Tx) error) error {
	return db.WithTx(ctx, s.db, s.q, fn)
}

func nullFloat(p *float64) sql.NullFloat64 {
	if p == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *p, Valid: true}
}

func nullInt(p *int64) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *p, Valid: true}
}
