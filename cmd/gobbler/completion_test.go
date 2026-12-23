package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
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

// blocking is an LLM that answers only when released.
type blocking struct {
	once           *sync.Once
	asked, release chan struct{}
}

func (b blocking) ClassifyIngredients(context.Context, complete.Request) (complete.Answer, error) {
	b.once.Do(func() { close(b.asked) })
	<-b.release
	return complete.Answer{}, errors.New("overloaded")
}

// ADR-00064 obligation 1: what saved the ingredient neither waits for the call
// nor sees it fail, and the catalog can be written while it is made.
func TestSavingDoesNotWaitForTheCall(t *testing.T) {
	d := migratedTestDB(t)
	bg := context.Background()
	cat := catalog.New(d)
	llm := blocking{once: new(sync.Once), asked: make(chan struct{}), release: make(chan struct{})}
	c := &complete.Completer{Catalog: cat, Classifier: llm, Suspensions: noneSuspended{}, Available: func(context.Context) bool { return true }}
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
	if _, err := r.RunWait(bg, complete.TaskName); err != nil {
		t.Fatal(err)
	}
	h, err := household.New(d).Create(bg, "Home", "home@example.com")
	if err != nil {
		t.Fatal(err)
	}
	home := household.WithContext(bg, h)
	save := func(name string) {
		t.Helper()
		if _, err := cat.CreateIngredient(home, catalog.Ingredient{Name: name, Aisle: catalog.Uncategorised}); err != nil {
			t.Fatal(err)
		}
		completeQueued(c, r, slog.New(slog.DiscardHandler))(bg)
	}
	save("zz first")
	<-llm.asked
	save("zz second") // the first call is still being made
	close(llm.release)
	if _, ok, err := cat.MatchIngredient(home, "zz second"); err != nil || !ok {
		t.Errorf("the ingredient saved during the call: %v, %v", ok, err)
	}
}
