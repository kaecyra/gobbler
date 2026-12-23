// Package complete finishes the ingredients recipes bring in (ADR-00064). The
// LLM picks each one's aisle, its food from a shortlist of the shipped FoodData
// Central extract, and the ingredient it already is, if any. What it is sure of
// is settled at once by internal/catalog; the rest waits for the operator. No
// number comes from the LLM: the density is the extract's for the chosen food.
package complete

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/household"
)

// TaskName is the maintenance task that runs a Completer (ADR-00061).
const TaskName = "ingredient-completion"

// batchSize bounds one call, so its answer fits a provider's output limit.
const batchSize = 40

// Catalog is what completion needs of the catalog store (*catalog.Store).
type Catalog interface {
	QueuedIngredients(ctx context.Context) ([]catalog.Queued, error)
	ListIngredients(ctx context.Context) ([]catalog.Ingredient, error)
	CompleteIngredient(ctx context.Context, q catalog.Queued, g catalog.Guess, density *float64) (catalog.Outcome, error)
	FailCompletion(ctx context.Context, ids ...int64) error
}

// Suspensions says whether a household is suspended (*household.Store). Its
// ingredients stay queued.
type Suspensions interface {
	IsSuspended(ctx context.Context, householdID int64) (bool, error)
}

// Completer judges the queued ingredients. Every field but Log is required.
type Completer struct {
	Catalog     Catalog
	Classifier  Classifier
	Suspensions Suspensions
	// Available reports whether the text task has a provider now.
	Available func(ctx context.Context) bool
	Foods     []usda.Food
	Log       *slog.Logger

	// newOnly makes the next run leave the failed ingredients alone.
	newOnly atomic.Bool
}

// Report counts what a run did. Off says the text task has no provider, so
// nothing was judged.
type Report struct {
	Off                            bool
	Added, Merged, Waiting, Failed int64
}

