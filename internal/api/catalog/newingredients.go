package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
)

// changesShown is how many automatic changes the operator sees.
const changesShown = 50

// NewIngredients is the operator's page of new ingredients (ADR-00064).
type NewIngredients struct {
	Waiting []WaitingIngredient
	// Automatic is what was settled without a person, newest first.
	Automatic []Change
	// Aisles and Existing are the central catalog's aisles and ingredient
	// names, to choose from.
	Aisles   []string
	Existing []string
}

// WaitingIngredient is one that needs a decision.
type WaitingIngredient struct {
	Ingredient Ingredient
	Guess      Guess
	// SameAs names the central ingredient the guess takes it for; empty when
	// that is not in doubt.
	SameAs string
	// Foods are the foods it may be, likeliest first, the guess's among them.
	// The food the ingredient already has leads when it is not one of those; its
	// density is 0 when the shipped extract does not hold it.
	Foods []Food
	// Recipes is how many recipes use it.
	Recipes int64
	// Duplicates is how many other households' ingredients adding it merges.
	Duplicates int
}

// OperatorNewIngredients returns the ingredients waiting for a decision and
// the ones settled without one. It names no household.
func (s *Service) OperatorNewIngredients(ctx context.Context, c Caller) (NewIngredients, error) {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return NewIngredients{}, err
	}
	if s.uses == nil {
		return NewIngredients{}, errors.New("catalog service: no recipe counter is configured")
	}
	foods, err := usda.ShippedFoods()
	if err != nil {
		return NewIngredients{}, fmt.Errorf("read the shipped foods: %w", err)
	}
	central, err := s.catalog.ListIngredients(ctx)
	if err != nil {
		return NewIngredients{}, err
	}
	out := NewIngredients{Aisles: complete.Aisles(central)}
	names := make(map[int64]string, len(central))
	for _, in := range central {
		names[in.ID] = in.Name
		out.Existing = append(out.Existing, in.Name)
	}
	waiting, err := s.catalog.WaitingIngredients(ctx, !s.completing(ctx))
	if err != nil {
		return NewIngredients{}, err
	}
	for _, w := range waiting {
		n, err := s.uses.RecipesUsingIngredient(ctx, w.Ingredient.ID)
		if err != nil {
			return NewIngredients{}, err
		}
		out.Waiting = append(out.Waiting, WaitingIngredient{
			Ingredient: w.Ingredient, Guess: w.Guess, SameAs: names[w.Guess.SameAs], Recipes: n, Duplicates: w.Duplicates,
			Foods: withOwnFood(complete.Shortlist(w.Ingredient.Name, foods, complete.ShortlistSize), foods, w.Ingredient.USDAID),
		})
	}
	if out.Automatic, err = s.catalog.IngredientChanges(ctx, changesShown); err != nil {
		return NewIngredients{}, err
	}
	return out, nil
}

// withOwnFood is list with the food own, which the ingredient already has, in
// front if list lacks it.
func withOwnFood(list, all []Food, own *int64) []Food {
	if own == nil {
		return list
	}
	is := func(f Food) bool { return f.ID == *own }
	if slices.ContainsFunc(list, is) {
		return list
	}
	food := Food{ID: *own, Description: fmt.Sprintf("USDA food %d", *own)}
	if i := slices.IndexFunc(all, is); i >= 0 {
		food = all[i]
	}
	return append([]Food{food}, list...)
}

// OperatorCountNewIngredients is how many ingredients wait for a decision.
func (s *Service) OperatorCountNewIngredients(ctx context.Context, c Caller) (int, error) {
	if err := s.operator(c); err != nil {
		return 0, err
	}
	return s.catalog.CountWaitingIngredients(ctx, !s.completing(ctx))
}

// OperatorAddIngredient adds waiting ingredient id to the central catalog in
// aisle, as the food with id food, or 0 for one USDA does not list. The density
// is the food's, or the one the ingredient has if it already has that food. Any
// other food that is not in the shipped extract is ErrInvalid.
func (s *Service) OperatorAddIngredient(ctx context.Context, c Caller, id int64, aisle string, food int64) error {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return err
	}
	density, err := foodDensity(food)
	if err != nil {
		return err
	}
	return s.catalog.AddWaitingIngredient(ctx, id, aisle, food, density)
}

