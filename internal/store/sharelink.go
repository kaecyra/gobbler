package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/recipe"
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
		var err error
		out, err = s.liveLink(ctx, q, token)
		return err
	})
	if err != nil {
		return SharedRecipe{}, err
	}
	return out, nil
}

// liveLink is ResolveShareLink on a query handle, so a read or a write can
// resolve the token in its own transaction.
func (s *Store) liveLink(ctx context.Context, q *storedb.Queries, token string) (SharedRecipe, error) {
	row, err := q.ResolveShareLink(ctx, token)
	if errors.Is(err, sql.ErrNoRows) {
		return SharedRecipe{}, ErrNotFound
	}
	if err != nil {
		return SharedRecipe{}, readErr("share link", err)
	}
	exp, err := parseTime(row.ExpiresAt)
	if err != nil {
		return SharedRecipe{}, err
	}
	if row.RevokedAt.Valid || !live(exp, s.now()) {
		return SharedRecipe{}, ErrNotFound
	}
	return SharedRecipe{LinkID: row.ID, HouseholdID: row.HouseholdID, RecipeID: row.RecipeID, CreatedBy: row.CreatedBy, ExpiresAt: exp}, nil
}

// SharedRead is what the public page of a live link shows: the link, the
// recipe's document as it is now and the name of the household that shared it.
// The document has no rating and no origin, which are the household's own; the
// notes, the made-it log, the revisions and the proposals are never read.
type SharedRead struct {
	Link      SharedRecipe
	Recipe    recipe.Recipe
	Household string
	// HasThumbnail says the preview image of the recipe's video is stored, so
	// the page shows it from SharedThumbnail (ADR-00021).
	HasThumbnail bool
}

// ReadShared reads the recipe a live token names, for a viewer with no identity
// and no household. Everything is read in the household the token names and in
// no other. An unknown, revoked or expired token is ErrNotFound alike.
func (s *Store) ReadShared(ctx context.Context, token string) (SharedRead, error) {
	var out SharedRead
	err := s.read(ctx, func(q *storedb.Queries) error {
		link, err := s.liveLink(ctx, q, token)
		if err != nil {
			return err
		}
		units, err := loadUnits(ctx, q)
		if err != nil {
			return err
		}
		r, err := loadDocument(ctx, q, link.HouseholdID, link.RecipeID, units)
		if err != nil {
			return err
		}
		// The rating is the household's opinion, and an origin is the
		// household's own history: neither belongs to a stranger.
		r.Rating, r.SharedFrom = nil, nil
		who, err := q.SharedOrigin(ctx, storedb.SharedOriginParams{Email: link.CreatedBy, HouseholdID: link.HouseholdID})
		if err != nil {
			return readErr("household of a share link", err)
		}
		out = SharedRead{Link: link, Recipe: r, Household: who.HouseholdName}
		if r.VideoID != "" {
			if out.HasThumbnail, err = q.HasVideoThumbnail(ctx, r.VideoID); err != nil {
				return readErr(fmt.Sprintf("thumbnail of video %s", r.VideoID), err)
			}
		}
		return nil
	})
	if err != nil {
		return SharedRead{}, err
	}
	return out, nil
}

// SharedThumbnail returns the stored preview image of the video of the recipe a
// live token names, as Thumbnail does for a household's own recipe: through the
// recipe, never by video ID. A token that is not live, a recipe with no video and
// a video with no stored image are all ErrNotFound.
func (s *Store) SharedThumbnail(ctx context.Context, token string) (Thumbnail, error) {
	var out Thumbnail
	err := s.read(ctx, func(q *storedb.Queries) error {
		link, err := s.liveLink(ctx, q, token)
		if err != nil {
			return err
		}
		row, err := q.GetRecipeThumbnail(ctx, storedb.GetRecipeThumbnailParams{ID: link.RecipeID, HouseholdID: link.HouseholdID})
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: shared recipe", ErrNoThumbnail)
		}
		if err != nil {
			return readErr("thumbnail of a shared recipe", err)
		}
		out = Thumbnail{Content: row.Content, ContentType: row.ContentType}
		return nil
	})
	if err != nil {
		return Thumbnail{}, err
	}
	return out, nil
}

// AddSharedRecipe copies the recipe a live token names, as it is now, into the
// request's household and returns the new recipe's id. It copies as accepting a
// household share does (copyShared): the document and the source snapshots, with
// ingredient lines the sender's overlay owned matched through resolve in this
// household's catalog; nothing of the sender's notes, revisions, made-it log or
// rating comes along. The origin records the link maker's display name, their
// household's name when they set none, the household's name and now. Adding
// again makes another copy. A token that is not live is ErrNotFound; a link of
// the request's own household is ErrInvalid, since it would duplicate the
// household's own recipe.
func (s *Store) AddSharedRecipe(ctx context.Context, token string, resolve ResolveIngredient) (int64, error) {
	who, err := identity(ctx)
	if err != nil {
		return 0, err
	}
	hid, err := scope(ctx)
	if err != nil {
		return 0, err
	}
	var recipeID int64
	err = db.WithTx(ctx, s.db, s.q, func(q *storedb.Queries, tx *sql.Tx) error {
		link, err := s.liveLink(ctx, q, token)
		if err != nil {
			return err
		}
		if link.HouseholdID == hid {
			return fmt.Errorf("%w: a recipe cannot be added to its own household", ErrInvalid)
		}
		units, err := loadUnits(ctx, q)
		if err != nil {
			return err
		}
		r, err := loadDocument(ctx, q, link.HouseholdID, link.RecipeID, units)
		if err != nil {
			return err
		}
		doc, err := portableDocument(ctx, q, link.HouseholdID, r, units)
		if err != nil {
			return fmt.Errorf("add shared recipe %d: %w", link.RecipeID, err)
		}
		snaps, err := shareSnapshots(ctx, q, link.HouseholdID, link.RecipeID)
		if err != nil {
			return err
		}
		from, err := q.SharedOrigin(ctx, storedb.SharedOriginParams{Email: link.CreatedBy, HouseholdID: link.HouseholdID})
		if err != nil {
			return readErr("household of a share link", err)
		}
		// Their chosen display name; with none, their household's name stands
		// in, never the email (ADR-00060).
		name := from.DisplayName
		if name == "" {
			name = from.HouseholdName
		}
		recipeID, err = s.copyShared(ctx, q, tx, hid, who, copyOf{
			doc: doc, snapshots: snaps, by: name, household: from.HouseholdName, at: s.stamp(),
			what: fmt.Sprintf("share link %d", link.LinkID), resolve: resolve,
		})
		return err
	})
	if err != nil {
		return 0, err
	}
	return recipeID, nil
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