// Due reports whether a run started now would judge an ingredient that has
// not been tried.
func (c *Completer) Due(ctx context.Context) (bool, error) {
	queued, err := c.pending(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(queued, func(q catalog.Queued) bool { return q.Attempts == 0 }), nil
}

// SkipFailedOnce makes the next Run judge only ingredients that have not been
// tried. Call it just before starting a run for a new one: otherwise every new
// ingredient would retry the failed ones, and a short outage would use up their
// attempts. They wait for the scheduled run.
func (c *Completer) SkipFailedOnce() { c.newOnly.Store(true) }

// pending is the queue without suspended households' ingredients, empty when
// there is no provider.
func (c *Completer) pending(ctx context.Context) ([]catalog.Queued, error) {
	queued, err := c.Catalog.QueuedIngredients(ctx)
	if err != nil || len(queued) == 0 || !c.Available(ctx) {
		return nil, err
	}
	suspended := map[int64]bool{}
	var out []catalog.Queued
	for _, q := range queued {
		off, known := suspended[q.HouseholdID]
		if !known {
			if off, err = c.Suspensions.IsSuspended(ctx, q.HouseholdID); err != nil {
				return nil, fmt.Errorf("read whether household %d is suspended: %w", q.HouseholdID, err)
			}
			suspended[q.HouseholdID] = off
		}
		if !off {
			out = append(out, q)
		}
	}
	return out, nil
}

// Run judges every queued ingredient, a household at a time, or only the
// untried ones after SkipFailedOnce. A call that fails
// counts against its ingredients and does not stop the other households; the
// run then ends in an error.
func (c *Completer) Run(ctx context.Context) (Report, error) {
	newOnly := c.newOnly.Swap(false)
	if !c.Available(ctx) {
		return Report{Off: true}, nil
	}
	queued, err := c.pending(ctx)
	if err != nil {
		return Report{}, err
	}
	if newOnly {
		queued = slices.DeleteFunc(queued, func(q catalog.Queued) bool { return q.Attempts > 0 })
	}
	var rep Report
	var errs []error
	for len(queued) > 0 {
		n := 1
		for n < len(queued) && n < batchSize && queued[n].HouseholdID == queued[0].HouseholdID {
			n++
		}
		if err := c.batch(ctx, queued[:n], &rep); err != nil {
			errs = append(errs, err)
		}
		if ctx.Err() != nil {
			break
		}
		queued = queued[n:]
	}
	return rep, errors.Join(errs...)
}

// batch makes one call for one household's ingredients and applies the answer.
func (c *Completer) batch(ctx context.Context, batch []catalog.Queued, rep *Report) error {
	// The central scope: what an answer may name is the same for everyone.
	central, err := c.Catalog.ListIngredients(household.WithoutHousehold(ctx))
	if err != nil {
		return fmt.Errorf("list the central catalog: %w", err)
	}
	req, ids := c.request(central, batch)
	// The call is recorded against the household, and refused if it is
	// suspended (ADR-00058, ADR-00062).
	hctx := household.WithContext(ctx, household.Household{ID: batch[0].HouseholdID})
	answer, err := c.Classifier.ClassifyIngredients(hctx, req)
	if ctx.Err() != nil {
		return ctx.Err() // shutting down, not a failed judgement
	}
	if err != nil {
		if held, herr := c.held(ctx, batch[0].HouseholdID); held || herr != nil {
			return herr
		}
		rep.Failed += int64(len(batch))
		all := make([]int64, len(batch))
		for i, q := range batch {
			all[i] = q.ID
		}
		return errors.Join(fmt.Errorf("judge %d new ingredients: %w", len(batch), err), c.Catalog.FailCompletion(ctx, all...))
	}
	for i, q := range batch {
		out, err := c.settle(ctx, q, req.Items[i], req.Aisles, ids, answer)
		if err != nil {
			return err
		}
		switch out {
		case catalog.OutcomeAdded:
			rep.Added++
		case catalog.OutcomeMerged:
			rep.Merged++
		case catalog.OutcomeWaiting:
			rep.Waiting++
		case catalog.OutcomeSkipped:
		case "":
			rep.Failed++
		}
	}
	return nil
}

// held reports whether the household was suspended, or the provider removed,
// while its call was made. The call was then refused, which is no failure of
// its ingredients: they stay queued.
func (c *Completer) held(ctx context.Context, householdID int64) (bool, error) {
	if !c.Available(ctx) {
		return true, nil
	}
	off, err := c.Suspensions.IsSuspended(ctx, householdID)
	if err != nil {
		return false, fmt.Errorf("read whether household %d is suspended: %w", householdID, err)
	}
	return off, nil
}

// settle applies one judgement. An unusable one is counted against the
// ingredient and logged, and has no outcome.
func (c *Completer) settle(ctx context.Context, q catalog.Queued, it Item, aisles []string, central map[string]int64, a Answer) (catalog.Outcome, error) {
	j, err := judgementOf(a, q.Name)
	if err == nil {
		var g catalog.Guess
		var density *float64
		if g, density, err = j.guess(it, aisles, central); err == nil {
			return c.Catalog.CompleteIngredient(household.WithoutHousehold(ctx), q, g, density)
		}
	}
	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	log.WarnContext(ctx, "ingredient completion answer refused", "ingredient_id", q.ID, "attempt", q.Attempts+1, "error", err.Error())
	return "", c.Catalog.FailCompletion(ctx, q.ID)
}

// request builds the question, and the ids behind the ingredient names it
// lists.
func (c *Completer) request(central []catalog.Ingredient, batch []catalog.Queued) (Request, map[string]int64) {
	ids := make(map[string]int64, len(central))
	req := Request{Aisles: Aisles(central)}
	for _, in := range central {
		ids[in.Name] = in.ID
		req.Existing = append(req.Existing, in.Name)
	}
	for _, q := range batch {
		req.Items = append(req.Items, Item{Name: q.Name, Foods: Shortlist(q.Name, c.Foods, ShortlistSize)})
	}
	return req, ids
}

// Aisles returns the aisles the central ingredients are filed under, sorted.
func Aisles(central []catalog.Ingredient) []string {
	var out []string
	for _, in := range central {
		if in.Aisle != catalog.Uncategorised {
			out = append(out, in.Aisle)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
