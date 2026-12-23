// Package catalog is the catalog service: every operation on the ingredient,
// equipment and unit catalog that the web handlers and the MCP tools perform,
// written once (ADR-00043). It is in-process. It is not a network API, it
// speaks neither HTTP nor JSON and it reads no cookie or header. It follows the
// pattern internal/api/journal and internal/api/sharing set: a method takes the
// context, then the caller.Caller, then its own arguments; it refuses a Caller
// that is not a member of the household with ErrNotMember before touching a
// row (ADR-00018); and it returns the domain's errors, which the web turns into
// statuses in internal/web/layout (statusTable) and the MCP tools into tool
// errors. The Caller is the same whichever credential authenticated: a session,
// a household key, a personal key or an OAuth grant (ADR-00031).
//
// The catalog itself (the central layer, each household's overlay, matching and
// the merge) stays in internal/catalog, which this package wraps. The package
// re-exports the types and errors its callers need as aliases, so internal/web
// and internal/mcp import this package and not internal/catalog; the
// catalog-through-api rule in .golangci.yml fails make lint when they do.
//
// Two things here are not in the siblings. Bound serves the callers whose
// lookups carry only a context (the line builder in internal/recipe/display, the
// shopping service's catalog reads, a page's Catalog interface): it holds a
// function that names the Caller from that context and sends every call through
// the Service. And the operator's curation of the central catalog (the
// new ingredients, the equipment review and the central ingredient edits, the
// Operator* methods) reaches across households, so it checks the Caller's
// person against the configured operators instead of membership (ADR-00043):
// an operator need not be a member of any household. The ingredient ones also
// drop any household from the context, so an operator who is a member edits
// the central entry and not their household's overlay.
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/kaecyra/gobbler/internal/api/caller"
	domain "github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/catalog/usda"
	"github.com/kaecyra/gobbler/internal/household"
)

// Caller is who an operation is for (caller.Caller).
type Caller = caller.Caller

// Members is the membership lookup the service enforces (caller.Members).
type Members = caller.Members

// The catalog values the callers of the service work with.
type (
	// Ingredient is a catalog ingredient (catalog.Ingredient).
	Ingredient = domain.Ingredient
	// Equipment is a catalog piece of equipment (catalog.Equipment).
	Equipment = domain.Equipment
	// Unit is a catalog unit of measure (catalog.Unit).
	Unit = domain.Unit
	// Guess is what the LLM made of a new ingredient (catalog.Guess).
	Guess = domain.Guess
	// Change is one ingredient settled without a person (catalog.Change).
	Change = domain.Change
	// Food is a FoodData Central food of the shipped extract (usda.Food).
	Food = usda.Food
	// Store is the catalog store (catalog.Store). The router builds it with
	// NewStore and registers the merge hooks of the stores that reference
	// ingredients on it, so the web and MCP packages name no domain package.
	Store = domain.Store
)

// The errors a service method returns, for callers to branch on with
// errors.Is. They are the domain's own values, so errors.Is matches either name.
var (
	// ErrNotFound is an entry the household cannot see (catalog.ErrNotFound).
	ErrNotFound = domain.ErrNotFound
	// ErrConflict is a name or alias already taken (catalog.ErrConflict).
	ErrConflict = domain.ErrConflict
	// ErrInvalid is an entry that fails validation (catalog.ErrInvalid).
	ErrInvalid = domain.ErrInvalid
	// ErrCentral is a change to a central entry that only the operator may make
	// (catalog.ErrCentral). It arrives wrapped in ErrInvalid.
	ErrCentral = domain.ErrCentral
	// ErrNotMember is returned for a Caller that is not a verified member of a
	// household (caller.ErrNotMember).
	ErrNotMember = caller.ErrNotMember
)

// NewStore returns the catalog store over d, which must already be migrated.
// The router builds it here so that it, too, names no domain package.
func NewStore(d *sql.DB) *Store { return domain.New(d) }

