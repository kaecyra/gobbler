package sharing

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/kaecyra/gobbler/internal/randcode"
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
}

// TokenSource draws a new share token: 22 characters of base62 from a
// cryptographically secure source (ADR-00060).
type TokenSource func() (string, error)

// NewToken draws a share token from the operating system's secure source:
// store.ShareTokenLength base62 characters, about 131 bits (ADR-00060).
func NewToken() (string, error) {
	tok, err := randcode.New(rand.Reader, store.ShareTokenLength)
	if err != nil {
		return "", fmt.Errorf("draw a share token: %w", err)
	}
	return tok, nil
}

// Links makes, lists, revokes and resolves share links (ADR-00060). Making,
// listing and revoking act for the household on the request context;
// resolving acts for no household, because the token is the whole credential.
type Links struct {
	store LinkStore
	token TokenSource
}

// NewLinks returns Links over s, drawing tokens from t.
func NewLinks(s LinkStore, t TokenSource) *Links { return &Links{store: s, token: t} }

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
// expired token are store.ErrNotFound alike.
func (l *Links) Resolve(ctx context.Context, token string) (store.SharedRecipe, error) {
	return l.store.ResolveShareLink(ctx, token)
}
