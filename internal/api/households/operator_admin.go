package households

import (
	"context"
	"errors"
	"log/slog"

	domain "github.com/kaecyra/gobbler/internal/household"
)

// The values of the operator's household list (ADR-00062).
type (
	// Listing is one household as the operator's list shows it
	// (household.Listing). It carries the operator's note, so it is for the
	// operator's pages alone.
	Listing = domain.Listing
	// LLMCost is what a household's LLM calls cost over a window
	// (household.LLMCost).
	LLMCost = domain.LLMCost
)

// RecentCostWindow is how far back a Listing's recent cost reaches
// (household.RecentCostWindow).
const RecentCostWindow = domain.RecentCostWindow

// AdminStore is what Admin calls on the household store. *household.Store
// satisfies it. It is apart from Households because no member operation reaches
// across households, and only the operator's do.
type AdminStore interface {
	ListForOperator(ctx context.Context) ([]Listing, error)
	OperatorListing(ctx context.Context, householdID int64) (Listing, error)
	Rename(ctx context.Context, householdID int64, name string) error
	Suspend(ctx context.Context, householdID int64) error
	Unsuspend(ctx context.Context, householdID int64) error
	SetOperatorNote(ctx context.Context, householdID int64, note string) error
	OperatorDeleteWithPictures(ctx context.Context, householdID int64, confirm string, r PictureReaper) error
}

// Admin is the operator's household administration (ADR-00062): the list of
// every household and the actions on one. Each method checks the Caller is an
// operator exactly as the Operator* methods of Service do, and logs the
// operator's email, the household and the action once it succeeds. The note's
// text is never logged.
type Admin struct {
	svc    *Service
	store  AdminStore
	reaper PictureReaper
}

// Admin returns the operator's household administration over store. reaper
// deletes a deleted household's picture objects, as the member's delete does
// (ADR-00039); nil leaves them alone.
func (s *Service) Admin(store AdminStore, reaper PictureReaper) (*Admin, error) {
	if store == nil {
		return nil, errors.New("household administration: the store is required")
	}
	return &Admin{svc: s, store: store, reaper: reaper}, nil
}

// List returns every household, oldest first.
func (a *Admin) List(ctx context.Context, c Caller) ([]Listing, error) {
	if err := a.svc.operator(c); err != nil {
		return nil, err
	}
	return a.store.ListForOperator(ctx)
}

// Get returns the one household's row of the list. A household that does not
// exist is ErrNotFound.
func (a *Admin) Get(ctx context.Context, c Caller, householdID int64) (Listing, error) {
	if err := a.svc.operator(c); err != nil {
		return Listing{}, err
	}
	return a.store.OperatorListing(ctx, householdID)
}

// Rename sets the household's name under the rule a member's rename meets.
func (a *Admin) Rename(ctx context.Context, c Caller, householdID int64, name string) error {
	return a.act(ctx, c, householdID, "rename", func() error { return a.store.Rename(ctx, householdID, name) })
}

// SetNote replaces the operator's note on the household.
func (a *Admin) SetNote(ctx context.Context, c Caller, householdID int64, note string) error {
	return a.act(ctx, c, householdID, "set_note", func() error { return a.store.SetOperatorNote(ctx, householdID, note) })
}

// Suspend suspends the household; its data stays.
func (a *Admin) Suspend(ctx context.Context, c Caller, householdID int64) error {
	return a.act(ctx, c, householdID, "suspend", func() error { return a.store.Suspend(ctx, householdID) })
}

// Unsuspend lifts the household's suspension.
func (a *Admin) Unsuspend(ctx context.Context, c Caller, householdID int64) error {
	return a.act(ctx, c, householdID, "unsuspend", func() error { return a.store.Unsuspend(ctx, householdID) })
}

// Delete deletes the household and everything it holds, the same deletion a
// member's Delete runs, once confirm is the household's name. A wrong name is
// ErrConfirmation and deletes nothing.
func (a *Admin) Delete(ctx context.Context, c Caller, householdID int64, confirm string) error {
	return a.act(ctx, c, householdID, "delete", func() error {
		return a.store.OperatorDeleteWithPictures(ctx, householdID, confirm, a.reaper)
	})
}

// act checks the operator, runs do and logs the action once it has been done.
func (a *Admin) act(ctx context.Context, c Caller, householdID int64, action string, do func() error) error {
	if err := a.svc.operator(c); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	a.svc.log.InfoContext(ctx, "operator acted on a household",
		slog.String("operator", c.Person), slog.Int64("household_id", householdID), slog.String("action", action))
	return nil
}
