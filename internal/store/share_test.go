package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/db/dbtest"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
)

// shareFixture is household A (testHouseholdID) with a recipe that uses one
// central ingredient and one ingredient of A's own overlay, a note, a made-it
// entry, a rating and a source snapshot, plus household B to send it to.
type shareFixture struct {
	s       *Store
	d       *sql.DB
	cat     *catalog.Store
	a, b    context.Context
	recipe  int64
	central int64 // a central ingredient, used by the recipe
	own     int64 // an ingredient in A's overlay, used by the recipe
}

const ownName = "zz sender only fruit"

func newShareFixture(t *testing.T) shareFixture {
	t.Helper()
	s, d := newTestStore(t)
	f := shareFixture{s: s, d: d, cat: catalog.New(d), a: authedCtx(t), b: otherCtx(t)}
	central, err := f.cat.CreateIngredient(context.Background(), catalog.Ingredient{Name: "zz central salt", Aisle: "test", Reviewed: true})
	if err != nil {
		t.Fatal(err)
	}
	own, err := f.cat.CreateIngredient(f.a, catalog.Ingredient{Name: ownName, Aisle: "test", Aliases: []string{"zz sender alias"}})
	if err != nil {
		t.Fatal(err)
	}
	f.central, f.own = central.ID, own.ID
	r := recipe.Recipe{
		Name:   "Shared Stew",
		Rating: ptr(5),
		Tags:   []string{"supper"},
		Components: []recipe.Component{{
			Lines: []recipe.IngredientLine{
				{Amount: quantity.Amount{Qty: qty(t, "1"), Unit: quantity.MustUnit("cup")}, Ingredient: recipe.IngredientID(central.ID), Rule: quantity.RuleLinear, Raw: "1 cup salt"},
				{Amount: quantity.Amount{Qty: qty(t, "2")}, Ingredient: recipe.IngredientID(own.ID), Rule: quantity.RuleLinear, Raw: "2 sender only fruit"},
				{Amount: quantity.Amount{Qty: qty(t, "3")}, Ingredient: recipe.IngredientID(own.ID), Rule: quantity.RuleLinear, Raw: "3 more sender only fruit"},
			},
			Steps: []recipe.Step{{ID: "s1", Text: "Stew it."}},
		}},
	}
	f.recipe, err = s.CreateWithSnapshots(f.a, r,
		SnapshotInput{Kind: SnapshotHTML, Content: []byte("<html>original \x00\xff bytes</html>")},
		SnapshotInput{Kind: SnapshotText, Content: []byte("pasted text")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNote(f.a, f.recipe, "sender's private note", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMadeIt(f.a, f.recipe, MadeIt{Comment: "sender's private comment"}); err != nil {
		t.Fatal(err)
	}
	edited := r
	edited.Description = "edited once so a revision exists"
	if err := s.Update(f.a, f.recipe, edited); err != nil {
		t.Fatal(err)
	}
	return f
}

// send sends the fixture's recipe from A to B and returns the share id.
func (f shareFixture) send(t *testing.T) int64 {
	t.Helper()
	id, err := f.s.SendShare(f.a, f.recipe, otherHouseholdID)
	if err != nil {
		t.Fatalf("SendShare: %v", err)
	}
	return id
}

// bFruit is the ingredient B's catalog resolves the sender's overlay name to.
func (f shareFixture) bFruit(t *testing.T) int64 {
	t.Helper()
	in, err := f.cat.CreateIngredient(f.b, catalog.Ingredient{Name: "zz recipient fruit", Aisle: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return in.ID
}

func TestShareReachesOnlyTheRecipientAndOnlyAsAnOffer(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)

	// A itself has no inbox entry; B has the offer, described without ids.
	if got, err := f.s.PendingShares(f.a); err != nil || len(got) != 0 {
		t.Fatalf("sender's inbox = %v, %v; want empty", got, err)
	}
	offers, err := f.s.PendingShares(f.b)
	if err != nil || len(offers) != 1 {
		t.Fatalf("recipient's inbox = %v, %v; want one offer", offers, err)
	}
	o := offers[0]
	if o.ID != id || o.SenderName != "Household 1" || o.RecipeName != "Shared Stew" {
		t.Errorf("offer = %+v", o)
	}
	if len(o.Ingredients) != 1 || o.Ingredients[0] != ownName {
		t.Errorf("names to resolve = %v, want the overlay name once", o.Ingredients)
	}
	// Nothing entered B's recipes before it accepted.
	if all, err := f.s.Search(f.b, SearchQuery{}); err != nil || len(all) != 0 {
		t.Errorf("recipient's recipes before accepting = %d (%v), want 0", len(all), err)
	}
}

func TestAcceptedShareIsAnIndependentCopyWithoutTheSendersPrivateData(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)
	fruit := f.bFruit(t)

	copyID, err := f.s.AcceptShare(f.b, id, fixed(map[string]int64{ownName: fruit}))
	if err != nil {
		t.Fatalf("AcceptShare: %v", err)
	}

	got, err := f.s.Get(f.b, copyID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Shared Stew" || got.Rating != nil || len(got.Tags) != 1 {
		t.Errorf("copy = name %q rating %v tags %v; want the document without the rating", got.Name, got.Rating, got.Tags)
	}
	lines := got.Components[0].Lines
	if int64(lines[0].Ingredient) != f.central {
		t.Errorf("central line points at %d, want the central entry %d", lines[0].Ingredient, f.central)
	}
	for _, i := range []int{1, 2} {
		if int64(lines[i].Ingredient) != fruit || lines[i].Ingredient == recipe.IngredientID(f.own) {
			t.Errorf("overlay line %d points at %d, want the recipient's %d and never the sender's %d", i, lines[i].Ingredient, fruit, f.own)
		}
	}
	if lines[1].Raw != "2 sender only fruit" || lines[0].Amount.Unit.Name != "cup" {
		t.Errorf("lines changed in the copy: %+v", lines)
	}

	// The snapshots arrive byte for byte; the sender's notes, revisions and
	// made-it log do not. Where the copy came from is in the origin columns.
	for kind, want := range map[SnapshotKind]string{SnapshotHTML: "<html>original \x00\xff bytes</html>", SnapshotText: "pasted text"} {
		snap, err := f.s.GetSnapshot(f.b, copyID, kind)
		if err != nil || string(snap.Content) != want {
			t.Errorf("%s snapshot = %q (%v), want %q", kind, snap.Content, err, want)
		}
	}
	if notes, err := f.s.ListNotes(f.b, copyID); err != nil || len(notes) != 0 {
		t.Errorf("copy's notes = %+v (%v), want none: the origin is not a note", notes, err)
	}
	if from := got.SharedFrom; from == nil || from.Name != "Household 1" || from.Household != "Household 1" || from.At.UTC().Format("2006-01-02") != "2026-03-01" {
		t.Errorf("copy's origin = %+v, want Household 1 (no display name set), Household 1, 2026-03-01", from)
	}
	if m, err := f.s.ListMadeIt(f.b, copyID); err != nil || len(m) != 0 {
		t.Errorf("copy's made-it log = %v (%v), want empty", m, err)
	}
	if r, err := f.s.ListRevisions(f.b, copyID); err != nil || len(r) != 0 {
		t.Errorf("copy's revisions = %v (%v), want none", r, err)
	}
	if info, err := f.s.Info(f.b, copyID); err != nil || info.Version != 1 || info.ClonedFrom != nil {
		t.Errorf("copy's info = %+v (%v), want version 1 and no clone origin", info, err)
	}

	// Edits on either side stay on that side.
	edited := got
	edited.Name = "Recipient's Stew"
	if err := f.s.Update(f.b, copyID, edited); err != nil {
		t.Fatal(err)
	}
	senders, err := f.s.Get(f.a, f.recipe)
	if err != nil || senders.Name != "Shared Stew" || senders.Rating == nil {
		t.Errorf("sender's recipe after the recipient's edit = %q rating %v (%v)", senders.Name, senders.Rating, err)
	}
	senders.Name = "Sender's Stew"
	if err := f.s.Update(f.a, f.recipe, senders); err != nil {
		t.Fatal(err)
	}
	if again, err := f.s.Get(f.b, copyID); err != nil || again.Name != "Recipient's Stew" {
		t.Errorf("recipient's recipe after the sender's edit = %q (%v)", again.Name, err)
	}
}

func TestShareIsTheRecipeAsSentNotAsItBecomes(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)
	r, err := f.s.Get(f.a, f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	r.Name = "Changed after sending"
	if err := f.s.Update(f.a, f.recipe, r); err != nil {
		t.Fatal(err)
	}
	copyID, err := f.s.AcceptShare(f.b, id, fixed(map[string]int64{ownName: f.bFruit(t)}))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.Get(f.b, copyID); err != nil || got.Name != "Shared Stew" {
		t.Errorf("accepted name = %q (%v), want the name at send time", got.Name, err)
	}
}

func TestShareCanBeAcceptedOrDeclinedOnce(t *testing.T) {
	f := newShareFixture(t)
	fruit := f.bFruit(t)
	names := map[string]int64{ownName: fruit}

	id := f.send(t)
	if _, err := f.s.AcceptShare(f.b, id, fixed(names)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AcceptShare(f.b, id, fixed(names)); !errors.Is(err, ErrNotFound) {
		t.Errorf("second accept = %v, want ErrNotFound", err)
	}
	if err := f.s.DeclineShare(f.b, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("decline after accept = %v, want ErrNotFound", err)
	}
	if all, err := f.s.Search(f.b, SearchQuery{}); err != nil || len(all) != 1 {
		t.Errorf("recipient has %d recipes (%v), want exactly the one copy", len(all), err)
	}

	// Sending again sends a new copy, which can be declined.
	second := f.send(t)
	if second == id {
		t.Fatal("a second send reused the share")
	}
	if err := f.s.DeclineShare(f.b, second); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AcceptShare(f.b, second, fixed(names)); !errors.Is(err, ErrNotFound) {
		t.Errorf("accept after decline = %v, want ErrNotFound", err)
	}
	if _, err := f.s.PendingShare(f.b, second); !errors.Is(err, ErrNotFound) {
		t.Errorf("a declined share is still pending: %v", err)
	}
	if offers, err := f.s.PendingShares(f.b); err != nil || len(offers) != 0 {
		t.Errorf("inbox after resolving everything = %v (%v)", offers, err)
	}
	if all, err := f.s.Search(f.b, SearchQuery{}); err != nil || len(all) != 1 {
		t.Errorf("declining added a recipe: %d recipes (%v)", len(all), err)
	}
}

func TestAcceptNeedsEveryNameResolvedInTheRecipientsOwnCatalog(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)

	for name, ids := range map[string]map[string]int64{
		"no name given":                    {},
		"the sender's own overlay entry":   {ownName: f.own},
		"an id that does not exist at all": {ownName: 999999},
	} {
		if _, err := f.s.AcceptShare(f.b, id, fixed(ids)); !errors.Is(err, ErrUnknownReference) {
			t.Errorf("%s: accept = %v, want ErrUnknownReference", name, err)
		}
	}
	// Every failed attempt left the share pending and created nothing.
	if _, err := f.s.PendingShare(f.b, id); err != nil {
		t.Errorf("share after failed accepts: %v", err)
	}
	if all, err := f.s.Search(f.b, SearchQuery{}); err != nil || len(all) != 0 {
		t.Errorf("failed accepts left %d recipes (%v)", len(all), err)
	}
}

func TestAnotherHouseholdCannotSeeAcceptOrDeclineAShare(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)
	third, err := household.New(f.s.db).Create(context.Background(), "Third", "third@e2e.example")
	if err != nil {
		t.Fatal(err)
	}
	c := household.WithContext(identityCtx(t), third)

	if offers, err := f.s.PendingShares(c); err != nil || len(offers) != 0 {
		t.Errorf("third household's inbox = %v (%v)", offers, err)
	}
	if _, err := f.s.PendingShare(c, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("PendingShare = %v, want ErrNotFound", err)
	}
	if _, err := f.s.AcceptShare(c, id, fixed(map[string]int64{ownName: f.central})); !errors.Is(err, ErrNotFound) {
		t.Errorf("AcceptShare = %v, want ErrNotFound", err)
	}
	if err := f.s.DeclineShare(c, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeclineShare = %v, want ErrNotFound", err)
	}
	// The sender cannot accept its own outgoing copy either.
	if err := f.s.DeclineShare(f.a, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("sender's DeclineShare = %v, want ErrNotFound", err)
	}
	if _, err := f.s.PendingShare(f.b, id); err != nil {
		t.Errorf("recipient lost the share: %v", err)
	}
}

func TestSendShareRefusesWhatItCannotSend(t *testing.T) {
	f := newShareFixture(t)
	if _, err := f.s.SendShare(f.a, f.recipe, testHouseholdID); !errors.Is(err, ErrInvalid) {
		t.Errorf("send to own household = %v, want ErrInvalid", err)
	}
	if _, err := f.s.SendShare(f.b, f.recipe, testHouseholdID); !errors.Is(err, ErrNotFound) {
		t.Errorf("send a recipe of another household = %v, want ErrNotFound", err)
	}
	if _, err := f.s.SendShare(noHouseholdCtx(t), f.recipe, otherHouseholdID); !errors.Is(err, ErrNoHousehold) {
		t.Errorf("send with no household = %v, want ErrNoHousehold", err)
	}
	if got, err := f.s.PendingShares(f.b); err != nil || len(got) != 0 {
		t.Errorf("refused sends left %v (%v)", got, err)
	}
}

// The stored share names the sender's overlay ingredient only by name: no id of
// it, and not its aliases (ADR-00018: the sender's overlay is never exposed).
func TestStoredShareHoldsNoSenderOverlayIdOrAlias(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)
	var doc string
	if err := f.s.db.QueryRow(`SELECT recipe_document FROM recipe_shares WHERE id = ?`, id).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(doc, "zz sender alias") {
		t.Errorf("the share carries the sender's alias: %s", doc)
	}
	var d shareDoc
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	for _, l := range d.Recipe.Components[0].Lines[1:] {
		if l.Ingredient != 0 {
			t.Errorf("an overlay line still carries ingredient id %d", l.Ingredient)
		}
	}
	if d.Recipe.Rating != nil {
		t.Errorf("the share carries the sender's rating")
	}
}

// fixed resolves each name to the id the map gives it, and to 0 (no ingredient)
// for a name it does not list.
func fixed(ids map[string]int64) ResolveIngredient {
	return func(_ context.Context, _ *sql.Tx, name string) (int64, error) { return ids[name], nil }
}

func (f shareFixture) overlayNamed(t *testing.T, name string) bool {
	t.Helper()
	all, err := f.cat.ListIngredients(f.b)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range all {
		if in.Name == name {
			return true
		}
	}
	return false
}

// The ingredients are resolved inside the accept transaction and after the
// claim: the resolver sees the share already accepted, and a share that was
// declined (or lost any other way) is refused before the resolver runs, so the
// declining household keeps no entry named from the sender's overlay.
func TestResolveRunsAfterTheClaimAndAResolvedShareCreatesNoEntry(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)
	var sawStatus string
	resolve := func(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
		if err := tx.QueryRowContext(ctx, `SELECT status FROM recipe_shares WHERE id = ?`, id).Scan(&sawStatus); err != nil {
			return 0, err
		}
		in, err := f.cat.ResolveInTx(ctx, tx, name, "test")
		return in.ID, err
	}

	if err := f.s.DeclineShare(f.b, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AcceptShare(f.b, id, resolve); !errors.Is(err, ErrNotFound) {
		t.Fatalf("accept of a declined share = %v, want ErrNotFound", err)
	}
	if sawStatus != "" || f.overlayNamed(t, ownName) {
		t.Fatalf("the resolver ran for a declined share (saw %q); recipient's catalog has the sender's name: %v", sawStatus, f.overlayNamed(t, ownName))
	}

	live := f.send(t)
	id = live
	if _, err := f.s.AcceptShare(f.b, live, resolve); err != nil {
		t.Fatal(err)
	}
	if sawStatus != "accepted" {
		t.Errorf("the resolver saw the share as %q, want it already claimed", sawStatus)
	}
	if !f.overlayNamed(t, ownName) {
		t.Errorf("the accepted share added no entry to the recipient's overlay")
	}
}

func TestFailedAcceptLeavesNoCatalogEntryAndTheShareStaysPending(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)
	boom := errors.New("resolve failed after creating")
	resolve := func(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
		if _, err := f.cat.ResolveInTx(ctx, tx, name, "test"); err != nil {
			return 0, err
		}
		return 0, boom
	}
	if _, err := f.s.AcceptShare(f.b, id, resolve); !errors.Is(err, boom) {
		t.Fatalf("accept = %v, want the resolver's error", err)
	}
	if f.overlayNamed(t, ownName) {
		t.Error("a failed accept left an entry in the recipient's overlay")
	}
	if _, err := f.s.PendingShare(f.b, id); err != nil {
		t.Errorf("a failed accept consumed the share: %v", err)
	}
}

