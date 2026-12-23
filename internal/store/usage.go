package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/kaecyra/gobbler/internal/store/storedb"
)

// RecipesUsingIngredient returns how many recipes use the ingredient, whichever
// household they belong to. It backs the operator's list of new ingredients,
// each of which is one household's (ADR-00064); the caller is responsible for
// being the operator.
func (s *Store) RecipesUsingIngredient(ctx context.Context, ingredientID int64) (int64, error) {
	n, err := s.q.CountRecipesUsingIngredient(ctx, sql.NullInt64{Int64: ingredientID, Valid: true})
	if err != nil {
		return 0, fmt.Errorf("count recipes using ingredient %d: %w", ingredientID, err)
	}
	return n, nil
}

// RecipeCountsByIngredient returns, for each ingredient the household's recipes
// use, how many of its recipes use it, keyed by ingredient id. An ingredient no
// recipe uses is absent. It counts recipes, not rows,
// and only the household's own: the catalog page shows it beside central
// entries too, and another household's use of those is not this household's to
// see (ADR-00018).
func (s *Store) RecipeCountsByIngredient(ctx context.Context) (map[int64]int64, error) {
	hid, err := scope(ctx)
	if err != nil {
		return nil, err
	}
	out := map[int64]int64{}
	err = s.read(ctx, func(q *storedb.Queries) error {
		rows, err := q.CountRecipesByIngredient(ctx, hid)
		if err != nil {
			return readErr("recipes by ingredient", err)
		}
		for _, r := range rows {
			out[r.IngredientID.Int64] = r.Recipes
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
