package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/store/storedb"
)

// A recipe share (ADR-00018, Sharing) is a copy of a recipe sent to another
// household. The recipe_shares row holds the document and the source snapshots
// as they were when it was sent, in a form of their own (shareDoc), so nothing
// in it points at a row of the sender: no recipe id, and no id of an ingredient
// in the sender's overlay. A line that used such an ingredient carries its name
// instead, and the recipient matches that against its own catalog when it
// accepts. Ids of the central catalog, units and equipment are the same in
// every household and are kept.

// shareDoc is the stored form of a shared recipe document.
type shareDoc struct {
	Recipe docRecipe `json:"recipe"`
	// Names holds the name of the ingredient of each line that used one of the
	// sender's own overlay entries, keyed by lineKey. Such a line has no
	// ingredient id in Recipe.
	Names map[string]string `json:"names,omitempty"`
}

// shareSnapshot is one source snapshot in a share, byte for byte.
type shareSnapshot struct {
	Kind    string `json:"kind"`
	Content []byte `json:"content"`
}

func lineKey(component, line int) string {
	return strconv.Itoa(component) + "." + strconv.Itoa(line)
}

// ShareOffer is a share in the recipient household's inbox. It carries what the
// household may see before it accepts: the name of the sending household, when
// it was sent and what the recipe is called.
type ShareOffer struct {
	ID         int64
	SenderName string
	SentAt     time.Time
	RecipeName string
	// Ingredients are the names, in reading order and without repeats, that
	// AcceptShare resolves in the recipient's catalog: the ingredients that
	// were entries of the sender's overlay.
	Ingredients []string
}