func TestSharedRecipeOriginNamesTheSenderAndKeepsTheHouseholdAsSent(t *testing.T) {
	f := newShareFixture(t)
	id := f.send(t)
	var email string
	if err := f.d.QueryRow(`SELECT sent_by FROM recipe_shares WHERE id = ?`, id).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`INSERT INTO profiles (email, address, display_name, created_at, updated_at) VALUES (?, 'aaaaaaaaaaaaaaaaaaaaaa', 'Sam Sender', 't', 't')`, email); err != nil {
		t.Fatal(err)
	}
	copyID, err := f.s.AcceptShare(f.b, id, fixed(map[string]int64{ownName: f.bFruit(t)}))
	if err != nil {
		t.Fatal(err)
	}
	// The sender renames their household and the origin does not follow.
	if _, err := f.d.Exec(`UPDATE households SET name = 'Renamed' WHERE id = ?`, testHouseholdID); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Get(f.b, copyID)
	if err != nil {
		t.Fatal(err)
	}
	if from := got.SharedFrom; from == nil || from.Name != "Sam Sender" || from.Household != "Household 1" {
		t.Errorf("origin = %+v, want Sam Sender from Household 1", from)
	}
	if mine, err := f.s.Get(f.a, f.recipe); err != nil || mine.SharedFrom != nil {
		t.Errorf("the sender's own recipe has origin %+v (%v), want none", mine.SharedFrom, err)
	}
}

