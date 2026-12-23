package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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

// failing is an LLM that is down.
type failing struct{}

func (failing) ClassifyIngredients(context.Context, complete.Request) (complete.Answer, error) {
	return complete.Answer{}, errors.New("overloaded")
}

// A new ingredient does not retry the ones that failed before it, so a short
// outage does not use up their attempts. The next scheduled run, or Run now,
// does retry them.
func TestANewIngredientDoesNotRetryTheFailedOnes(t *testing.T) {
	d := migratedTestDB(t)
	bg := context.Background()
	cat := catalog.New(d)
	c := &complete.Completer{Catalog: cat, Classifier: failing{}, Suspensions: noneSuspended{}, Available: func(context.Context) bool { return true }, Log: slog.New(slog.DiscardHandler)}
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
	attempts := func() []int64 {
		t.Helper()
		queued, err := cat.QueuedIngredients(bg)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]int64, len(queued))
		for i, q := range queued {
			out[i] = q.Attempts
		}
		return out
	}
	var want []int64
	for _, name := range []string{"zz first", "zz second", "zz third"} {
		if _, err := cat.CreateIngredient(household.WithContext(bg, h), catalog.Ingredient{Name: name, Aisle: catalog.Uncategorised}); err != nil {
			t.Fatal(err)
		}
		completeQueued(c, r, slog.New(slog.DiscardHandler))(bg)
		want = append(want, 1)
		for deadline := time.Now().Add(10 * time.Second); slices.Contains(attempts(), 0); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%q was not tried", name)
			}
		}
		if got := attempts(); !slices.Equal(got, want) {
			t.Fatalf("after %q, attempts = %v, want %v", name, got, want)
		}
	}
	if _, err := r.RunWait(bg, complete.TaskName); err != nil {
		t.Fatal(err)
	}
	if got := attempts(); !slices.Equal(got, []int64{2, 2, 2}) {
		t.Errorf("after a full run, attempts = %v, want every one retried", got)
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
