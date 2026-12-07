package sharing

import (
	"context"
	"errors"

	"github.com/kaecyra/gobbler/internal/api/caller"
	"github.com/kaecyra/gobbler/internal/household"

	domain "github.com/kaecyra/gobbler/internal/sharing"
	"github.com/kaecyra/gobbler/internal/store"
)

// ShareLink is a live share link of a recipe (store.ShareLink).
type ShareLink = store.ShareLink

// SharedRecipe is what a live token names (store.SharedRecipe).
type SharedRecipe = store.SharedRecipe

// LinkStore is what the link service calls on the recipe store
// (sharing.LinkStore).
type LinkStore = domain.LinkStore

// TokenSource draws a new share token (sharing.TokenSource).
type TokenSource = domain.TokenSource

// Shared is what the public page of a live link shows (sharing.Shared).
type Shared = domain.Shared

// SharedCatalog names the ingredients and equipment of one shared recipe
// (sharing.SharedCatalog).
type SharedCatalog = domain.SharedCatalog

// LinkCatalog is what the link service calls on the ingredient catalog
// (sharing.LinkCatalog).
type LinkCatalog = domain.LinkCatalog

// LinkPictures finds the key of a recipe's picture in the household on the
// context; *picture.Service satisfies it.
type LinkPictures interface {
	Key(ctx context.Context, recipeID int64) (string, bool, error)
}

// ErrNoCatalog is Read or Add on a LinkService built without a catalog
// (sharing.ErrNoCatalog).
var ErrNoCatalog = domain.ErrNoCatalog

// LinkMembers is the membership lookup the link service checks a Caller
// against, which also says whether the household of a token is suspended
// (sharing.Suspensions, ADR-00062). *household.Store satisfies it.
type LinkMembers interface {
	Members
	domain.Suspensions
}

// LinkDeps is what LinkService is built from. A nil Token draws from the
// operating system's secure source (sharing.NewToken); a test sets its own.
// Catalog is needed to read and to add a shared recipe, and without it those
// fail with ErrNoCatalog. A nil Pictures means shared recipes show no picture.
type LinkDeps struct {
	Store    LinkStore
	Token    TokenSource
	Members  LinkMembers
	Catalog  LinkCatalog
	Pictures LinkPictures
}

// LinkService makes, lists, revokes and resolves share links (ADR-00060).
// Make, List and Revoke follow the Service pattern: they refuse a Caller that
// is not a member of the household with ErrNotMember, and act for that
// household only, so a member of another household finds a recipe or a link
// ErrNotFound. Resolve, Read, PictureKey and Thumbnail take no Caller: the token is the
// credential of the public shared page, and they read the one recipe it names
// and nothing else of its household. Add is for a Caller, who adds that recipe
// to their own household. It is safe for concurrent use.
type LinkService struct {
	links    *domain.Links
	members  Members
	pictures LinkPictures
}

// NewLinks returns a LinkService. The store and members are required.
func NewLinks(d LinkDeps) (*LinkService, error) {
	if d.Store == nil || d.Members == nil {
		return nil, errors.New("share link service: store and members are required")
	}
	tok := d.Token
	if tok == nil {
		tok = domain.NewToken
	}
	return &LinkService{links: domain.NewLinks(d.Store, tok, d.Catalog, d.Members), members: d.Members, pictures: d.Pictures}, nil
}

// Make makes a link to recipe id of the Caller's household, expiring 30 days
// from now (sharing.Links.Make).
func (s *LinkService) Make(ctx context.Context, c Caller, id int64) (ShareLink, error) {
	ctx, err := caller.Enter(ctx, s.members, c)
	if err != nil {
		return ShareLink{}, err
	}
	return s.links.Make(ctx, id)
}

// List lists the live links of recipe id of the Caller's household.
func (s *LinkService) List(ctx context.Context, c Caller, id int64) ([]ShareLink, error) {
	ctx, err := caller.Enter(ctx, s.members, c)
	if err != nil {
		return nil, err
	}
	return s.links.List(ctx, id)
}

// Revoke revokes link id of the Caller's household, whoever made it.
func (s *LinkService) Revoke(ctx context.Context, c Caller, id int64) error {
	ctx, err := caller.Enter(ctx, s.members, c)
	if err != nil {
		return err
	}
	return s.links.Revoke(ctx, id)
}

// Resolve finds the recipe a live token names. An unknown, a revoked and an
// expired token, and one of a suspended household, are ErrNotFound alike. It
// checks no Caller.
func (s *LinkService) Resolve(ctx context.Context, token string) (SharedRecipe, error) {
	return s.links.Resolve(ctx, token)
}

// Read reads the recipe a live token names, as it is now, for a viewer who may
// have no identity: without the household's rating, origin, notes, made-it log,
// revisions, proposals and links, none of which are read. An unknown, a revoked
// and an expired token, and one of a suspended household, are ErrNotFound
// alike.
func (s *LinkService) Read(ctx context.Context, token string) (Shared, error) {
	return s.links.Read(ctx, token)
}

// PictureKey is the object key of the picture of the recipe a live token names,
// and whether it has one. The caller serves the bytes under the share's own
// path; the recipe's private picture route stays private. A token that is not
// live is ErrNotFound.
func (s *LinkService) PictureKey(ctx context.Context, token string) (string, bool, error) {
	link, err := s.links.Resolve(ctx, token)
	if err != nil {
		return "", false, err
	}
	if s.pictures == nil {
		return "", false, nil
	}
	return s.pictures.Key(household.WithContext(ctx, household.Household{ID: link.HouseholdID}), link.RecipeID)
}

// Thumbnail is the stored preview image of the video of the recipe a live token
// names (ADR-00021), served by the caller under the share's own path. A token
// that is not live, a recipe with no video and a video with no stored image are
// ErrNotFound alike.
func (s *LinkService) Thumbnail(ctx context.Context, token string) (Thumbnail, error) {
	return s.links.Thumbnail(ctx, token)
}

// Thumbnail is a stored video preview image (store.Thumbnail).
type Thumbnail = store.Thumbnail

// Add adds the recipe a live token names to the Caller's household, as it is now,
// and returns the new recipe's id. It copies as accepting a household share does
// and carries nothing of the sender's notes, revisions, made-it log or rating;
// the recipe records who it came from. Adding again makes another copy. A
// Caller of the recipe's own household is refused, store.ErrInvalid, so a
// recipe is never duplicated into the household that has it.
func (s *LinkService) Add(ctx context.Context, c Caller, token string) (int64, error) {
	ctx, err := caller.Enter(ctx, s.members, c)
	if err != nil {
		return 0, err
	}
	return s.links.Add(ctx, token)
}
