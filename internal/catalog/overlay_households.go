package catalog

import (
	"context"
	"fmt"
)

// OverlayIngredientHouseholds returns the ids of the households that have
// ingredients of their own, in id order. The catalog-densities task fills
// those ingredients one household at a time (ADR-00061), because a household's
// rows are only visible in its scope.
func (s *Store) OverlayIngredientHouseholds(ctx context.Context) ([]int64, error) {
	rows, err := s.q.ListOverlayIngredientHouseholds(ctx)
	if err != nil {
		return nil, fmt.Errorf("list households with their own ingredients: %w", err)
	}
	out := make([]int64, 0, len(rows))
	for _, r := range rows {
		if r.Valid {
			out = append(out, r.Int64)
		}
	}
	return out, nil
}
