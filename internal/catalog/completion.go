package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog/catalogdb"
	"github.com/kaecyra/gobbler/internal/household"
)

// completionAttempts is how many failed judgements an ingredient gets before
// it waits for the operator (ADR-00064).
const completionAttempts = 3

// Guess is what the LLM made of a new ingredient (ADR-00064). Each judgement
// carries whether the model was sure of it. It holds no density: that is the
// extract's own for the food.
type Guess struct {
	// Aisle is empty when no aisle fits.
	Aisle     string `json:"aisle,omitempty"`
	AisleSure bool   `json:"aisle_sure,omitempty"`
	// FoodID is the FoodData Central food it is, 0 for none.
	FoodID   int64 `json:"food_id,omitempty"`
	FoodSure bool  `json:"food_sure,omitempty"`
	// SameAs is the central ingredient it is another name for, 0 for none.
	SameAs   int64 `json:"same_as,omitempty"`
	SameSure bool  `json:"same_sure,omitempty"`
	// Plain is whether it is a plain grocery item, as opposed to a personal or
	// brand-like name or something that is not a food.
	Plain     bool `json:"plain,omitempty"`
	PlainSure bool `json:"plain_sure,omitempty"`
}

// isKnown reports a sure duplicate, isNew a sure new grocery item. Neither
// means a person decides.
func (g Guess) isKnown() bool { return g.SameAs != 0 && g.SameSure }

func (g Guess) isNew() bool {
	return g.SameAs == 0 && g.SameSure && g.Plain && g.PlainSure && g.Aisle != "" && g.AisleSure && g.FoodSure
}

// Queued is an ingredient waiting to be judged.
type Queued struct {
	ID          int64
	HouseholdID int64
	Name        string
	// Attempts is how many judgements have failed so far.
	Attempts int64
}

// Outcome is what CompleteIngredient did.
type Outcome string

// The outcomes. OutcomeSkipped is an ingredient that left the queue meanwhile:
// a person edited it, or it is gone.
const (
	OutcomeMerged  Outcome = "merged"
	OutcomeAdded   Outcome = "added"
	OutcomeWaiting Outcome = "waiting"
	OutcomeSkipped Outcome = "skipped"
)

// queueCompletion puts a new overlay ingredient on the queue, in the
// transaction that creates it.
func queueCompletion(ctx context.Context, q *catalogdb.Queries, id int64) error {
	if err := q.QueueIngredient(ctx, catalogdb.QueueIngredientParams{IngredientID: id, QueuedAt: stamp()}); err != nil {
		return fmt.Errorf("queue ingredient %d for completion: %w", id, err)
	}
	return nil
}

func stamp() string { return time.Now().UTC().Format(time.RFC3339) }

// QueuedIngredients returns every household's queued ingredients, a
// household's together.
func (s *Store) QueuedIngredients(ctx context.Context) ([]Queued, error) {
	rows, err := s.q.ListQueuedIngredients(ctx)
	if err != nil {
		return nil, fmt.Errorf("list ingredients queued for completion: %w", err)
	}
	out := make([]Queued, len(rows))
	for i, r := range rows {
		out[i] = Queued{ID: r.ID, HouseholdID: r.HouseholdID.Int64, Name: r.Name, Attempts: r.Attempts}
	}
	return out, nil
}

// FailCompletion counts a failed judgement of each queued ingredient; the
// third hands it to the operator with nothing filled in.
func (s *Store) FailCompletion(ctx context.Context, ids ...int64) error {
	return s.withTx(ctx, func(q *catalogdb.Queries, _ *sql.Tx) error {
		for _, id := range ids {
			if err := q.CountFailedCompletion(ctx, catalogdb.CountFailedCompletionParams{Allowed: completionAttempts, IngredientID: id}); err != nil {
				return fmt.Errorf("count failed completion of ingredient %d: %w", id, err)
			}
		}
		return nil
	})
}

// CompleteIngredient applies the judgement g to the queued ingredient qd:
// merges it, adds it to the central catalog, or leaves it for the operator with
// its guessed aisle and no more (ADR-00064). density is the extract's for g's
// food, nil without one. Only empty values are filled. An ingredient a person has edited
// since it was queued is left alone.
func (s *Store) CompleteIngredient(ctx context.Context, qd Queued, g Guess, density *float64) (Outcome, error) {
	out, err := s.complete(ctx, qd, g, density, g.isKnown() || g.isNew())
	if errors.Is(err, ErrConflict) {
		// The central catalog already answers to its name or an alias, so it
		// cannot be settled as judged: a person decides.
		return s.complete(ctx, qd, g, density, false)
	}
	return out, err
}

