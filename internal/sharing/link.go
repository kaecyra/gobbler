package sharing

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/randcode"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/shopping"
	"github.com/kaecyra/gobbler/internal/store"
)

// linkDraws bounds how many fresh tokens Make tries when each collides with an
// existing one. At 131 bits a single collision is not going to happen; running
// out means the random source is broken.
const linkDraws = 5

// LinkStore is what Links calls on the recipe store; *store.Store satisfies it.
type LinkStore interface {
	MakeShareLink(ctx context.Context, id int64, token string) (store.ShareLink, error)
	ShareLinks(ctx context.Context, id int64) ([]store.ShareLink, error)
	RevokeShareLink(ctx context.Context, id int64) error
	ResolveShareLink(ctx context.Context, token string) (store.SharedRecipe, error)
	ReadShared(ctx context.Context, token string) (store.SharedRead, error)
	SharedThumbnail(ctx context.Context, token string) (store.Thumbnail, error)
	AddSharedRecipe(ctx context.Context, token string, resolve store.ResolveIngredient) (int64, error)
}

// LinkCatalog is what Links calls on the ingredient catalog: matching the names
// of the sender's own ingredients in the household that adds a recipe (the
// context's household), and reading the ingredients and equipment a shared
// recipe uses, in the household that shared it. *catalog.Store satisfies it.
type LinkCatalog interface {
	Catalog
	GetIngredient(ctx context.Context, id int64) (catalog.Ingredient, error)
	GetEquipment(ctx context.Context, id int64) (catalog.Equipment, error)
}

// TokenSource draws a new share token: 22 characters of base62 from a
// cryptographically secure source (ADR-00060).
type TokenSource func() (string, error)

// NewToken draws a share token from the operating system's secure source:
// store.ShareTokenLength base62 characters, about 131 bits (ADR-00060).
func NewToken() (string, error) {
	return randcode.New(rand.Reader, store.ShareTokenLength)
}

// Suspensions says whether a household is suspended (ADR-00062).
// *household.Store satisfies it.
type Suspensions interface {
	IsSuspended(ctx context.Context, householdID int64) (bool, error)
}

// Links makes, lists, revokes and resolves share links (ADR-00060). Making,
// listing and revoking act for the household on the request context;
// resolving acts for no household, because the token is the whole credential.
// A token of a suspended household resolves as an unknown one does
// (ADR-00062).
type Links struct {
	store     LinkStore
	token     TokenSource
	catalog   LinkCatalog
	suspended Suspensions
}

// NewLinks returns Links over s, drawing tokens from t and reading whether a
// token's household is suspended from h, which is required. The catalog is
// needed only to add or read a shared recipe; a nil one makes those fail
// (ErrNoCatalog) and leaves making, listing, revoking and resolving as they are.
func NewLinks(s LinkStore, t TokenSource, c LinkCatalog, h Suspensions) *Links {
	return &Links{store: s, token: t, catalog: c, suspended: h}
}

// open returns err, ErrNotFound when the household that made the link is
// suspended, and nil when the link may be opened. Suspension is read on every
// call, so lifting it reopens the link at once.
func (l *Links) open(ctx context.Context, householdID int64) error {
	suspended, err := l.suspended.IsSuspended(ctx, householdID)
	if err != nil {
		return fmt.Errorf("read whether the household of a share link is suspended: %w", err)
	}
	if suspended {
		return fmt.Errorf("%w: share link of a suspended household", store.ErrNotFound)
	}
	return nil
}

// ErrNoCatalog is adding or reading a shared recipe on Links built without a
// catalog.
var ErrNoCatalog = errors.New("share links have no catalog to read a shared recipe with")

// Make makes a link to recipe id of the request's household, expiring 30 days
// from now. It draws a new token if one collides.
func (l *Links) Make(ctx context.Context, id int64) (store.ShareLink, error) {
	for range linkDraws {
		tok, err := l.token()
		if err != nil {
			return store.ShareLink{}, fmt.Errorf("draw a share token: %w", err)
		}
		link, err := l.store.MakeShareLink(ctx, id, tok)
		if errors.Is(err, store.ErrShareTokenTaken) {
			continue
		}
		return link, err
	}
	return store.ShareLink{}, fmt.Errorf("make a share link for recipe %d: %d tokens in a row were already in use", id, linkDraws)
}

// List lists the live links of recipe id of the request's household.
func (l *Links) List(ctx context.Context, id int64) ([]store.ShareLink, error) {
	return l.store.ShareLinks(ctx, id)
}

// Revoke revokes link id of the request's household.
func (l *Links) Revoke(ctx context.Context, id int64) error {
	return l.store.RevokeShareLink(ctx, id)
}

