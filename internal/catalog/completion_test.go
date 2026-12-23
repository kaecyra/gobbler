package catalog

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/household"
)

// sureNew is the judgement of a plain grocery item nothing is in doubt about.
func sureNew(aisle string, food int64) Guess {
	return Guess{Aisle: aisle, AisleSure: true, FoodID: food, FoodSure: true, SameSure: true, Plain: true, PlainSure: true}
}

// arrive creates an unreviewed ingredient in ctx's household and returns it as
// the queue holds it.
func arrive(ctx context.Context, t *testing.T, s *Store, name string) Queued {
	t.Helper()
	in := mustIngredientIn(ctx, t, s, Ingredient{Name: name, Aisle: Uncategorised})
	queued, err := s.QueuedIngredients(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range queued {
		if q.ID == in.ID {
			return q
		}
	}
	t.Fatalf("%q was not queued: %+v", name, queued)
	return Queued{}
}

func centralNamed(t *testing.T, s *Store, name string) Ingredient {
	t.Helper()
	in, ok, err := s.MatchIngredient(context.Background(), name)
	if err != nil || !ok || !in.Central {
		t.Fatalf("central %q = %+v, %v, %v", name, in, ok, err)
	}
	return in
}

func TestOnlyANewHouseholdIngredientIsQueued(t *testing.T) {
	s, _, alpha, _ := twoHouseholds(t)
	arrive(alpha, t, s, "zz new")
	mustIngredientIn(alpha, t, s, Ingredient{Name: "zz reviewed", Aisle: "x", Reviewed: true})
	mustIngredient(t, s, Ingredient{Name: "zz central", Aisle: "x"})
	if q, err := s.QueuedIngredients(context.Background()); err != nil || len(q) != 1 {
		t.Errorf("queued = %+v, %v, want only the new one", q, err)
	}
}

func TestCompletionOutcomes(t *testing.T) {
	density := 1.2
	unsure := func(change func(*Guess)) Guess {
		g := sureNew("produce", 0)
		change(&g)
		return g
	}
	cases := map[string]struct {
		guess Guess
		want  Outcome
	}{
		"new with a food":       {sureNew("produce", 777), OutcomeAdded},
		"new, sure of no food":  {sureNew("produce", 0), OutcomeAdded},
		"unsure of the aisle":   {unsure(func(g *Guess) { g.AisleSure = false }), OutcomeWaiting},
		"no aisle fits":         {unsure(func(g *Guess) { g.Aisle = "" }), OutcomeWaiting},
		"unsure of the food":    {unsure(func(g *Guess) { g.FoodSure = false }), OutcomeWaiting},
		"sure only of the food": {Guess{Aisle: "produce", FoodID: 777, FoodSure: true}, OutcomeWaiting},
		"maybe a known one":     {unsure(func(g *Guess) { g.SameSure = false }), OutcomeWaiting},
		"not a plain grocery":   {unsure(func(g *Guess) { g.Plain = false }), OutcomeWaiting},
		"unsure that it is one": {unsure(func(g *Guess) { g.PlainSure = false }), OutcomeWaiting},
		"never judged at all":   {Guess{}, OutcomeWaiting},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, _, alpha, beta := twoHouseholds(t)
			q := arrive(alpha, t, s, "zz thing")
			var d *float64
			if c.guess.FoodID != 0 {
				d = &density
			}
			out, err := s.CompleteIngredient(context.Background(), q, c.guess, d)
			if err != nil || out != c.want {
				t.Fatalf("= %q, %v, want %q", out, err, c.want)
			}
			got, err := s.GetIngredient(alpha, q.ID)
			if err != nil {
				t.Fatal(err)
			}
			if c.guess.Aisle != "" && got.Aisle != c.guess.Aisle {
				t.Errorf("aisle = %q, want the guess %q", got.Aisle, c.guess.Aisle)
			}
			waiting, err := s.CountWaitingIngredients(context.Background(), false)
			if err != nil {
				t.Fatal(err)
			}
			_, shared, _ := s.MatchIngredient(beta, "zz thing")
			added := c.want == OutcomeAdded
			if got.Central != added || shared != added || (waiting == 1) == added {
				t.Errorf("central %v, seen by another household %v, waiting %d; want added = %v", got.Central, shared, waiting, added)
			}
			if !added && (got.DensityGPerML != nil || got.USDAID != nil) {
				t.Errorf("while it waits it has food %+v, want none", got)
			}
			if added && c.guess.FoodID != 0 && (got.DensityGPerML == nil || *got.DensityGPerML != density || got.USDAID == nil || *got.USDAID != c.guess.FoodID) {
				t.Errorf("food = %+v, want the food's id and its density", got)
			}
		})
	}
}