// Catalog is what the service calls on the catalog store. *catalog.Store
// satisfies it. Every call runs in the household the Caller was admitted to.
type Catalog interface {
	ListIngredients(ctx context.Context) ([]Ingredient, error)
	GetIngredient(ctx context.Context, id int64) (Ingredient, error)
	MatchIngredient(ctx context.Context, term string) (Ingredient, bool, error)
	CreateIngredient(ctx context.Context, in Ingredient) (Ingredient, error)
	UpdateIngredient(ctx context.Context, in Ingredient) error
	ListEquipment(ctx context.Context) ([]Equipment, error)
	GetEquipment(ctx context.Context, id int64) (Equipment, error)
	MatchEquipment(ctx context.Context, term string) (Equipment, bool, error)
	CreateEquipment(ctx context.Context, in Equipment) (Equipment, error)
	ListUnits(ctx context.Context) ([]Unit, error)
	MatchUnit(ctx context.Context, term string) (Unit, bool, error)
	UpdateEquipment(ctx context.Context, in Equipment) error
	WaitingIngredients(ctx context.Context, withQueued bool) ([]domain.Waiting, error)
	CountWaitingIngredients(ctx context.Context, withQueued bool) (int, error)
	AddWaitingIngredient(ctx context.Context, id int64, aisle string, food int64, density *float64) error
	MergeWaitingIngredient(ctx context.Context, id, winnerID int64) error
	KeepSeparate(ctx context.Context, id int64) error
	KeepPrivate(ctx context.Context, id int64, aisle string, food int64, density *float64) error
	IngredientChanges(ctx context.Context, limit int) ([]Change, error)
	UndoMerge(ctx context.Context, changeID int64) error
}

// Operators says who the operators are. config.Operator satisfies it.
type Operators interface {
	IsOperator(email string) bool
}

// RecipeUses counts the recipes that use an ingredient, in any household.
// *store.Store satisfies it.
type RecipeUses interface {
	RecipesUsingIngredient(ctx context.Context, id int64) (int64, error)
}

// Deps is what the service is built from.
type Deps struct {
	// Catalog is the catalog store. Required.
	Catalog Catalog
	// Members is the membership lookup. Required.
	Members Members
	// Operators decides who may use the Operator* methods. Optional: without it
	// nobody is an operator and they all refuse.
	Operators Operators
	// Uses is the recipe count of the operator's new ingredients. Optional:
	// without it OperatorNewIngredients is an error.
	Uses RecipeUses
	// Completing reports whether queued ingredients are being judged now, so
	// that the text task has a provider (ADR-00064). Optional: without it none
	// are, and they are listed as waiting.
	Completing func(ctx context.Context) bool
}

// Service is the catalog operations. It is safe for concurrent use.
type Service struct {
	catalog Catalog
	members Members
	ops     Operators
	uses    RecipeUses
	// completing is never nil.
	completing func(ctx context.Context) bool
}

// New returns a Service. Catalog and Members are required; a missing one is an
// error here, not a nil dereference on the first request.
func New(d Deps) (*Service, error) {
	if d.Catalog == nil || d.Members == nil {
		return nil, errors.New("catalog service: catalog and members are required")
	}
	completing := d.Completing
	if completing == nil {
		completing = func(context.Context) bool { return false }
	}
	return &Service{catalog: d.Catalog, members: d.Members, ops: d.Operators, uses: d.Uses, completing: completing}, nil
}