func (s *Store) complete(ctx context.Context, qd Queued, g Guess, density *float64, settle bool) (Outcome, error) {
	out := OutcomeSkipped
	err := s.withTx(ctx, func(q *catalogdb.Queries, tx *sql.Tx) error {
		c, err := q.GetCompletion(ctx, qd.ID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && c.State != "queued") {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the completion of ingredient %d: %w", qd.ID, err)
		}
		e, err := overlayEntry(ctx, q, qd.ID)
		if err != nil {
			return err
		}
		if e.Name != qd.Name {
			// Renamed since it was judged: the next run judges the new name.
			return nil
		}
		if e.Aisle == Uncategorised && g.Aisle != "" {
			e.Aisle = g.Aisle
		}
		if settle && g.isKnown() {
			out = OutcomeMerged
			return s.mergeKnown(ctx, q, tx, e, g)
		}
		if settle && !e.DensityGPerMl.Valid {
			// Only here: while it waits, the food and its density are on the
			// operator's page and Weight converts nothing (ADR-00005).
			e.DensityGPerMl = nullFloat(density)
		}
		if err := setFacts(ctx, q, e); err != nil {
			return err
		}
		if settle {
			out = OutcomeAdded
			if err := s.addCentral(ctx, q, tx, e, g.FoodID, true); err != nil {
				return err
			}
			_, err := q.AddIngredientChange(ctx, catalogdb.AddIngredientChangeParams{MadeAt: stamp(), Kind: string(OutcomeAdded), IngredientID: e.ID})
			if err != nil {
				return fmt.Errorf("record that ingredient %d was added: %w", e.ID, err)
			}
			return nil
		}
		out = OutcomeWaiting
		return setWaiting(ctx, q, e.ID, g)
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

func setFacts(ctx context.Context, q *catalogdb.Queries, e catalogdb.Ingredient) error {
	err := q.SetIngredientFacts(ctx, catalogdb.SetIngredientFactsParams{Aisle: e.Aisle, DensityGPerMl: e.DensityGPerMl, UsdaFdcID: e.UsdaFdcID, ID: e.ID})
	if err != nil {
		return wrapWrite(fmt.Sprintf("fill in ingredient %d", e.ID), err)
	}
	return nil
}

func setWaiting(ctx context.Context, q *catalogdb.Queries, id int64, g Guess) error {
	raw, err := json.Marshal(g)
	if err != nil {
		return fmt.Errorf("encode the guess for ingredient %d: %w", id, err)
	}
	if err := q.SetIngredientWaiting(ctx, catalogdb.SetIngredientWaitingParams{Guess: sql.NullString{String: string(raw), Valid: true}, IngredientID: id}); err != nil {
		return fmt.Errorf("leave ingredient %d for the operator: %w", id, err)
	}
	return nil
}

// addCentral promotes e and links it to food, unless another central
// ingredient has that link: a food links one ingredient (ADR-00061), and the
// density is already copied. auto is promote's.
func (s *Store) addCentral(ctx context.Context, q *catalogdb.Queries, tx *sql.Tx, e catalogdb.Ingredient, food int64, auto bool) error {
	if err := s.promote(ctx, q, tx, e.ID, auto); err != nil {
		return err
	}
	if food == 0 || e.UsdaFdcID.Valid {
		return nil
	}
	n, err := q.CountCentralWithFood(ctx, nullInt(&food))
	if err != nil {
		return fmt.Errorf("look for an ingredient linked to food %d: %w", food, err)
	}
	if n > 0 {
		return nil
	}
	e.UsdaFdcID = nullInt(&food)
	return setFacts(ctx, q, e)
}

// removedIngredient is what undoing a merge restores.
type removedIngredient struct {
	Name          string   `json:"name"`
	Aisle         string   `json:"aisle"`
	Aliases       []string `json:"aliases,omitempty"`
	DensityGPerML *float64 `json:"density_g_per_ml,omitempty"`
	USDAID        *int64   `json:"usda_fdc_id,omitempty"`
	Guess         Guess    `json:"guess"`
}

// mergeKnown merges e into the central ingredient g says it is, recording what
// UndoMerge needs.
func (s *Store) mergeKnown(ctx context.Context, q *catalogdb.Queries, tx *sql.Tx, e catalogdb.Ingredient, g Guess) error {
	winner, err := getIngredient(ctx, q, 0, g.SameAs) // scope 0: central only
	if err != nil {
		return err
	}
	in := ingredientFrom(e)
	rem := removedIngredient{Name: e.Name, Aisle: e.Aisle, DensityGPerML: in.DensityGPerML, USDAID: in.USDAID, Guess: g}
	if rem.Aliases, err = q.ListOverlayIngredientAliases(ctx, e.ID); err != nil {
		return fmt.Errorf("read aliases of ingredient %d: %w", e.ID, err)
	}
	raw, err := json.Marshal(rem)
	if err != nil {
		return fmt.Errorf("encode ingredient %d for undo: %w", e.ID, err)
	}
	change, err := q.AddIngredientChange(ctx, catalogdb.AddIngredientChangeParams{
		MadeAt: stamp(), Kind: string(OutcomeMerged), IngredientID: winner.ID,
		HouseholdID: e.HouseholdID, Removed: sql.NullString{String: string(raw), Valid: true},
	})
	if err != nil {
		return fmt.Errorf("record the merge of ingredient %d: %w", e.ID, err)
	}
	for _, k := range s.lineKeepers {
		if err := k.Record(ctx, tx, change, e.ID); err != nil {
			return err
		}
	}
	return s.fold(ctx, q, tx, winner.ID, e)
}

// Waiting is an ingredient the operator decides about. Guess is empty for one
// that was never judged.
type Waiting struct {
	Ingredient Ingredient
	Guess      Guess
	// Duplicates is how many other households' ingredients adding it would
	// merge into it (ADR-00018, Promotion).
	Duplicates int
}

// WaitingIngredients returns the ingredients waiting for the operator, oldest
// first, naming no household. withQueued adds the ones still queued, for a
// deployment with nothing to judge them, except a suspended household's. The caller is responsible for being
// the operator, here and in every method below.
func (s *Store) WaitingIngredients(ctx context.Context, withQueued bool) ([]Waiting, error) {
	rows, err := s.q.ListWaitingIngredients(ctx, boolInt(withQueued))
	if err != nil {
		return nil, fmt.Errorf("list ingredients waiting for the operator: %w", err)
	}
	out := make([]Waiting, len(rows))
	for i, r := range rows {
		out[i].Ingredient = ingredientFrom(r.Ingredient)
		if out[i].Guess, err = guessOf(r.Guess); err != nil {
			return nil, fmt.Errorf("ingredient %d: %w", r.Ingredient.ID, err)
		}
		dups, err := s.q.ListPromotionDuplicates(ctx, r.Ingredient.ID)
		if err != nil {
			return nil, fmt.Errorf("list duplicates of ingredient %d: %w", r.Ingredient.ID, err)
		}
		out[i].Duplicates = len(dups)
	}
	return out, nil
}

func guessOf(raw sql.NullString) (Guess, error) {
	var g Guess
	if !raw.Valid {
		return g, nil
	}
	if err := json.Unmarshal([]byte(raw.String), &g); err != nil {
		return Guess{}, fmt.Errorf("read the stored guess: %w", err)
	}
	return g, nil
}

// CountWaitingIngredients is len(WaitingIngredients).
func (s *Store) CountWaitingIngredients(ctx context.Context, withQueued bool) (int, error) {
	n, err := s.q.CountWaitingIngredients(ctx, boolInt(withQueued))
	if err != nil {
		return 0, fmt.Errorf("count ingredients waiting for the operator: %w", err)
	}
	return int(n), nil
}

// unfinished reads an ingredient the operator may decide about, with its
// guess: ErrNotFound for one that is not, or no longer, unfinished. An id is
// not a way to reach the rest of a household's catalog.
func unfinished(ctx context.Context, q *catalogdb.Queries, id int64) (catalogdb.Ingredient, Guess, error) {
	c, err := q.GetCompletion(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return catalogdb.Ingredient{}, Guess{}, fmt.Errorf("%w: ingredient %d is not waiting", ErrNotFound, id)
	}
	if err != nil {
		return catalogdb.Ingredient{}, Guess{}, fmt.Errorf("read the completion of ingredient %d: %w", id, err)
	}
	g, err := guessOf(c.Guess)
	if err != nil {
		return catalogdb.Ingredient{}, Guess{}, fmt.Errorf("ingredient %d: %w", id, err)
	}
	e, err := overlayEntry(ctx, q, id)
	return e, g, err
}

// AddWaitingIngredient adds an unfinished ingredient to the central catalog as
// the operator filled it in: its aisle, and a food with its density, or food 0
// and no density for one USDA does not list. density is the extract's, nil for a
// food it does not hold, which is ErrInvalid unless the ingredient already has
// that food. A household that had edited the ingredient keeps its own aisle for
// it, and its density stands with no food or with the food it already has.
func (s *Store) AddWaitingIngredient(ctx context.Context, id int64, aisle string, food int64, density *float64) error {
	if aisle = normalize(aisle); aisle == "" {
		return fmt.Errorf("%w: ingredient %d has no aisle", ErrInvalid, id)
	}
	return s.withTx(ctx, func(q *catalogdb.Queries, tx *sql.Tx) error {
		e, _, err := unfinished(ctx, q, id)
		if err != nil {
			return err
		}
		own := e
		e.Aisle = aisle
		if err := takeFood(&e, food, density); err != nil {
			return err
		}
		if err := setFacts(ctx, q, e); err != nil {
			return err
		}
		if err := s.addCentral(ctx, q, tx, e, food, false); err != nil {
			return err
		}
		return keepAisle(ctx, q, own.HouseholdID.Int64, e, own)
	})
}

// MergeWaitingIngredient merges an unfinished ingredient into the central
// ingredient winnerID, by the operator's decision.
func (s *Store) MergeWaitingIngredient(ctx context.Context, id, winnerID int64) error {
	e, _, err := unfinished(ctx, s.q, id)
	if err != nil {
		return err
	}
	if _, err := s.GetIngredient(household.WithoutHousehold(ctx), winnerID); err != nil {
		return err // only a central ingredient: the operator sees no other
	}
	_, err = s.MergeIngredients(household.WithContext(ctx, household.Household{ID: e.HouseholdID.Int64}), winnerID, id)
	return err
}

// KeepSeparate records that an unfinished ingredient is not the one it was
// taken for. It still waits, now with its aisle and food to decide.
func (s *Store) KeepSeparate(ctx context.Context, id int64) error {
	return s.withTx(ctx, func(q *catalogdb.Queries, _ *sql.Tx) error {
		_, g, err := unfinished(ctx, q, id)
		if err != nil {
			return err
		}
		g.SameAs, g.SameSure = 0, true
		return setWaiting(ctx, q, id, g)
	})
}

// KeepPrivate ends an unfinished ingredient's wait and leaves it in its
// household's overlay, with the aisle and food the operator left on the page, as
// AddWaitingIngredient takes them. An empty aisle leaves the one it has. It
// counts as reviewed, so nothing queues it, or merges it without a person,
// again.
func (s *Store) KeepPrivate(ctx context.Context, id int64, aisle string, food int64, density *float64) error {
	return s.withTx(ctx, func(q *catalogdb.Queries, _ *sql.Tx) error {
		e, _, err := unfinished(ctx, q, id)
		if err != nil {
			return err
		}
		if aisle = normalize(aisle); aisle != "" {
			e.Aisle = aisle
		}
		if err := takeFood(&e, food, density); err != nil {
			return err
		}
		if food != 0 {
			// The food's id is one ingredient's in each household.
			n, err := q.CountHouseholdWithFood(ctx, catalogdb.CountHouseholdWithFoodParams{HouseholdID: e.HouseholdID, UsdaFdcID: nullInt(&food), ID: id})
			if err != nil {
				return fmt.Errorf("look for the household's ingredient linked to food %d: %w", food, err)
			}
			if n == 0 {
				e.UsdaFdcID = nullInt(&food)
			}
		}
		if err := setFacts(ctx, q, e); err != nil {
			return err
		}
		if err := q.MarkIngredientReviewed(ctx, id); err != nil {
			return fmt.Errorf("keep ingredient %d private: %w", id, err)
		}
		if err := q.DeleteCompletion(ctx, id); err != nil {
			return fmt.Errorf("end the wait of ingredient %d: %w", id, err)
		}
		return nil
	})
}

// takeFood gives e the density of the food the operator chose and no id: the
// caller links it where the id is free. A density a person entered stands when
// the food is the one e already has, and with food 0 when a person had edited
// e.
func takeFood(e *catalogdb.Ingredient, food int64, density *float64) error {
	kept := food != 0 && e.UsdaFdcID.Valid && e.UsdaFdcID.Int64 == food
	if food != 0 && density == nil && !kept {
		return fmt.Errorf("%w: USDA food %d is not in the shipped extract", ErrInvalid, food)
	}
	e.UsdaFdcID = sql.NullInt64{}
	if food == 0 {
		kept = e.Reviewed != 0
	}
	if !kept || !e.DensityGPerMl.Valid {
		e.DensityGPerMl = nullFloat(density)
	}
	return nil
}

// Change is one ingredient completion settled by itself: Ingredient was added
// to the central catalog, or Merged is the name that was merged into it.
type Change struct {
	ID         int64
	At         time.Time
	Ingredient Ingredient
	Merged     string
}

// IngredientChanges returns the latest changes, newest first.
func (s *Store) IngredientChanges(ctx context.Context, limit int) ([]Change, error) {
	rows, err := s.q.ListIngredientChanges(ctx, int64(limit))
	if err != nil {
		return nil, fmt.Errorf("list automatic ingredient changes: %w", err)
	}
	out := make([]Change, len(rows))
	for i, r := range rows {
		at, err := time.Parse(time.RFC3339, r.MadeAt)
		if err != nil {
			return nil, fmt.Errorf("ingredient change %d: %w", r.ID, err)
		}
		out[i] = Change{ID: r.ID, At: at, Ingredient: ingredientFrom(r.Ingredient)}
		if r.Removed.Valid {
			rem, err := removedOf(r.ID, r.Removed)
			if err != nil {
				return nil, err
			}
			out[i].Merged = rem.Name
		}
	}
	return out, nil
}

func removedOf(change int64, raw sql.NullString) (removedIngredient, error) {
	var rem removedIngredient
	if err := json.Unmarshal([]byte(raw.String), &rem); err != nil {
		return rem, fmt.Errorf("read what ingredient change %d removed: %w", change, err)
	}
	return rem, nil
}

// UndoMerge reverses an automatic merge (ADR-00064): the ingredient returns to
// its household with its name and aliases, which leave the surviving one, the
// recipe lines the merge moved that still point at the
// surviving ingredient move back, and it waits for the operator and is not
// merged automatically again. Everything else the merge moved stays. It returns ErrNotFound for a change that is not
// a merge or was already undone, and ErrConflict when its name has been taken
// since.
func (s *Store) UndoMerge(ctx context.Context, changeID int64) error {
	return s.withTx(ctx, func(q *catalogdb.Queries, tx *sql.Tx) error {
		ch, err := q.GetIngredientChange(ctx, changeID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !ch.Removed.Valid) {
			return fmt.Errorf("%w: merge %d", ErrNotFound, changeID)
		}
		if err != nil {
			return fmt.Errorf("read ingredient change %d: %w", changeID, err)
		}
		rem, err := removedOf(changeID, ch.Removed)
		if err != nil {
			return err
		}
		for _, a := range append([]string{rem.Name}, rem.Aliases...) {
			if err := q.DropHouseholdAlias(ctx, catalogdb.DropHouseholdAliasParams{HouseholdID: ch.HouseholdID, IngredientID: ch.IngredientID, Alias: a}); err != nil {
				return fmt.Errorf("drop alias %q of ingredient %d: %w", a, ch.IngredientID, err)
			}
		}
		var aliases []string
		for _, a := range rem.Aliases {
			// One the central catalog has taken since is not the household's.
			if _, taken, err := findIngredient(ctx, q, ch.HouseholdID.Int64, a); err != nil {
				return err
			} else if !taken {
				aliases = append(aliases, a)
			}
		}
		in := Ingredient{Name: rem.Name, Aisle: rem.Aisle, Aliases: aliases, DensityGPerML: rem.DensityGPerML, USDAID: rem.USDAID}
		if err := createIngredient(ctx, q, ch.HouseholdID.Int64, &in); err != nil {
			return err
		}
		if err := q.MarkIngredientRestored(ctx, in.ID); err != nil {
			return fmt.Errorf("mark ingredient %d restored: %w", in.ID, err)
		}
		rem.Guess.SameSure = false
		if err := setWaiting(ctx, q, in.ID, rem.Guess); err != nil {
			return err
		}
		for _, k := range s.lineKeepers {
			if err := k.Restore(ctx, tx, changeID, ch.IngredientID, in.ID); err != nil {
				return err
			}
		}
		if err := q.DeleteIngredientChange(ctx, changeID); err != nil {
			return fmt.Errorf("forget ingredient change %d: %w", changeID, err)
		}
		return nil
	})
}