// Obligation 3: a food whose id another ingredient has gives its density and no
// id, whichever way the new ingredient is settled, and the id stays put.
func TestAFoodAlreadyLinkedGivesOnlyItsDensity(t *testing.T) {
	ctx := context.Background()
	unsure := Guess{Aisle: "spices", FoodID: 777, SameSure: true}
	for name, settle := range map[string]func(s *Store, q Queued) error{
		"an automatic add": func(s *Store, q Queued) error {
			_, err := s.CompleteIngredient(ctx, q, sureNew("spices", 777), f64(0.46))
			return err
		},
		"Add to catalog": func(s *Store, q Queued) error {
			_, err := s.CompleteIngredient(ctx, q, unsure, f64(0.46))
			return errors.Join(err, s.AddWaitingIngredient(ctx, q.ID, "spices", 777, f64(0.46)))
		},
		"Keep private": func(s *Store, q Queued) error {
			_, err := s.CompleteIngredient(ctx, q, unsure, f64(0.46))
			return errors.Join(err, s.KeepPrivate(ctx, q.ID, "spices", 777, f64(0.46)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, alpha, _ := twoHouseholds(t)
			paprika := Ingredient{Name: "zz paprika", Aisle: "spices", USDAID: i64(777), Reviewed: true}
			owner := mustIngredient(t, s, paprika)
			// The household has its own holder of the id as well.
			paprika.Name = "zz my paprika"
			own := mustIngredientIn(alpha, t, s, paprika)
			q := arrive(alpha, t, s, "zz smoked paprika")
			if err := settle(s, q); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetIngredient(alpha, q.ID)
			if err != nil || got.USDAID != nil || got.DensityGPerML == nil || *got.DensityGPerML != 0.46 {
				t.Errorf("= %+v, %v, want the density and no id", got, err)
			}
			for _, id := range []int64{owner.ID, own.ID} {
				if in, _ := s.GetIngredient(alpha, id); in.USDAID == nil || *in.USDAID != 777 {
					t.Errorf("%q lost its id", in.Name)
				}
			}
		})
	}
}

// The name became central after it was queued: it cannot be added as judged, so
// a person decides.
func TestANameTakenMeanwhileWaits(t *testing.T) {
	s, d, alpha, _ := twoHouseholds(t)
	q := arrive(alpha, t, s, "zz relish")
	if _, err := d.Exec(`INSERT INTO ingredients (name, aisle, reviewed) VALUES ('zz relish', 'condiments', 1)`); err != nil {
		t.Fatal(err)
	}
	out, err := s.CompleteIngredient(context.Background(), q, sureNew("produce", 0), nil)
	if err != nil || out != OutcomeWaiting {
		t.Fatalf("= %q, %v, want waiting", out, err)
	}
	if changes, _ := s.IngredientChanges(context.Background(), 10); len(changes) != 0 {
		t.Errorf("the refused addition was recorded: %+v", changes)
	}
}

// Completion never touches what a person set (ADR-00064).
func TestAnIngredientEditedWhileQueuedIsLeftAlone(t *testing.T) {
	s, _, alpha, _ := twoHouseholds(t)
	q := arrive(alpha, t, s, "zz mine")
	in, err := s.GetIngredient(alpha, q.ID)
	if err != nil {
		t.Fatal(err)
	}
	in.Aisle, in.Reviewed = "zz cellar", true
	if err := s.UpdateIngredient(alpha, in); err != nil {
		t.Fatal(err)
	}
	out, err := s.CompleteIngredient(context.Background(), q, sureNew("produce", 777), f64(1))
	if err != nil || out != OutcomeSkipped {
		t.Fatalf("= %q, %v, want skipped", out, err)
	}
	if got, _ := s.GetIngredient(alpha, q.ID); got.Aisle != "zz cellar" || got.DensityGPerML != nil || got.Central {
		t.Errorf("= %+v, want it as the person made it", got)
	}
}

// The densities task fills a queued ingredient too; that is no person, so it
// stays queued, and what it filled is kept.
func TestAFilledDensityKeepsItQueued(t *testing.T) {
	s, _, alpha, _ := twoHouseholds(t)
	q := arrive(alpha, t, s, "zz honey")
	in, _ := s.GetIngredient(alpha, q.ID)
	in.DensityGPerML = f64(1.42)
	if err := s.UpdateIngredient(alpha, in); err != nil {
		t.Fatal(err)
	}
	if out, err := s.CompleteIngredient(context.Background(), q, sureNew("baking", 777), f64(9)); err != nil || out != OutcomeAdded {
		t.Fatalf("= %q, %v, want added", out, err)
	}
	if got := centralNamed(t, s, "zz honey"); *got.DensityGPerML != 1.42 {
		t.Errorf("density = %v, want the one already there", *got.DensityGPerML)
	}
}

func TestTheThirdFailureHandsItToTheOperator(t *testing.T) {
	s, _, alpha, _ := twoHouseholds(t)
	q := arrive(alpha, t, s, "zz hard")
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		if n, _ := s.CountWaitingIngredients(ctx, false); n != 0 {
			t.Fatalf("it waits after %d failures", i-1)
		}
		if n, _ := s.CountWaitingIngredients(ctx, true); n != 1 {
			t.Fatal("a queued one is not counted when nothing judges it")
		}
		if err := s.FailCompletion(ctx, q.ID); err != nil {
			t.Fatal(err)
		}
	}
	w, err := s.WaitingIngredients(ctx, false)
	if err != nil || len(w) != 1 || w[0].Guess != (Guess{}) {
		t.Errorf("waiting = %+v, %v, want it with nothing filled in", w, err)
	}
	if left, _ := s.QueuedIngredients(ctx); len(left) != 0 {
		t.Errorf("still queued: %+v", left)
	}
}

