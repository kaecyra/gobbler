package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/complete"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/maintenance"
)

// judging answers every question with a sure new grocery item in produce.
type judging struct{}

func (judging) ClassifyIngredients(_ context.Context, req complete.Request) (complete.Answer, error) {
	var a complete.Answer
	for _, it := range req.Items {
		a.Ingredients = append(a.Ingredients, complete.Judgement{Name: it.Name, Aisle: "produce", AisleSure: true, Food: complete.None, FoodSure: true,
			SameAs: complete.None, SameAsSure: true, PlainGrocery: true, PlainGrocerySure: true})
	}
	return a, nil
}

type noneSuspended struct{}

func (noneSuspended) IsSuspended(context.Context, int64) (bool, error) { return false, nil }

// ADR-00064: queueing an ingredient starts the task at once, without waiting
// for the hourly run.
func TestAQueuedIngredientStartsTheCompletionTask(t *testing.T) {
	d := migratedTestDB(t)
	bg := context.Background()
	cat := catalog.New(d)
	c := &complete.Completer{Catalog: cat, Classifier: judging{}, Suspensions: noneSuspended{}, Available: func(context.Context) bool { return true }}
	task, err := completionTask(c)
	if err != nil {
		t.Fatal(err)
	}
	r, err := maintenance.NewRunner(maintenance.NewStore(d), []maintenance.Task{task}, maintenance.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	r.Start(bg)
	defer r.Stop()
	// The run at start-up finds nothing; after it only the hook can start one.
	if run, err := r.RunWait(bg, complete.TaskName); err != nil || run.Outcome != maintenance.OutcomeOK {
		t.Fatalf("first run = %+v, %v", run, err)
	}

	h, err := household.New(d).Create(bg, "Home", "home@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.CreateIngredient(household.WithContext(bg, h), catalog.Ingredient{Name: "zz samphire", Aisle: catalog.Uncategorised}); err != nil {
		t.Fatal(err)
	}
	completeQueued(c, r, slog.New(slog.DiscardHandler))(bg)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		in, ok, err := cat.MatchIngredient(bg, "zz samphire")
		if err != nil {
			t.Fatal(err)
		}
		if ok && in.Central && in.Aisle == "produce" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(errors.New("the queued ingredient was not completed"))
		}
	}
}