// SendShare sends a copy of recipe id of the request's household to the
// household recipientID and returns the share's id. The copy is the recipe as
// it is now, with its source snapshots; notes, revisions, the made-it log and
// the rating stay behind. Sending again sends another copy. A recipe of another
// household is ErrNotFound. That the recipient exists is the caller's check; a
// recipient that is the sender is ErrInvalid.
func (s *Store) SendShare(ctx context.Context, id, recipientID int64) (int64, error) {
	who, err := identity(ctx)
	if err != nil {
		return 0, err
	}
	hid, err := scope(ctx)
	if err != nil {
		return 0, err
	}
	if recipientID == hid {
		return 0, fmt.Errorf("%w: a recipe cannot be shared with its own household", ErrInvalid)
	}
	var shareID int64
	err = s.withTx(ctx, func(q *storedb.Queries) error {
		if err := lockRecipe(ctx, q, hid, id); err != nil {
			return err
		}
		units, err := loadUnits(ctx, q)
		if err != nil {
			return err
		}
		r, err := loadDocument(ctx, q, hid, id, units)
		if err != nil {
			return err
		}
		doc, err := portableDocument(ctx, q, hid, r, units)
		if err != nil {
			return fmt.Errorf("share recipe %d: %w", id, err)
		}
		body, err := json.Marshal(doc)
		if err != nil {
			return fmt.Errorf("encode share of recipe %d: %w", id, err)
		}
		snaps, err := shareSnapshots(ctx, q, hid, id)
		if err != nil {
			return err
		}
		shareID, err = q.InsertRecipeShare(ctx, storedb.InsertRecipeShareParams{
			SenderHouseholdID: hid, RecipientHouseholdID: recipientID, SentBy: who,
			RecipeDocument: string(body), SourceSnapshot: snaps, CreatedAt: s.stamp(),
		})
		if err != nil {
			return wrapWrite(fmt.Sprintf("send recipe %d", id), err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return shareID, nil
}

// portableDocument turns r into its shared form: no rating (the sender's
// opinion), and no id of an ingredient the sender's household owns.
func portableDocument(ctx context.Context, q *storedb.Queries, hid int64, r recipe.Recipe, units *unitTable) (shareDoc, error) {
	body, err := encodeDocument(r, units)
	if err != nil {
		return shareDoc{}, err
	}
	d, err := decodeDocument(body)
	if err != nil {
		return shareDoc{}, err
	}
	d.Rating = nil
	doc := shareDoc{Recipe: d}
	for ci := range d.Components {
		for li := range d.Components[ci].Lines {
			l := &d.Components[ci].Lines[li]
			if l.Ingredient == 0 {
				continue
			}
			row, err := q.ShareIngredient(ctx, storedb.ShareIngredientParams{ID: l.Ingredient, Scope: sql.NullInt64{Int64: hid, Valid: true}})
			if errors.Is(err, sql.ErrNoRows) {
				return shareDoc{}, fmt.Errorf("%w: ingredient %d of the recipe is not in the catalog", ErrCorrupt, l.Ingredient)
			}
			if err != nil {
				return shareDoc{}, readErr(fmt.Sprintf("ingredient %d", l.Ingredient), err)
			}
			if !row.HouseholdID.Valid {
				continue
			}
			if doc.Names == nil {
				doc.Names = map[string]string{}
			}
			doc.Names[lineKey(ci, li)] = row.Name
			l.Ingredient = 0
		}
	}
	return doc, nil
}

// shareSnapshots returns the source snapshots of recipe id in the column form,
// or NULL when it has none.
func shareSnapshots(ctx context.Context, q *storedb.Queries, hid, id int64) (sql.NullString, error) {
	rows, err := q.ListSnapshots(ctx, storedb.ListSnapshotsParams{RecipeID: nullID(id), HouseholdID: hid})
	if err != nil {
		return sql.NullString{}, readErr(fmt.Sprintf("snapshots of recipe %d", id), err)
	}
	if len(rows) == 0 {
		return sql.NullString{}, nil
	}
	// Every snapshot, the original first: a re-imported recipe has more than
	// one of a kind (ADR-00042).
	snaps := make([]shareSnapshot, 0, len(rows))
	for _, row := range rows {
		snaps = append(snaps, shareSnapshot{Kind: row.Kind, Content: row.Content})
	}
	body, err := json.Marshal(snaps)
	if err != nil {
		return sql.NullString{}, fmt.Errorf("encode snapshots of recipe %d: %w", id, err)
	}
	return sql.NullString{String: string(body), Valid: true}, nil
}

// PendingShares returns the shares waiting for the request's household, oldest
// first. Another household's shares are never in it.
func (s *Store) PendingShares(ctx context.Context) ([]ShareOffer, error) {
	hid, err := scope(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListPendingShares(ctx, hid)
	if err != nil {
		return nil, readErr("pending shares", err)
	}
	out := make([]ShareOffer, 0, len(rows))
	for _, r := range rows {
		o, err := offerOf(r.ID, r.RecipeDocument, r.SenderName, r.CreatedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// PendingShare returns share id if it is addressed to the request's household
// and still pending, or ErrNotFound. A share of another household, one already
// resolved and one that does not exist are the same answer.
func (s *Store) PendingShare(ctx context.Context, id int64) (ShareOffer, error) {
	hid, err := scope(ctx)
	if err != nil {
		return ShareOffer{}, err
	}
	row, err := s.q.GetShare(ctx, storedb.GetShareParams{ID: id, HouseholdID: hid})
	if errors.Is(err, sql.ErrNoRows) || (err == nil && row.Status != shareStatusPending) {
		return ShareOffer{}, fmt.Errorf("%w: share %d", ErrNotFound, id)
	}
	if err != nil {
		return ShareOffer{}, readErr(fmt.Sprintf("share %d", id), err)
	}
	return offerOf(row.ID, row.RecipeDocument, row.SenderName, row.CreatedAt)
}

const (
	shareStatusPending  = "pending"
	shareStatusAccepted = "accepted"
	shareStatusDeclined = "declined"
)

func offerOf(id int64, document, sender, created string) (ShareOffer, error) {
	var doc shareDoc
	if err := json.Unmarshal([]byte(document), &doc); err != nil {
		return ShareOffer{}, fmt.Errorf("%w: share %d document: %w", ErrCorrupt, id, err)
	}
	at, err := parseTime(created)
	if err != nil {
		return ShareOffer{}, err
	}
	o := ShareOffer{ID: id, SenderName: sender, SentAt: at, RecipeName: doc.Recipe.Name}
	seen := map[string]bool{}
	for ci, c := range doc.Recipe.Components {
		for li := range c.Lines {
			if name, ok := doc.Names[lineKey(ci, li)]; ok && !seen[name] {
				seen[name] = true
				o.Ingredients = append(o.Ingredients, name)
			}
		}
	}
	return o, nil
}

// ResolveIngredient finds or creates, in the accepting household's catalog, the
// ingredient a shared line names, and returns its id. AcceptShare calls it on
// the accept transaction tx, after the share is claimed, so anything it writes
// is rolled back with the accept.
type ResolveIngredient func(ctx context.Context, tx *sql.Tx, name string) (int64, error)

// AcceptShare turns share id into a recipe of the request's household and
// returns its id. The recipe is independent of the sender's: the document and
// the source snapshots as sent, a new version 1, no notes, revisions, made-it
// log or rating, and its origin (recipe.SharedFrom) recording who sent it, the
// sending household's name and the time. Each name in ShareOffer.Ingredients is resolved through resolve to an
// ingredient of this household's catalog (central or its own overlay); an id
// the household cannot see, or a resolve error, fails the call. Everything
// happens in one transaction that starts by claiming the share, so a share that
// is not pending for this household is ErrNotFound before resolve runs, it can
// be accepted only once, and a failed accept changes nothing, catalog entries
// included.
func (s *Store) AcceptShare(ctx context.Context, id int64, resolve ResolveIngredient) (int64, error) {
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
		// The claim is the first statement so that only one of two concurrent
		// accepts affects the row; the loser sees no pending share and stops
		// before importing anything. The write lock is already held from begin.
		now := s.stamp()
		if err := resolveShare(ctx, q, hid, id, shareStatusAccepted, now); err != nil {
			return err
		}
		row, err := q.GetShare(ctx, storedb.GetShareParams{ID: id, HouseholdID: hid})
		if err != nil {
			return readErr(fmt.Sprintf("share %d", id), err)
		}
		var doc shareDoc
		if err := json.Unmarshal([]byte(row.RecipeDocument), &doc); err != nil {
			return fmt.Errorf("%w: share %d document: %w", ErrCorrupt, id, err)
		}
		// The sender's display name is the one they chose; with none, their
		// household's name stands in, never the email (ADR-00060).
		name := row.SenderDisplay
		if name == "" {
			name = row.SenderName
		}
		recipeID, err = s.copyShared(ctx, q, tx, hid, who, copyOf{
			doc: doc, snapshots: row.SourceSnapshot, by: name, household: row.SenderName, at: now,
			what: fmt.Sprintf("share %d", id), resolve: resolve,
		})
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return recipeID, nil
}

// copyOf is a recipe on its way into a household by a share, from either door:
// a household share's stored document, or a share link's live one. It names the
// sender as they were at that moment (ADR-00060).
type copyOf struct {
	doc       shareDoc
	snapshots sql.NullString
	// by is the sender's display name, their household's name when they set
	// none, and household is that household's name. at is the stored time.
	by, household, at string
	// what names the source in an error, such as "share 7".
	what    string
	resolve ResolveIngredient
}

// copyShared makes c a new recipe of household hid, made by who, and returns its
// id: each line that named an ingredient of the sender's own overlay is resolved
// through c.resolve to one of this household's catalog, the document and the
// source snapshots are stored as version 1, and the origin columns record who it
// came from. It runs on the caller's transaction, so a failure leaves nothing
// behind. AcceptShare and AddSharedRecipe both end here, so the two doors copy
// alike.
func (s *Store) copyShared(ctx context.Context, q *storedb.Queries, tx *sql.Tx, hid int64, who string, c copyOf) (int64, error) {
	doc := c.doc
	resolved := map[string]int64{}
	for ci := range doc.Recipe.Components {
		for li := range doc.Recipe.Components[ci].Lines {
			name, ok := doc.Names[lineKey(ci, li)]
			if !ok {
				continue
			}
			ing, ok := resolved[name]
			if !ok {
				var err error
				if ing, err = c.resolve(ctx, tx, name); err != nil {
					return 0, fmt.Errorf("accept %s: resolve ingredient %q: %w", c.what, name, err)
				}
				resolved[name] = ing
			}
			if ing == 0 {
				return 0, fmt.Errorf("accept %s: no ingredient for %q: %w", c.what, name, ErrUnknownReference)
			}
			doc.Recipe.Components[ci].Lines[li].Ingredient = ing
		}
	}
	units, err := loadUnits(ctx, q)
	if err != nil {
		return 0, err
	}
	r, err := doc.Recipe.toRecipe(units)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", c.what, err)
	}
	if err := r.Validate(); err != nil {
		return 0, fmt.Errorf("validate shared recipe of %s: %w", c.what, err)
	}
	recipeID, err := s.insertRecipe(ctx, q, hid, r, nil, who)
	if err != nil {
		return 0, err
	}
	if err := s.insertSharedSnapshots(ctx, q, hid, recipeID, c.snapshots, who); err != nil {
		return 0, err
	}
	if err := q.SetRecipeOrigin(ctx, storedb.SetRecipeOriginParams{
		SharedByName:      sql.NullString{String: c.by, Valid: true},
		SharedByHousehold: sql.NullString{String: c.household, Valid: true},
		SharedAt:          sql.NullString{String: c.at, Valid: true},
		ID:                recipeID, HouseholdID: hid,
	}); err != nil {
		return 0, wrapWrite("record where the shared recipe came from", err)
	}
	return recipeID, nil
}

func (s *Store) insertSharedSnapshots(ctx context.Context, q *storedb.Queries, hid, recipeID int64, column sql.NullString, who string) error {
	if !column.Valid {
		return nil
	}
	var snaps []shareSnapshot
	if err := json.Unmarshal([]byte(column.String), &snaps); err != nil {
		return fmt.Errorf("%w: share snapshots: %w", ErrCorrupt, err)
	}
	for _, sn := range snaps {
		// A share carries every snapshot of the recipe it copies, so a kind
		// may repeat (ADR-00042) and AddSnapshot's one-per-kind check is not
		// applied.
		if !SnapshotKind(sn.Kind).Valid() {
			return fmt.Errorf("%w: share snapshot kind %q", ErrCorrupt, sn.Kind)
		}
		if err := s.writeSnapshot(ctx, q, hid, recipeID, SnapshotInput{Kind: SnapshotKind(sn.Kind), Content: sn.Content}, who); err != nil {
			return fmt.Errorf("copy shared snapshot: %w", err)
		}
	}
	return nil
}

// DeclineShare declines share id of the request's household. Nothing enters the
// household's recipes. A share that is not pending for it is ErrNotFound.
func (s *Store) DeclineShare(ctx context.Context, id int64) error {
	if _, err := identity(ctx); err != nil {
		return err
	}
	hid, err := scope(ctx)
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(q *storedb.Queries) error {
		return resolveShare(ctx, q, hid, id, shareStatusDeclined, s.stamp())
	})
}

func resolveShare(ctx context.Context, q *storedb.Queries, hid, id int64, status, at string) error {
	n, err := q.ResolveShare(ctx, storedb.ResolveShareParams{
		Status: status, ResolvedAt: sql.NullString{String: at, Valid: true}, ID: id, HouseholdID: hid,
	})
	if err != nil {
		return fmt.Errorf("resolve share %d: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: share %d", ErrNotFound, id)
	}
	return nil
}