func TestASureDuplicateIsMergedAndTheMergeUndone(t *testing.T) {
	s, d, alpha, beta := twoHouseholds(t)
	refTable(t, d, "zz_lines")
	s.OnIngredientMerge(repoint("zz_lines"))
	var restored []int64
	s.OnUndoableMerge(LineKeeper{
		Record: func(context.Context, *sql.Tx, int64, int64) error { return nil },
		Restore: func(_ context.Context, _ *sql.Tx, _, from, to int64) error {
			restored = []int64{from, to}
			return nil
		},
	})
	ctx := context.Background()
	pepper := centralNamed(t, s, "black pepper")
	q := arrive(alpha, t, s, "zz cracked pepper")
	g := sureNew("spices & seasonings", 0)
	g.SameAs = pepper.ID
	if out, err := s.CompleteIngredient(ctx, q, g, nil); err != nil || out != OutcomeMerged {
		t.Fatalf("= %q, %v, want merged", out, err)
	}
	if in, ok, _ := s.MatchIngredient(alpha, "zz cracked pepper"); !ok || in.ID != pepper.ID || in.Aisle != pepper.Aisle {
		t.Errorf("the name finds %+v, want black pepper unchanged", in)
	}
	if _, ok, _ := s.MatchIngredient(beta, "zz cracked pepper"); ok {
		t.Error("another household sees the merged name")
	}
	changes, err := s.IngredientChanges(ctx, 10)
	if err != nil || len(changes) != 1 || changes[0].Merged != "zz cracked pepper" || changes[0].Ingredient.ID != pepper.ID {
		t.Fatalf("changes = %+v, %v", changes, err)
	}

	if err := s.UndoMerge(ctx, changes[0].ID); err != nil {
		t.Fatal(err)
	}
	back, ok, _ := s.MatchIngredient(alpha, "zz cracked pepper")
	if !ok || back.Central || back.Aisle != "spices & seasonings" {
		t.Fatalf("after undo the name finds %+v, want its own entry in the guessed aisle", back)
	}
	if len(restored) != 2 || restored[0] != pepper.ID || restored[1] != back.ID {
		t.Errorf("lines restored %v, want from %d to %d", restored, pepper.ID, back.ID)
	}
	// It waits for a person and is never judged again.
	if left, _ := s.QueuedIngredients(ctx); len(left) != 0 {
		t.Errorf("queued again: %+v", left)
	}
	if w, _ := s.WaitingIngredients(ctx, false); len(w) != 1 || w[0].Guess.SameAs != pepper.ID {
		t.Errorf("waiting = %+v, want it asking about black pepper", w)
	}
	if err := s.UndoMerge(ctx, changes[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("undoing twice = %v, want ErrNotFound", err)
	}

	// Nor is it merged into another household's automatic addition of its name.
	dup := arrive(beta, t, s, "zz cracked pepper")
	if out, err := s.CompleteIngredient(ctx, dup, sureNew("spices & seasonings", 0), nil); err != nil || out != OutcomeAdded {
		t.Fatalf("beta's own = %q, %v, want added", out, err)
	}
	if in, _, _ := s.MatchIngredient(alpha, "zz cracked pepper"); in.ID != back.ID || in.Central {
		t.Errorf("after another household's was added alpha reads %+v, want its restored one", in)
	}
}

// Undo brings back the aliases too, and they leave the surviving ingredient.
func TestUndoRestoresTheAliases(t *testing.T) {
	s, _, alpha, _ := twoHouseholds(t)
	ctx := context.Background()
	pepper := centralNamed(t, s, "black pepper")
	mustIngredientIn(alpha, t, s, Ingredient{Name: "zz cracked pepper", Aisle: Uncategorised, Aliases: []string{"zz pepper bits"}})
	queued, _ := s.QueuedIngredients(ctx)
	if out, err := s.CompleteIngredient(ctx, queued[0], Guess{SameAs: pepper.ID, SameSure: true}, nil); err != nil || out != OutcomeMerged {
		t.Fatalf("= %q, %v", out, err)
	}
	for _, term := range []string{"zz cracked pepper", "zz pepper bits"} {
		if in, _, _ := s.MatchIngredient(alpha, term); in.ID != pepper.ID {
			t.Fatalf("after the merge %q finds %+v", term, in)
		}
	}
	changes, err := s.IngredientChanges(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UndoMerge(ctx, changes[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"zz cracked pepper", "zz pepper bits"} {
		if in, ok, _ := s.MatchIngredient(alpha, term); !ok || in.Name != "zz cracked pepper" || in.Central {
			t.Errorf("after undo %q finds %+v, want the restored ingredient", term, in)
		}
	}
	if left, _ := s.GetIngredient(alpha, pepper.ID); contains(left.Aliases, "zz cracked pepper") || contains(left.Aliases, "zz pepper bits") {
		t.Errorf("black pepper still answers to %v", left.Aliases)
	}
}

// Deleting a household takes its queue and the record of its merges with it.
func TestDeletingAHouseholdRemovesItsCompletions(t *testing.T) {
	s, d, alpha, _ := twoHouseholds(t)
	g := sureNew("spices & seasonings", 0)
	g.SameAs = centralNamed(t, s, "black pepper").ID
	if out, err := s.CompleteIngredient(context.Background(), arrive(alpha, t, s, "zz cracked pepper"), g, nil); err != nil || out != OutcomeMerged {
		t.Fatalf("= %q, %v", out, err)
	}
	arrive(alpha, t, s, "zz queued")
	h, _ := household.FromContext(alpha)
	if _, err := d.Exec(`DELETE FROM households WHERE id = ?`, h.ID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"ingredient_changes", "ingredient_completions"} {
		if n := count(t, d, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("%s holds %d rows of a deleted household", table, n)
		}
	}
}

// Keep it separate rejects the match and nothing else: the ingredient waits with
// its aisle and food, even when neither was in doubt.
func TestKeepSeparateAsksForTheRest(t *testing.T) {
	s, _, alpha, _ := twoHouseholds(t)
	ctx := context.Background()
	q := arrive(alpha, t, s, "zz tamari")
	g := sureNew("condiments & sauces", 777)
	g.SameAs, g.SameSure = centralNamed(t, s, "soy sauce").ID, false
	if _, err := s.CompleteIngredient(ctx, q, g, f64(1.2)); err != nil {
		t.Fatal(err)
	}
	if err := s.KeepSeparate(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	w, _ := s.WaitingIngredients(ctx, false)
	if len(w) != 1 || w[0].Guess.SameAs != 0 || w[0].Guess.Aisle != "condiments & sauces" || w[0].Guess.FoodID != 777 {
		t.Errorf("waiting = %+v, want it without the question, its aisle and food kept", w)
	}
}

// Keep private ends the wait for good (ADR-00064 obligation 13).
func TestKeepPrivateLeavesItToItsHousehold(t *testing.T) {
	s, _, alpha, beta := twoHouseholds(t)
	ctx := context.Background()
	q := arrive(alpha, t, s, "zz rosa's sauce")
	if _, err := s.CompleteIngredient(ctx, q, Guess{Aisle: "condiments & sauces", FoodID: 777, SameSure: true, PlainSure: true}, f64(1.1)); err != nil {
		t.Fatal(err)
	}
	if err := s.KeepPrivate(ctx, q.ID, "zz family recipes", 777, f64(1.1)); err != nil {
		t.Fatal(err)
	}
	in, ok, err := s.MatchIngredient(alpha, "zz rosa's sauce")
	if err != nil || !ok || in.ID != q.ID || in.Central || in.Aisle != "zz family recipes" ||
		in.DensityGPerML == nil || *in.DensityGPerML != 1.1 || in.USDAID == nil || *in.USDAID != 777 {
		t.Errorf("its household reads %+v, %v, %v, want the aisle and food on the page", in, ok, err)
	}
	if _, ok, _ := s.MatchIngredient(beta, "zz rosa's sauce"); ok {
		t.Error("another household sees it")
	}
	if n, _ := s.CountWaitingIngredients(ctx, true); n != 0 {
		t.Errorf("%d still counted", n)
	}
	if err := s.UpdateIngredient(alpha, in); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.QueuedIngredients(ctx); len(left) != 0 {
		t.Errorf("queued again: %+v", left)
	}
	if err := s.KeepPrivate(ctx, q.ID, "", 0, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("keeping it private twice = %v, want ErrNotFound", err)
	}
	// Another household's sure addition of the same name leaves it be.
	dup := arrive(beta, t, s, "zz rosa's sauce")
	if out, err := s.CompleteIngredient(ctx, dup, sureNew("baking", 0), nil); err != nil || out != OutcomeAdded {
		t.Fatalf("= %q, %v", out, err)
	}
	if again, _, _ := s.MatchIngredient(alpha, "zz rosa's sauce"); again.ID != q.ID {
		t.Errorf("its household now reads %+v", again)
	}
}

// Obligation 11: an automatic add merges only duplicates no person has touched.
// The operator, who sees the count, merges every one.
func TestAnAutomaticAddLeavesDuplicatesAPersonTouched(t *testing.T) {
	ctx := context.Background()
	for name, auto := range map[string]bool{"automatic": true, "the operator's": false} {
		t.Run(name, func(t *testing.T) {
			s, d, alpha, beta := twoHouseholds(t)
			gamma := householdCtx(t, d, "gamma")
			q := arrive(alpha, t, s, "zz sumac")
			untouched := arrive(beta, t, s, "zz sumac")
			edited := mustIngredientIn(gamma, t, s, Ingredient{Name: "zz sumac", Aisle: "zz rack", DensityGPerML: f64(0.7), Reviewed: true})
			if auto {
				if out, err := s.CompleteIngredient(ctx, q, sureNew("spices & seasonings", 0), nil); err != nil || out != OutcomeAdded {
					t.Fatalf("= %q, %v", out, err)
				}
			} else {
				if _, err := s.CompleteIngredient(ctx, q, Guess{}, nil); err != nil {
					t.Fatal(err)
				}
				if w, _ := s.WaitingIngredients(ctx, false); len(w) != 1 || w[0].Duplicates != 2 {
					t.Errorf("waiting = %+v, want the operator told of 2 duplicates", w)
				}
				if err := s.AddWaitingIngredient(ctx, q.ID, "spices & seasonings", 0, nil); err != nil {
					t.Fatal(err)
				}
			}
			if in, _, _ := s.MatchIngredient(beta, "zz sumac"); in.ID != q.ID {
				t.Errorf("the untouched duplicate %d is still there: %+v", untouched.ID, in)
			}
			in, _, _ := s.MatchIngredient(gamma, "zz sumac")
			if auto && (in.ID != edited.ID || in.Central || in.Aisle != "zz rack" || in.DensityGPerML == nil || *in.DensityGPerML != 0.7) {
				t.Errorf("the edited duplicate = %+v, want it unchanged", in)
			}
			if !auto && (in.ID != q.ID || in.Aisle != "zz rack") {
				t.Errorf("the edited duplicate = %+v, want the central entry in its own aisle", in)
			}
		})
	}
}

// An operator's decision reaches only what is unfinished, and merges only into
// the central catalog.
func TestTheOperatorReachesOnlyUnfinishedIngredients(t *testing.T) {
	s, _, alpha, _ := twoHouseholds(t)
	ctx := context.Background()
	private := mustIngredientIn(alpha, t, s, Ingredient{Name: "zz private", Aisle: "x", Reviewed: true})
	onion := centralNamed(t, s, "onion")
	for name, err := range map[string]error{
		"add":      s.AddWaitingIngredient(ctx, private.ID, "x", 0, nil),
		"merge":    s.MergeWaitingIngredient(ctx, private.ID, onion.ID),
		"separate": s.KeepSeparate(ctx, private.ID),
		"private":  s.KeepPrivate(ctx, private.ID, "", 0, nil),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s = %v, want ErrNotFound", name, err)
		}
	}
	q := arrive(alpha, t, s, "zz new")
	if err := s.MergeWaitingIngredient(ctx, q.ID, private.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("merging into a household's entry = %v, want ErrNotFound", err)
	}
	if err := s.AddWaitingIngredient(ctx, q.ID, " ", 0, nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("adding with no aisle = %v, want ErrInvalid", err)
	}
}

// The household that had edited an ingredient keeps its aisle when the operator
// files it elsewhere.
func TestAddingKeepsTheHouseholdsOwnAisle(t *testing.T) {
	s, _, alpha, beta := twoHouseholds(t)
	ctx := context.Background()
	q := arrive(alpha, t, s, "zz sauce")
	if _, err := s.CompleteIngredient(ctx, q, Guess{}, nil); err != nil {
		t.Fatal(err)
	}
	in, _ := s.GetIngredient(alpha, q.ID)
	in.Aisle, in.Reviewed = "zz cellar", true
	if err := s.UpdateIngredient(alpha, in); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWaitingIngredient(ctx, q.ID, "condiments", 0, nil); err != nil {
		t.Fatal(err)
	}
	for want, c := range map[string]context.Context{"zz cellar": alpha, "condiments": beta} {
		if got, err := s.GetIngredient(c, q.ID); err != nil || got.Aisle != want {
			t.Errorf("aisle = %q, %v, want %q", got.Aisle, err, want)
		}
	}
}

// ADR-00064 obligation 2: what migration 51 does with each kind of household
// ingredient it finds.
func TestTheMigrationSortsTodaysIngredients(t *testing.T) {
	d := newTestDB(t)
	alpha := householdCtx(t, d, "alpha")
	s := New(d)
	up, down := migrationSQL(t, "00051_ingredient-completion.sql")
	exec := func(q string) {
		t.Helper()
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]int64{}
	var suggested []int64
	for name, c := range map[string]struct {
		in        Ingredient
		suggested bool
	}{
		"zz untouched":          {in: Ingredient{Aisle: Uncategorised}},
		"zz given an aisle":     {in: Ingredient{Aisle: "zz cellar"}},
		"zz given an alias":     {in: Ingredient{Aisle: Uncategorised, Aliases: []string{"zz other name"}}},
		"zz suggested":          {in: Ingredient{Aisle: Uncategorised}, suggested: true},
		"zz reviewed suggested": {in: Ingredient{Aisle: "x", Reviewed: true}, suggested: true},
		"zz reviewed":           {in: Ingredient{Aisle: "x", Reviewed: true}},
	} {
		c.in.Name = name
		ids[name] = mustIngredientIn(alpha, t, s, c.in).ID
		if c.suggested {
			suggested = append(suggested, ids[name])
		}
	}
	// Back to the schema before it, with the suggestions made there.
	exec(down)
	for _, id := range suggested {
		if _, err := d.Exec(`UPDATE ingredients SET suggested_at = '2026-12-01T00:00:00Z' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	exec(up)

	ctx := context.Background()
	state := func(name string) string {
		c, err := s.q.GetCompletion(ctx, ids[name])
		if errors.Is(err, sql.ErrNoRows) {
			return "left alone"
		}
		if err != nil {
			t.Fatal(err)
		}
		return c.State
	}
	for name, want := range map[string]string{
		"zz untouched": "queued", "zz given an aisle": "left alone", "zz given an alias": "left alone",
		"zz suggested": "waiting", "zz reviewed suggested": "waiting", "zz reviewed": "left alone",
	} {
		if got := state(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if in, _ := s.GetIngredient(alpha, ids["zz given an aisle"]); in.Aisle != "zz cellar" || in.Central || !in.Reviewed {
		t.Errorf("the edited one = %+v, want it as the person made it and counted as edited", in)
	}
	exec(down)
	if n := count(t, d, `SELECT count(*) FROM ingredients WHERE suggested_at IS NOT NULL`); n != 2 {
		t.Errorf("rolling back kept %d suggestions, want 2", n)
	}
	exec(up)
}

// migrationSQL returns the up and down halves of an embedded migration.
func migrationSQL(t *testing.T, name string) (up, down string) {
	t.Helper()
	raw, err := readMigration(name)
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(raw, "-- +goose Down")
	if !ok {
		t.Fatalf("%s has no down half", name)
	}
	return up, down
}
