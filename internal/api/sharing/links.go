package sharing

import (
	"context"
	"errors"

	"github.com/kaecyra/gobbler/internal/api/caller"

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

// LinkDeps is what LinkService is built from. A nil Token draws from the
// operating system's secure source (sharing.NewToken); a test sets its own.
type LinkDeps struct {
	Store   LinkStore
	Token   TokenSource
	Members Members
}

// LinkService makes, lists, revokes and resolves share links (ADR-00060).
// Make, List and Revoke follow the Service pattern: they refuse a Caller that
// is not a member of the household with ErrNotMember, and act for that
// household only, so a member of another household finds a recipe or a link
// ErrNotFound. Resolve takes no Caller: the token is the credential of the
// public shared page. It is safe for concurrent use.
type LinkService struct {
	links   *domain.Links
	members Members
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
	return &LinkService{links: domain.NewLinks(d.Store, tok), members: d.Members}, nil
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
// expired token are ErrNotFound alike. It checks no Caller.
func (s *LinkService) Resolve(ctx context.Context, token string) (SharedRecipe, error) {
	return s.links.Resolve(ctx, token)
}
