package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/ingest"
	"github.com/kaecyra/gobbler/internal/llm/router"
	"github.com/kaecyra/gobbler/internal/maintenance"
	"github.com/kaecyra/gobbler/internal/shopping"
	"github.com/kaecyra/gobbler/internal/store"
)

// completionEvery is how often ingredients left on the queue, such as after a
// failed call, are tried again. A new one does not wait for it: completeQueued
// starts the task when it is queued.
const completionEvery = time.Hour

// newCompleter builds what finishes new ingredients (ADR-00064), over a catalog
// store that carries the merge hooks of the stores that reference ingredients.
func newCompleter(d *sql.DB, llm *router.Router, log *slog.Logger) (*complete.Completer, error) {
	foods, err := usda.ShippedFoods()
	if err != nil {
		return nil, fmt.Errorf("read the shipped FoodData Central extract: %w", err)
	}
	cat, rec, hs := catalog.New(d), store.New(d), household.New(d)
	rec.RegisterMergeHooks(cat)
	shopping.New(d, rec, cat).RegisterMergeHooks(cat)
	return &complete.Completer{
		Catalog: cat, Classifier: router.RefuseSuspendedClassifier(llm, hs), Suspensions: hs,
		Available: func(ctx context.Context) bool { return llm.Available(ctx, ingest.TaskText) },
		Foods:     foods, Log: log,
	}, nil
}

// completionTask judges the queued ingredients.
func completionTask(c *complete.Completer) (maintenance.Task, error) {
	every, err := maintenance.Every(completionEvery)
	if err != nil {
		return maintenance.Task{}, err
	}
	return maintenance.Task{
		Name: complete.TaskName, Label: "New ingredients", Schedule: every,
		Run: func(ctx context.Context) (maintenance.Result, error) {
			rep, err := c.Run(ctx)
			if err != nil {
				return maintenance.Result{}, err
			}
			if rep.Off {
				return maintenance.Result{Summary: "The text task has no LLM provider, so nothing was judged."}, nil
			}
			return maintenance.Result{
				Summary: fmt.Sprintf("Added %d, merged %d, left %d for the operator, %d unusable answers.", rep.Added, rep.Merged, rep.Waiting, rep.Failed),
				Counts:  map[string]int64{"added": rep.Added, "merged": rep.Merged, "waiting": rep.Waiting, "failed": rep.Failed},
			}, nil
		},
	}, nil
}

// completeQueued returns the hook that starts the completion task when a
// request has queued an ingredient (web.Deps.CompleteIngredients). That run
// leaves ingredients that failed before to the hourly one. A failure to start is
// logged and leaves the ingredient to the hourly run.
func completeQueued(c *complete.Completer, r *maintenance.Runner, log *slog.Logger) func(ctx context.Context) {
	return func(ctx context.Context) {
		due, err := c.Due(ctx)
		if err == nil && due {
			c.SkipFailedOnce()
			err = r.RunNow(complete.TaskName)
		}
		if err != nil {
			log.WarnContext(ctx, "start completing new ingredients; the hourly run will", "error", err.Error())
		}
	}
}
