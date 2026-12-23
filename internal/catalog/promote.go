package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kaecyra/gobbler/internal/catalog/catalogdb"
)

// promote moves the overlay entry id into the central layer on tx (ADR-00018).
// The entry keeps its id, so the rows of the household it came from need no
// rewrite. Every other household's overlay entry that duplicates it, by exact
// name or alias, is merged into it: that household's rows are re-pointed
// through the merge hooks, and its aliases and reviewed aisle stay as its own
// aliases and aisle override on the promoted entry. It returns ErrConflict if
// the entry's name or an alias is already central, and ErrNotFound if id is not
// an overlay entry.
func (s *Store) promote(ctx context.Context, q *catalogdb.Queries, tx *sql.Tx, id int64) error {
	e, err := overlayEntry(ctx, q, id)
	if err != nil {
		return err
	}
	aliases, err := q.ListOverlayIngredientAliases(ctx, id)
	if err != nil {
		return fmt.Errorf("read aliases of ingredient %d: %w", id, err)
	}
	for _, term := range append([]string{e.Name}, aliases...) {
		if _, ok, err := findIngredient(ctx, q, 0, term); err != nil {
			return err
		} else if ok {
			return fmt.Errorf("%w: %q is already in the central catalog", ErrConflict, term)
		}
	}
	dups, err := q.ListPromotionDuplicates(ctx, id)
	if err != nil {
		return fmt.Errorf("list duplicates of ingredient %d: %w", id, err)
	}
	if _, err := q.PromoteIngredient(ctx, id); err != nil {
		return wrapWrite(fmt.Sprintf("promote ingredient %d", id), err)
	}
	if err := q.PromoteIngredientAliases(ctx, id); err != nil {
		return wrapWrite(fmt.Sprintf("promote aliases of ingredient %d", id), err)
	}
	if err := q.DeleteCompletion(ctx, id); err != nil {
		return fmt.Errorf("finish the completion of ingredient %d: %w", id, err)
	}
	for _, d := range dups {
		loser, err := overlayEntry(ctx, q, d.ID)
		if err != nil {
			return err
		}
		if err := s.fold(ctx, q, tx, id, loser); err != nil {
			return fmt.Errorf("merge duplicate of ingredient %d: %w", id, err)
		}
	}
	return nil
}

// overlayEntry reads the overlay entry id whichever household holds it, or
// returns ErrNotFound.
func overlayEntry(ctx context.Context, q *catalogdb.Queries, id int64) (catalogdb.Ingredient, error) {
	row, err := q.GetOverlayIngredient(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return catalogdb.Ingredient{}, fmt.Errorf("%w: ingredient %d", ErrNotFound, id)
	}
	if err != nil {
		return catalogdb.Ingredient{}, fmt.Errorf("read ingredient %d: %w", id, err)
	}
	return row, nil
}