// enter checks the Caller and returns a context that runs in its household
// (caller.Enter). It is the first line of every method. On a context from
// WithAdmission it checks a given Caller once and reuses the result.
func (s *Service) enter(ctx context.Context, c Caller) (context.Context, error) {
	a, ok := ctx.Value(admissionKey{}).(*admission)
	if !ok {
		return caller.Enter(ctx, s.members, c)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.svc == s && a.person == c.Person && a.hid == c.Household.ID && a.key == c.HouseholdKey {
		return household.WithContext(ctx, a.h), nil
	}
	ectx, err := caller.Enter(ctx, s.members, c)
	if err != nil {
		return nil, err
	}
	h, _ := household.FromContext(ectx)
	a.svc, a.person, a.hid, a.key, a.h = s, c.Person, c.Household.ID, c.HouseholdKey, h
	return ectx, nil
}

type admissionKey struct{}

// admission is the one Caller a request has been admitted as, and the
// household that admission found.
type admission struct {
	mu     sync.Mutex
	svc    *Service
	person string
	hid    int64
	key    bool
	h      household.Household
}

// WithAdmission returns ctx with room to remember the Caller the service
// admitted, so a request that calls it many times (the line builder reads one
// ingredient per line) looks the person's membership up once, not once per
// call. Only a Caller that passed the check is remembered, and only that exact
// Caller (person, household and kind of credential) is served from it: any
// other Caller, a refused one included, is checked afresh. A context without it
// checks every call. Adapters put it on a request's context.
func WithAdmission(ctx context.Context) context.Context {
	return context.WithValue(ctx, admissionKey{}, &admission{})
}

// ListIngredients returns the ingredients the household sees: the central
// catalog and its own overlay.
func (s *Service) ListIngredients(ctx context.Context, c Caller) ([]Ingredient, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return nil, err
	}
	return s.catalog.ListIngredients(ctx)
}

// GetIngredient returns ingredient id, or ErrNotFound when the household cannot
// see it.
func (s *Service) GetIngredient(ctx context.Context, c Caller, id int64) (Ingredient, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return Ingredient{}, err
	}
	return s.catalog.GetIngredient(ctx, id)
}

// MatchIngredient finds the ingredient a term names, or reports false.
func (s *Service) MatchIngredient(ctx context.Context, c Caller, term string) (Ingredient, bool, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return Ingredient{}, false, err
	}
	return s.catalog.MatchIngredient(ctx, term)
}

// CreateIngredient adds an ingredient to the household's overlay.
func (s *Service) CreateIngredient(ctx context.Context, c Caller, in Ingredient) (Ingredient, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return Ingredient{}, err
	}
	return s.catalog.CreateIngredient(ctx, in)
}

// UpdateIngredient saves in over the ingredient with its id.
func (s *Service) UpdateIngredient(ctx context.Context, c Caller, in Ingredient) error {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return err
	}
	return s.catalog.UpdateIngredient(ctx, in)
}

// ListEquipment returns the catalog's equipment.
func (s *Service) ListEquipment(ctx context.Context, c Caller) ([]Equipment, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return nil, err
	}
	return s.catalog.ListEquipment(ctx)
}

// GetEquipment returns equipment id, or ErrNotFound.
func (s *Service) GetEquipment(ctx context.Context, c Caller, id int64) (Equipment, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return Equipment{}, err
	}
	return s.catalog.GetEquipment(ctx, id)
}

// MatchEquipment finds the equipment a term names, or reports false.
func (s *Service) MatchEquipment(ctx context.Context, c Caller, term string) (Equipment, bool, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return Equipment{}, false, err
	}
	return s.catalog.MatchEquipment(ctx, term)
}

// CreateEquipment adds a piece of equipment to the catalog.
func (s *Service) CreateEquipment(ctx context.Context, c Caller, in Equipment) (Equipment, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return Equipment{}, err
	}
	return s.catalog.CreateEquipment(ctx, in)
}

// ListUnits returns the catalog's units.
func (s *Service) ListUnits(ctx context.Context, c Caller) ([]Unit, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return nil, err
	}
	return s.catalog.ListUnits(ctx)
}

// MatchUnit finds the unit a term names, or reports false.
func (s *Service) MatchUnit(ctx context.Context, c Caller, term string) (Unit, bool, error) {
	ctx, err := s.enter(ctx, c)
	if err != nil {
		return Unit{}, false, err
	}
	return s.catalog.MatchUnit(ctx, term)
}

