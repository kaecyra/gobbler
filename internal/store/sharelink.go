package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/store/storedb"
)

// A share link (ADR-00060) lets anyone holding its token read one recipe as it
// is now, until the link expires or a member revokes it. The token is the
// link's only secret, so it is looked up by exact match and nothing else about
// the link is. The token itself is drawn by the caller (internal/sharing);
// the store keeps it and enforces that it is unique.

const (
	// ShareLinkLife is how long a link lives, counted from when it is made. It
	// is fixed then and never extended.
	ShareLinkLife = 30 * 24 * time.Hour
	// ShareTokenLength is the length of a share token (ADR-00060).
	ShareTokenLength = 22
)

// ErrShareTokenTaken is returned by MakeShareLink when the token is already
// the token of another link, revoked and expired ones included.
var ErrShareTokenTaken = errors.New("share token already in use")

// ShareLink is a live link of a recipe, as its page lists it.
type ShareLink struct {
	ID        int64
	RecipeID  int64
	Token     string
	CreatedBy string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// SharedRecipe is what a live token names: the recipe and its household, and
// who made the link and when it lapses. It carries nothing else of the
// household.
type SharedRecipe struct {
	LinkID      int64
	HouseholdID int64
	RecipeID    int64
	CreatedBy   string
	ExpiresAt   time.Time
}

// MakeShareLink makes a link to recipe id of the request's household with the
// given token, made by the verified person on the context, expiring
// ShareLinkLife from now. A recipe of another household is ErrNotFound, a token
// of the wrong length is ErrInvalid, and a token already used is
// ErrShareTokenTaken.
func (s *Store) MakeShareLink(ctx context.Context, id int64, token string) (ShareLink, error) {
	who, err := identity(ctx)
	if err != nil {
		return ShareLink{}, err
	}
	hid, err := scope(ctx)
	if err != nil {
		return ShareLink{}, err
	}
	if len(token) != ShareTokenLength {
		return ShareLink{}, fmt.Errorf("%w: a share token is %d characters", ErrInvalid, ShareTokenLength)
	}
	made := s.now().UTC()
	link := ShareLink{RecipeID: id, Token: token, CreatedBy: who, CreatedAt: made, ExpiresAt: made.Add(ShareLinkLife)}
	err = s.withTx(ctx, func(q *storedb.Queries) error {
		if err := lockRecipe(ctx, q, hid, id); err != nil {
			return err
		}
		link.ID, err = q.InsertShareLink(ctx, storedb.InsertShareLinkParams{
			HouseholdID: hid, RecipeID: id, Token: token, CreatedBy: who,
			CreatedAt: formatTime(link.CreatedAt), ExpiresAt: formatTime(link.ExpiresAt),
		})
		if err != nil {
			return db.WrapWrite(fmt.Sprintf("make a share link for recipe %d", id), err, ErrShareTokenTaken, db.ConstraintUnique)
		}
		return nil
	})
	if err != nil {
		return ShareLink{}, err
	}
	return link, nil
}

// ShareLinks lists the live links of recipe id of the request's household,
// oldest first: neither revoked nor expired. A recipe of another household is
// ErrNotFound.
func (s *Store) ShareLinks(ctx context.Context, id int64) ([]ShareLink, error) {
	hid, err := scope(ctx)
	if err != nil {
		return nil, err
	}
	var out []ShareLink
	err = s.read(ctx, func(q *storedb.Queries) error {
		if _, err := loadInfo(ctx, q, hid, id); err != nil {
			return err
		}
		rows, err := q.ListShareLinks(ctx, storedb.ListShareLinksParams{HouseholdID: hid, RecipeID: id})
		if err != nil {
			return readErr(fmt.Sprintf("share links of recipe %d", id), err)
		}
		now := s.now()
		for _, r := range rows {
			l, err := shareLinkFromRow(r.ID, r.RecipeID, r.Token, r.CreatedBy, r.CreatedAt, r.ExpiresAt)
			if err != nil {
				return err
			}
			if live(l.ExpiresAt, now) {
				out = append(out, l)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeShareLink revokes link id of the request's household, for any member.
// Other links of the same recipe are untouched. A link that is not the
// household's, or is already revoked or expired, is ErrNotFound.
func (s *Store) RevokeShareLink(ctx context.Context, id int64) error {
	if _, err := identity(ctx); err != nil {
		return err
	}
	hid, err := scope(ctx)
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(q *storedb.Queries) error {
		row, err := q.GetShareLink(ctx, storedb.GetShareLinkParams{ID: id, HouseholdID: hid})
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: share link %d", ErrNotFound, id)
		}
		if err != nil {
			return readErr(fmt.Sprintf("share link %d", id), err)
		}
		exp, err := parseTime(row.ExpiresAt)
		if err != nil {
			return err
		}
		if row.RevokedAt.Valid || !live(exp, s.now()) {
			return fmt.Errorf("%w: share link %d", ErrNotFound, id)
		}
		n, err := q.RevokeShareLink(ctx, storedb.RevokeShareLinkParams{
			ID: id, HouseholdID: hid, RevokedAt: sql.NullString{String: s.stamp(), Valid: true},
		})
		if err != nil {
			return fmt.Errorf("revoke share link %d: %w", id, err)
		}
		if n == 0 {
			return fmt.Errorf("%w: share link %d", ErrNotFound, id)
		}
		return nil
	})
}

// ResolveShareLink finds what a live token names. It needs neither an identity
// nor a household: the token is the whole credential. A token that is unknown,
// revoked or expired is ErrNotFound alike, so the caller cannot tell them
// apart.
func (s *Store) ResolveShareLink(ctx context.Context, token string) (SharedRecipe, error) {
	var out SharedRecipe
	err := s.read(ctx, func(q *storedb.Queries) error {
		row, err := q.ResolveShareLink(ctx, token)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return readErr("share link", err)
		}
		exp, err := parseTime(row.ExpiresAt)
		if err != nil {
			return err
		}
		if row.RevokedAt.Valid || !live(exp, s.now()) {
			return ErrNotFound
		}
		out = SharedRecipe{LinkID: row.ID, HouseholdID: row.HouseholdID, RecipeID: row.RecipeID, CreatedBy: row.CreatedBy, ExpiresAt: exp}
		return nil
	})
	if err != nil {
		return SharedRecipe{}, err
	}
	return out, nil
}

// live reports whether a link that expires at exp still serves at now.
func live(exp, now time.Time) bool { return now.Before(exp) }

func shareLinkFromRow(id, recipeID int64, token, by, created, expires string) (ShareLink, error) {
	c, err := parseTime(created)
	if err != nil {
		return ShareLink{}, err
	}
	e, err := parseTime(expires)
	if err != nil {
		return ShareLink{}, err
	}
	return ShareLink{ID: id, RecipeID: recipeID, Token: token, CreatedBy: by, CreatedAt: c, ExpiresAt: e}, nil
}