// Migration 00044 moves the note AcceptShare used to write into the origin
// columns. It moves only that note: a hand-typed note in the same words stays,
// whether its date is its own or its author is someone else, and a recipe with
// two such notes loses only the one it takes the origin from.
func TestShareOriginMigrationMovesOnlyTheNoteAcceptShareWrote(t *testing.T) {
	ctx := context.Background()
	d := openRaw(t)
	if err := db.Migrate(ctx, d, dbtest.MigrationsBelow("00044")); err != nil {
		t.Fatal(err)
	}
	recipeQ := `INSERT INTO recipes (id, household_id, name, created_at, created_by, updated_at, updated_by) VALUES (?, 1, 'R', 't', 'a', 't', 'a')`
	noteQ := `INSERT INTO notes (id, household_id, recipe_id, body, created_at, created_by) VALUES (?, 1, ?, ?, ?, ?)`
	if _, err := d.Exec(`INSERT INTO households (id, name, created_at) VALUES (1, 'Home', 't')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{7, 8, 9, 10, 11} {
		if _, err := d.Exec(recipeQ, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []struct {
		id, recipe          int
		body, at, createdBy string
	}{
		{1, 7, "Shared by The Smiths on 2026-03-01.", "2026-03-01T12:00:00Z", "a"}, // what AcceptShare wrote
		{2, 7, "Great with rice", "t", "a"},
		{3, 8, "Shared by Mum on Sunday, she says add salt.", "t", "a"},                 // not the form
		{4, 9, "Shared by Mum on 2019-12-25.", "2026-03-02T09:00:00Z", "a"},             // typed by hand: its date is not its own
		{5, 10, "Shared by Mum on 2026-03-01.", "2026-03-01T09:00:00Z", "someone@else"}, // typed by hand: not the accepting person
		{6, 11, "Shared by Early on 2026-03-01.", "2026-03-01T08:00:00Z", "a"},
		{7, 11, "Shared by Later on 2026-03-01.", "2026-03-01T09:00:00Z", "a"}, // a second match is kept as a note
	} {
		if _, err := d.Exec(noteQ, n.id, n.recipe, n.body, n.at, n.createdBy); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	origin := func(id int) string {
		var name, household, at sql.NullString
		if err := d.QueryRow(`SELECT shared_by_name, shared_by_household, shared_at FROM recipes WHERE id = ?`, id).Scan(&name, &household, &at); err != nil {
			t.Fatal(err)
		}
		if !name.Valid && !household.Valid && !at.Valid {
			return "none"
		}
		return name.String + "|" + household.String + "|" + at.String
	}
	for id, want := range map[int]string{
		7: "The Smiths|The Smiths|2026-03-01T12:00:00Z", 8: "none", 9: "none", 10: "none",
		11: "Early|Early|2026-03-01T08:00:00Z",
	} {
		if got := origin(id); got != want {
			t.Errorf("recipe %d origin = %q, want %q", id, got, want)
		}
	}
	bodies := func() []string {
		rows, err := d.Query(`SELECT body FROM notes ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var b string
			if err := rows.Scan(&b); err != nil {
				t.Fatal(err)
			}
			out = append(out, b)
		}
		return out
	}
	want := []string{
		"Great with rice", "Shared by Mum on Sunday, she says add salt.", "Shared by Mum on 2019-12-25.",
		"Shared by Mum on 2026-03-01.", "Shared by Later on 2026-03-01.",
	}
	if got := bodies(); !slices.Equal(got, want) {
		t.Errorf("notes after migration = %q, want %q", got, want)
	}

	// Down puts the note back, dated as the share was, and drops the columns.
	p, err := goose.NewProvider(goose.DialectSQLite3, d, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 43); err != nil {
		t.Fatalf("down: %v", err)
	}
	var body, at string
	if err := d.QueryRow(`SELECT body, created_at FROM notes WHERE recipe_id = 7 AND body LIKE 'Shared by%'`).Scan(&body, &at); err != nil || body != "Shared by The Smiths on 2026-03-01." || at != "2026-03-01T12:00:00Z" {
		t.Errorf("note after Down = %q at %q (%v), want the share note back", body, at, err)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM notes WHERE recipe_id IN (8, 9, 10)`); n != 3 {
		t.Errorf("%d notes on the recipes that were never shared after Down, want 3", n)
	}
	if _, err := d.Exec(`SELECT shared_at FROM recipes`); err == nil {
		t.Error("shared_at still exists after Down")
	}
}

// A share link's page reads the live recipe by its token alone, and shows none
// of the household's private data (ADR-00060).
func TestReadSharedIsTheLiveRecipeWithoutTheHouseholdsPrivateData(t *testing.T) {
	f := newShareFixture(t)
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokA); err != nil {
		t.Fatal(err)
	}
	// An edit after the link was made reaches the link.
	r, err := f.s.Get(f.a, f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	r.Name = "Stew, corrected"
	if err := f.s.Update(f.a, f.recipe, r); err != nil {
		t.Fatal(err)
	}

	got, err := f.s.ReadShared(context.Background(), tokA)
	if err != nil {
		t.Fatalf("ReadShared: %v", err)
	}
	if got.Recipe.Name != "Stew, corrected" || got.Household != "Household 1" || got.Link.RecipeID != f.recipe {
		t.Errorf("read = %q from %q recipe %d, want the corrected stew from Household 1", got.Recipe.Name, got.Household, got.Link.RecipeID)
	}
	if got.Recipe.Rating != nil {
		t.Errorf("the page's recipe carries the household's rating %d", *got.Recipe.Rating)
	}
	if len(got.Recipe.Components[0].Lines) != 3 {
		t.Errorf("lines = %d, want all 3", len(got.Recipe.Components[0].Lines))
	}
}

func TestReadSharedAnswersNotFoundForATokenThatIsNotLive(t *testing.T) {
	f := newShareFixture(t)
	l, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.RevokeShareLink(f.a, l.ID); err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{"revoked": tokA, "unknown": tokB} {
		if _, err := f.s.ReadShared(context.Background(), tok); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s token: %v, want ErrNotFound", name, err)
		}
	}
}

func TestAddSharedRecipeCopiesTheLiveRecipeAsAcceptingAShareDoes(t *testing.T) {
	f := newShareFixture(t)
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokA); err != nil {
		t.Fatal(err)
	}
	var email string
	if err := f.d.QueryRow(`SELECT created_by FROM share_links WHERE token = ?`, tokA).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Exec(`INSERT INTO profiles (email, address, display_name, created_at, updated_at) VALUES (?, 'aaaaaaaaaaaaaaaaaaaaaa', 'Sam Sender', 't', 't')`, email); err != nil {
		t.Fatal(err)
	}
	fruit := f.bFruit(t)

	copyID, err := f.s.AddSharedRecipe(f.b, tokA, fixed(map[string]int64{ownName: fruit}))
	if err != nil {
		t.Fatalf("AddSharedRecipe: %v", err)
	}
	got, err := f.s.Get(f.b, copyID)
	if err != nil {
		t.Fatal(err)
	}
	lines := got.Components[0].Lines
	if got.Name != "Shared Stew" || got.Rating != nil || int64(lines[0].Ingredient) != f.central || int64(lines[1].Ingredient) != fruit {
		t.Errorf("copy = %q rating %v lines %+v; want the document, no rating, the sender's overlay line matched to %d", got.Name, got.Rating, lines, fruit)
	}
	if from := got.SharedFrom; from == nil || from.Name != "Sam Sender" || from.Household != "Household 1" {
		t.Errorf("origin = %+v, want Sam Sender from Household 1", from)
	}
	for kind, want := range map[SnapshotKind]string{SnapshotHTML: "<html>original \x00\xff bytes</html>", SnapshotText: "pasted text"} {
		if snap, err := f.s.GetSnapshot(f.b, copyID, kind); err != nil || string(snap.Content) != want {
			t.Errorf("%s snapshot = %q (%v), want %q", kind, snap.Content, err, want)
		}
	}
	if n, err := f.s.ListNotes(f.b, copyID); err != nil || len(n) != 0 {
		t.Errorf("copy's notes = %v (%v), want none", n, err)
	}
	if m, err := f.s.ListMadeIt(f.b, copyID); err != nil || len(m) != 0 {
		t.Errorf("copy's made-it log = %v (%v), want empty", m, err)
	}
	if rev, err := f.s.ListRevisions(f.b, copyID); err != nil || len(rev) != 0 {
		t.Errorf("copy's revisions = %v (%v), want none", rev, err)
	}
	// Adding again makes another copy, and no share row is written: the link is
	// not a household share.
	again, err := f.s.AddSharedRecipe(f.b, tokA, fixed(map[string]int64{ownName: fruit}))
	if err != nil || again == copyID {
		t.Errorf("second add = %d (%v), want another copy", again, err)
	}
	var shares int
	if err := f.d.QueryRow(`SELECT COUNT(*) FROM recipe_shares`).Scan(&shares); err != nil || shares != 0 {
		t.Errorf("recipe_shares rows = %d (%v), want none", shares, err)
	}
}

func TestAddSharedRecipeNamesTheHouseholdWhenTheMakerSetNoName(t *testing.T) {
	f := newShareFixture(t)
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokA); err != nil {
		t.Fatal(err)
	}
	id, err := f.s.AddSharedRecipe(f.b, tokA, fixed(map[string]int64{ownName: f.bFruit(t)}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Get(f.b, id)
	if err != nil {
		t.Fatal(err)
	}
	if from := got.SharedFrom; from == nil || from.Name != "Household 1" || from.Household != "Household 1" {
		t.Errorf("origin = %+v, want the household's name in place of a display name, never the email", from)
	}
}

func TestAddSharedRecipeRefusesWhatItCannotAdd(t *testing.T) {
	f := newShareFixture(t)
	l, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	resolve := fixed(map[string]int64{ownName: f.bFruit(t)})
	if _, err := f.s.AddSharedRecipe(f.a, tokA, resolve); !errors.Is(err, ErrInvalid) {
		t.Errorf("own household's link: %v, want ErrInvalid", err)
	}
	if all, err := f.s.Search(f.a, SearchQuery{}); err != nil || len(all) != 1 {
		t.Errorf("own household's recipes = %d (%v), want the one it had", len(all), err)
	}
	if _, err := f.s.AddSharedRecipe(context.Background(), tokA, resolve); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("no identity: %v, want ErrNoIdentity", err)
	}
	if err := f.s.RevokeShareLink(f.a, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AddSharedRecipe(f.b, tokA, resolve); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoked link: %v, want ErrNotFound", err)
	}
	if all, err := f.s.Search(f.b, SearchQuery{}); err != nil || len(all) != 0 {
		t.Errorf("recipient's recipes = %d (%v), want none", len(all), err)
	}
}

func TestFailedAddSharedRecipeLeavesNoRecipeAndNoCatalogEntry(t *testing.T) {
	f := newShareFixture(t)
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokA); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("catalog down")
	_, err := f.s.AddSharedRecipe(f.b, tokA, func(context.Context, *sql.Tx, string) (int64, error) { return 0, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the resolve error", err)
	}
	if all, err := f.s.Search(f.b, SearchQuery{}); err != nil || len(all) != 0 {
		t.Errorf("recipient's recipes = %d (%v), want none", len(all), err)
	}
}

// A shared recipe's video preview is read through the token, as the household's
// own is through its recipe (ADR-00021, ADR-00060).
func TestSharedThumbnailIsReachedByTheTokenAloneAndOnlyWhileTheLinkIsLive(t *testing.T) {
	f := newShareFixture(t)
	r, err := f.s.Get(f.a, f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	r.VideoID = "dQw4w9WgXcQ"
	if err := f.s.Update(f.a, f.recipe, r); err != nil {
		t.Fatal(err)
	}
	l, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := f.s.SharedThumbnail(ctx, tokA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a video with no stored image = %v, want ErrNotFound", err)
	}
	if got, err := f.s.ReadShared(ctx, tokA); err != nil || got.HasThumbnail {
		t.Fatalf("ReadShared before the image is stored = %v (%v), want HasThumbnail false", got.HasThumbnail, err)
	}
	if err := f.s.SaveThumbnail(f.a, "dQw4w9WgXcQ", []byte("PNG"), "image/png"); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.SharedThumbnail(ctx, tokA)
	if err != nil || string(got.Content) != "PNG" || got.ContentType != "image/png" {
		t.Fatalf("SharedThumbnail = %+v (%v)", got, err)
	}
	if read, err := f.s.ReadShared(ctx, tokA); err != nil || !read.HasThumbnail {
		t.Fatalf("ReadShared after = %v (%v), want HasThumbnail true", read.HasThumbnail, err)
	}
	if err := f.s.RevokeShareLink(f.a, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SharedThumbnail(ctx, tokA); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoked = %v, want ErrNotFound", err)
	}
}