// operator admits an operator. The check is on the Caller's person, not on
// membership, and not on the context: an operator reaches across households and
// need not be in one (ADR-00043). Anyone else, and a Caller with no person, is
// refused with ErrNotMember, which the web answers with 403 like the operator
// pages do for a non-operator.
func (s *Service) operator(c Caller) error {
	if c.Person == "" || s.ops == nil || !s.ops.IsOperator(c.Person) {
		return fmt.Errorf("not an operator: %w", ErrNotMember)
	}
	return nil
}

// OperatorListEquipment returns the catalog's equipment for the operator's
// review.
func (s *Service) OperatorListEquipment(ctx context.Context, c Caller) ([]Equipment, error) {
	if err := s.operator(c); err != nil {
		return nil, err
	}
	return s.catalog.ListEquipment(ctx)
}

// OperatorGetEquipment returns equipment id, or ErrNotFound.
func (s *Service) OperatorGetEquipment(ctx context.Context, c Caller, id int64) (Equipment, error) {
	if err := s.operator(c); err != nil {
		return Equipment{}, err
	}
	return s.catalog.GetEquipment(ctx, id)
}

// OperatorUpdateEquipment saves in over the equipment with its id.
func (s *Service) OperatorUpdateEquipment(ctx context.Context, c Caller, in Equipment) error {
	if err := s.operator(c); err != nil {
		return err
	}
	return s.catalog.UpdateEquipment(ctx, in)
}

// central admits an operator and returns ctx with no household on it, so the
// ingredient calls made on it run in the central scope: they see only central
// entries and write the central row. An operator who is also a member arrives
// with that household on the context, and in its scope an edit of a central
// entry would become the household's own aliases and aisle (ADR-00018).
func (s *Service) central(ctx context.Context, c Caller) (context.Context, error) {
	if err := s.operator(c); err != nil {
		return nil, err
	}
	return household.WithoutHousehold(ctx), nil
}

// OperatorListIngredients returns the central catalog's ingredients for the
// operator to curate. No household's overlay entries are among them.
func (s *Service) OperatorListIngredients(ctx context.Context, c Caller) ([]Ingredient, error) {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return nil, err
	}
	return s.catalog.ListIngredients(ctx)
}

// OperatorGetIngredient returns central ingredient id, or ErrNotFound for an
// id that does not exist or is a household's overlay entry.
func (s *Service) OperatorGetIngredient(ctx context.Context, c Caller, id int64) (Ingredient, error) {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return Ingredient{}, err
	}
	return s.catalog.GetIngredient(ctx, id)
}

// OperatorUpdateIngredient saves in over the central ingredient with its id,
// every field and the central aliases. An overlay entry's id is ErrNotFound. A
// new USDA id with the density left as it was takes the new food's density, or
// none if the shipped extract does not hold the food, so the old food's density
// does not stay behind.
func (s *Service) OperatorUpdateIngredient(ctx context.Context, c Caller, in Ingredient) error {
	ctx, err := s.central(ctx, c)
	if err != nil {
		return err
	}
	cur, err := s.catalog.GetIngredient(ctx, in.ID)
	if err != nil {
		return err
	}
	if !samePointee(in.USDAID, cur.USDAID) && samePointee(in.DensityGPerML, cur.DensityGPerML) {
		var food int64
		if in.USDAID != nil {
			food = *in.USDAID
		}
		if in.DensityGPerML, err = foodDensity(food); err != nil {
			return err
		}
	}
	return s.catalog.UpdateIngredient(ctx, in)
}

