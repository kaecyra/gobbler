package shopping

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/shopping/shoppingdb"
)

// SetChecked sets or clears the check on one item of a list. It states the
// wanted result rather than flipping the current one, so two devices or two
// goroutines acting on the same item end in one of the two states they asked
// for, never in an error or a duplicate. Setting what is already set changes
// nothing and notifies nobody. The list is looked up in the caller's household
// first, so a list that is missing or another household's returns ErrNotFound
// for a set and a clear alike, whatever is checked on it: a different answer
// for an already-checked key would reveal that state across households
// (ADR-00018). A key KeyOf could not have produced returns ErrInvalid. A key
// naming no item is stored all the same and dropped by the next Regenerate.
func (s *Store) SetChecked(ctx context.Context, listID int64, key ItemKey, checked bool) error {
	if !key.valid() {
		return fmt.Errorf("%w: item key %q", ErrInvalid, key)
	}
	hid, err := scope(ctx)
	if err != nil {
		return err
	}
	var changed int64
	err = s.withTx(ctx, func(q *shoppingdb.Queries) error {
		var err error
		if _, err = q.GetList(ctx, shoppingdb.GetListParams{ID: listID, HouseholdID: hid}); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check %q on list %d: %w", key, listID, ErrNotFound)
		} else if err != nil {
			return fmt.Errorf("get list %d: %w", listID, err)
		}
		if checked {
			changed, err = q.SetChecked(ctx, shoppingdb.SetCheckedParams{HouseholdID: hid, ListID: listID, ItemKey: string(key), CheckedAt: s.stamp()})
			// The only foreign key is the list, within the household.
			return db.WrapWrite(fmt.Sprintf("check %q on list %d", key, listID), err, ErrNotFound, db.ConstraintForeignKey)
		}
		changed, err = q.ClearChecked(ctx, shoppingdb.ClearCheckedParams{HouseholdID: hid, ListID: listID, ItemKey: string(key)})
		if err != nil {
			return fmt.Errorf("uncheck %q on list %d: %w", key, listID, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if changed > 0 {
		s.notify(listID)
	}
	return nil
}

// ClearChecks unticks every item of a list, so the list can be used again. A
// list missing from the caller's household returns ErrNotFound (ADR-00018).
// Clearing a list with nothing ticked notifies nobody.
func (s *Store) ClearChecks(ctx context.Context, listID int64) error {
	hid, err := scope(ctx)
	if err != nil {
		return err
	}
	var changed int64
	err = s.withTx(ctx, func(q *shoppingdb.Queries) error {
		if _, err := q.GetList(ctx, shoppingdb.GetListParams{ID: listID, HouseholdID: hid}); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("uncheck list %d: %w", listID, ErrNotFound)
		} else if err != nil {
			return fmt.Errorf("get list %d: %w", listID, err)
		}
		changed, err = q.ClearListChecked(ctx, shoppingdb.ClearListCheckedParams{HouseholdID: hid, ListID: listID})
		if err != nil {
			return fmt.Errorf("uncheck list %d: %w", listID, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if changed > 0 {
		s.notify(listID)
	}
	return nil
}