// Resolve finds the recipe a live token names. An unknown, a revoked and an
// expired token, and a token of a suspended household, are store.ErrNotFound
// alike.
func (l *Links) Resolve(ctx context.Context, token string) (store.SharedRecipe, error) {
	link, err := l.store.ResolveShareLink(ctx, token)
	if err != nil {
		return store.SharedRecipe{}, err
	}
	if err := l.open(ctx, link.HouseholdID); err != nil {
		return store.SharedRecipe{}, err
	}
	return link, nil
}

// Shared is what the public page of a live link shows (ADR-00060): the link,
// the recipe as it is now without the household's rating or origin, the name of
// the household that shared it, and a catalog that answers for the ingredients
// and equipment of that recipe and for nothing else.
type Shared struct {
	Link         store.SharedRecipe
	Recipe       recipe.Recipe
	Household    string
	HasThumbnail bool
	Catalog      *SharedCatalog
}

// SharedCatalog reads the ingredients and equipment of one shared recipe, in the
// household that shared it, so the page can name them. It answers for the ids
// that recipe's lines and equipment use; any other id is store.ErrNotFound, so
// holding it opens no other part of the household's catalog.
type SharedCatalog struct {
	cat         LinkCatalog
	household   household.Household
	ingredients map[int64]bool
	equipment   map[int64]bool
}

// GetIngredient reads an ingredient the shared recipe uses.
func (c *SharedCatalog) GetIngredient(ctx context.Context, id int64) (catalog.Ingredient, error) {
	if !c.ingredients[id] {
		return catalog.Ingredient{}, fmt.Errorf("%w: ingredient %d is not in the shared recipe", store.ErrNotFound, id)
	}
	return c.cat.GetIngredient(household.WithContext(ctx, c.household), id)
}

// GetEquipment reads a piece of equipment the shared recipe uses.
func (c *SharedCatalog) GetEquipment(ctx context.Context, id int64) (catalog.Equipment, error) {
	if !c.equipment[id] {
		return catalog.Equipment{}, fmt.Errorf("%w: equipment %d is not in the shared recipe", store.ErrNotFound, id)
	}
	return c.cat.GetEquipment(ctx, id)
}

// Read reads the recipe a live token names. An unknown, revoked or expired
// token, and a token of a suspended household, are store.ErrNotFound alike. It
// needs no identity and no household.
func (l *Links) Read(ctx context.Context, token string) (Shared, error) {
	if l.catalog == nil {
		return Shared{}, ErrNoCatalog
	}
	// Resolved first, as Thumbnail and Add do, so a suspended household's
	// recipe is never read.
	if _, err := l.Resolve(ctx, token); err != nil {
		return Shared{}, err
	}
	got, err := l.store.ReadShared(ctx, token)
	if err != nil {
		return Shared{}, err
	}
	c := &SharedCatalog{
		cat: l.catalog, household: household.Household{ID: got.Link.HouseholdID, Name: got.Household},
		ingredients: map[int64]bool{}, equipment: map[int64]bool{},
	}
	for _, comp := range got.Recipe.Components {
		for _, line := range comp.Lines {
			c.ingredients[int64(line.Ingredient)] = true
		}
	}
	for _, e := range got.Recipe.Equipment {
		c.equipment[int64(e.Equipment)] = true
	}
	return Shared{Link: got.Link, Recipe: got.Recipe, Household: got.Household, HasThumbnail: got.HasThumbnail, Catalog: c}, nil
}

// Thumbnail returns the stored preview image of the video of the recipe a live
// token names (store.SharedThumbnail). A token of a suspended household is
// store.ErrNotFound.
func (l *Links) Thumbnail(ctx context.Context, token string) (store.Thumbnail, error) {
	if _, err := l.Resolve(ctx, token); err != nil {
		return store.Thumbnail{}, err
	}
	return l.store.SharedThumbnail(ctx, token)
}

// Add copies the recipe a live token names into the request's household, as it
// is now, and returns the new recipe's id (store.AddSharedRecipe). Each of the
// sender's own ingredients is matched against this household's catalog, its own
// overlay first and the central layer second; one that matches neither is
// added to its overlay as unreviewed, inside the same transaction, so a failed
// add leaves the catalog as it was. A token of a suspended household is
// store.ErrNotFound.
func (l *Links) Add(ctx context.Context, token string) (int64, error) {
	if l.catalog == nil {
		return 0, ErrNoCatalog
	}
	if _, err := l.Resolve(ctx, token); err != nil {
		return 0, err
	}
	return l.store.AddSharedRecipe(ctx, token, resolveIn(l.catalog))
}

// resolveIn is the ResolveIngredient that matches a sender's own ingredient name
// in the catalog of the household on the context, inside the transaction that
// stores the copy: its own overlay first, the central layer second, and a name
// that matches neither added to its overlay as unreviewed.
func resolveIn(c Catalog) store.ResolveIngredient {
	return func(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
		ing, err := c.ResolveInTx(ctx, tx, name, shopping.Uncategorised)
		if err != nil {
			return 0, err
		}
		return ing.ID, nil
	}
}