// foodDensity is the shipped extract's density for a food, nil for food 0 and
// for one it does not hold, which the store refuses unless the ingredient
// already has it.
func foodDensity(food int64) (*float64, error) {
	if food == 0 {
		return nil, nil
	}
	foods, err := usda.ShippedFoods()
	if err != nil {
		return nil, fmt.Errorf("read the shipped foods: %w", err)
	}
	i := slices.IndexFunc(foods, func(f Food) bool { return f.ID == food })
	if i < 0 {
		return nil, nil
	}
	return &foods[i].DensityGPerML, nil
}

// OperatorKeepPrivate leaves waiting ingredient id to its household for good,
// with the aisle and food as OperatorAddIngredient takes them. The aisle may be
// empty: something that is not a food has none.
func (s *Service) OperatorKeepPrivate(ctx context.Context, c Caller, id int64, aisle string, food int64) error {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return err
	}
	density, err := foodDensity(food)
	if err != nil {
		return err
	}
	return s.catalog.KeepPrivate(ctx, id, aisle, food, density)
}

// OperatorMergeIngredient merges waiting ingredient id into the central
// ingredient name answers to. A name that is not central is ErrInvalid.
func (s *Service) OperatorMergeIngredient(ctx context.Context, c Caller, id int64, name string) error {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return err
	}
	in, ok, err := s.catalog.MatchIngredient(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: no ingredient in the catalog is called %q", ErrInvalid, name)
	}
	return s.catalog.MergeWaitingIngredient(ctx, id, in.ID)
}

// OperatorKeepSeparate says waiting ingredient id is not the one it was taken
// for.
func (s *Service) OperatorKeepSeparate(ctx context.Context, c Caller, id int64) error {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return err
	}
	return s.catalog.KeepSeparate(ctx, id)
}

// OperatorUndoMerge reverses automatic merge changeID.
func (s *Service) OperatorUndoMerge(ctx context.Context, c Caller, changeID int64) error {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return err
	}
	return s.catalog.UndoMerge(ctx, changeID)
}

// OperatorNewIngredients is Service.OperatorNewIngredients.
func (b *Bound) OperatorNewIngredients(ctx context.Context) (NewIngredients, error) {
	return b.s.OperatorNewIngredients(ctx, b.who(ctx))
}

// OperatorCountNewIngredients is Service.OperatorCountNewIngredients.
func (b *Bound) OperatorCountNewIngredients(ctx context.Context) (int, error) {
	return b.s.OperatorCountNewIngredients(ctx, b.who(ctx))
}

// OperatorAddIngredient is Service.OperatorAddIngredient.
func (b *Bound) OperatorAddIngredient(ctx context.Context, id int64, aisle string, food int64) error {
	return b.s.OperatorAddIngredient(ctx, b.who(ctx), id, aisle, food)
}

// OperatorMergeIngredient is Service.OperatorMergeIngredient.
func (b *Bound) OperatorMergeIngredient(ctx context.Context, id int64, name string) error {
	return b.s.OperatorMergeIngredient(ctx, b.who(ctx), id, name)
}

// OperatorKeepSeparate is Service.OperatorKeepSeparate.
func (b *Bound) OperatorKeepSeparate(ctx context.Context, id int64) error {
	return b.s.OperatorKeepSeparate(ctx, b.who(ctx), id)
}

// OperatorKeepPrivate is Service.OperatorKeepPrivate.
func (b *Bound) OperatorKeepPrivate(ctx context.Context, id int64, aisle string, food int64) error {
	return b.s.OperatorKeepPrivate(ctx, b.who(ctx), id, aisle, food)
}

// OperatorUndoMerge is Service.OperatorUndoMerge.
func (b *Bound) OperatorUndoMerge(ctx context.Context, changeID int64) error {
	return b.s.OperatorUndoMerge(ctx, b.who(ctx), changeID)
}