// samePointee reports whether a and b are both nil or point at equal values.
func samePointee[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Bound is the Service for callers whose lookups carry a context and no Caller:
// the line builder, the shopping service's catalog reads, a page's Catalog
// interface. Each call asks who for the Caller of its context and goes through
// the Service, so the membership check runs on every call. A who that finds no
// identity returns the zero Caller, which the Service refuses with ErrNotMember:
// a Bound with nobody to speak for fails closed.
type Bound struct {
	s   *Service
	who func(ctx context.Context) Caller
}

// Bind returns the Service speaking for the Caller who names from a call's
// context. A web adapter passes caller.FromContext; the MCP adapter builds the
// Caller from the credential on the context.
func (s *Service) Bind(who func(ctx context.Context) Caller) *Bound {
	return &Bound{s: s, who: who}
}

// ListIngredients is Service.ListIngredients.
func (b *Bound) ListIngredients(ctx context.Context) ([]Ingredient, error) {
	return b.s.ListIngredients(ctx, b.who(ctx))
}

// GetIngredient is Service.GetIngredient.
func (b *Bound) GetIngredient(ctx context.Context, id int64) (Ingredient, error) {
	return b.s.GetIngredient(ctx, b.who(ctx), id)
}

// MatchIngredient is Service.MatchIngredient.
func (b *Bound) MatchIngredient(ctx context.Context, term string) (Ingredient, bool, error) {
	return b.s.MatchIngredient(ctx, b.who(ctx), term)
}

// CreateIngredient is Service.CreateIngredient.
func (b *Bound) CreateIngredient(ctx context.Context, in Ingredient) (Ingredient, error) {
	return b.s.CreateIngredient(ctx, b.who(ctx), in)
}

// UpdateIngredient is Service.UpdateIngredient.
func (b *Bound) UpdateIngredient(ctx context.Context, in Ingredient) error {
	return b.s.UpdateIngredient(ctx, b.who(ctx), in)
}

// ListEquipment is Service.ListEquipment.
func (b *Bound) ListEquipment(ctx context.Context) ([]Equipment, error) {
	return b.s.ListEquipment(ctx, b.who(ctx))
}

// GetEquipment is Service.GetEquipment.
func (b *Bound) GetEquipment(ctx context.Context, id int64) (Equipment, error) {
	return b.s.GetEquipment(ctx, b.who(ctx), id)
}

// MatchEquipment is Service.MatchEquipment.
func (b *Bound) MatchEquipment(ctx context.Context, term string) (Equipment, bool, error) {
	return b.s.MatchEquipment(ctx, b.who(ctx), term)
}

// CreateEquipment is Service.CreateEquipment.
func (b *Bound) CreateEquipment(ctx context.Context, in Equipment) (Equipment, error) {
	return b.s.CreateEquipment(ctx, b.who(ctx), in)
}

// ListUnits is Service.ListUnits.
func (b *Bound) ListUnits(ctx context.Context) ([]Unit, error) {
	return b.s.ListUnits(ctx, b.who(ctx))
}

// MatchUnit is Service.MatchUnit.
func (b *Bound) MatchUnit(ctx context.Context, term string) (Unit, bool, error) {
	return b.s.MatchUnit(ctx, b.who(ctx), term)
}

// OperatorListEquipment is Service.OperatorListEquipment.
func (b *Bound) OperatorListEquipment(ctx context.Context) ([]Equipment, error) {
	return b.s.OperatorListEquipment(ctx, b.who(ctx))
}

// OperatorGetEquipment is Service.OperatorGetEquipment.
func (b *Bound) OperatorGetEquipment(ctx context.Context, id int64) (Equipment, error) {
	return b.s.OperatorGetEquipment(ctx, b.who(ctx), id)
}

// OperatorUpdateEquipment is Service.OperatorUpdateEquipment.
func (b *Bound) OperatorUpdateEquipment(ctx context.Context, in Equipment) error {
	return b.s.OperatorUpdateEquipment(ctx, b.who(ctx), in)
}

// OperatorListIngredients is Service.OperatorListIngredients.
func (b *Bound) OperatorListIngredients(ctx context.Context) ([]Ingredient, error) {
	return b.s.OperatorListIngredients(ctx, b.who(ctx))
}

// OperatorGetIngredient is Service.OperatorGetIngredient.
func (b *Bound) OperatorGetIngredient(ctx context.Context, id int64) (Ingredient, error) {
	return b.s.OperatorGetIngredient(ctx, b.who(ctx), id)
}

// OperatorUpdateIngredient is Service.OperatorUpdateIngredient.
func (b *Bound) OperatorUpdateIngredient(ctx context.Context, in Ingredient) error {
	return b.s.OperatorUpdateIngredient(ctx, b.who(ctx), in)
}
