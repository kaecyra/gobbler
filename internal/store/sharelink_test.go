package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	tokA = "aaaaaaaaaaaaaaaaaaaaaa"
	tokB = "bbbbbbbbbbbbbbbbbbbbbb"
)

// linkFixture is a store with one recipe in household 1 and a clock the test
// sets.
type linkFixture struct {
	s      *Store
	a, b   context.Context
	recipe int64
	clock  *time.Time
}

func newLinkFixture(t *testing.T) linkFixture {
	t.Helper()
	s, d := newTestStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return at }
	_, ids := seedCatalog(t, d)
	f := linkFixture{s: s, a: authedCtx(t), b: otherCtx(t), clock: &at}
	id, err := s.Create(f.a, libraryRecipe("Focaccia", ids))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	f.recipe = id
	return f
}

func TestShareLinkExpiresThirtyDaysAfterItIsMade(t *testing.T) {
	f := newLinkFixture(t)
	l, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatalf("MakeShareLink: %v", err)
	}
	if want := l.CreatedAt.Add(30 * 24 * time.Hour); !l.ExpiresAt.Equal(want) {
		t.Fatalf("expires %v, want %v", l.ExpiresAt, want)
	}

	*f.clock = l.ExpiresAt.Add(-time.Second)
	if _, err := f.s.ResolveShareLink(context.Background(), tokA); err != nil {
		t.Fatalf("one second before expiry: %v", err)
	}
	*f.clock = l.ExpiresAt
	if _, err := f.s.ResolveShareLink(context.Background(), tokA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("at expiry: %v, want ErrNotFound", err)
	}
	if got, err := f.s.ShareLinks(f.a, f.recipe); err != nil || len(got) != 0 {
		t.Fatalf("expired link listed: %v, %v", got, err)
	}
}

func TestUnknownRevokedAndExpiredTokensResolveAlike(t *testing.T) {
	f := newLinkFixture(t)
	revoked, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.RevokeShareLink(f.a, revoked.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokB); err != nil {
		t.Fatal(err)
	}
	*f.clock = f.clock.Add(ShareLinkLife + time.Hour)

	msgs := map[string]string{}
	for name, tok := range map[string]string{"unknown": strings.Repeat("z", 22), "revoked": tokA, "expired": tokB} {
		_, err := f.s.ResolveShareLink(context.Background(), tok)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: err = %v, want ErrNotFound", name, err)
		}
		msgs[name] = err.Error()
	}
	if msgs["unknown"] != msgs["revoked"] || msgs["unknown"] != msgs["expired"] {
		t.Fatalf("the three cases are told apart: %v", msgs)
	}
}

func TestTwoLiveLinksAreRevokedIndependently(t *testing.T) {
	f := newLinkFixture(t)
	one, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokB); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RevokeShareLink(f.a, one.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ResolveShareLink(context.Background(), tokA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked link still serves: %v", err)
	}
	got, err := f.s.ResolveShareLink(context.Background(), tokB)
	if err != nil {
		t.Fatalf("other link stopped serving: %v", err)
	}
	if got.RecipeID != f.recipe || got.HouseholdID != testHouseholdID {
		t.Fatalf("resolved %+v", got)
	}
	live, err := f.s.ShareLinks(f.a, f.recipe)
	if err != nil || len(live) != 1 || live[0].Token != tokB {
		t.Fatalf("live links = %+v, %v", live, err)
	}
	if err := f.s.RevokeShareLink(f.a, one.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoking twice: %v, want ErrNotFound", err)
	}
}

func TestShareLinksStayInTheirHousehold(t *testing.T) {
	f := newLinkFixture(t)
	if _, err := f.s.MakeShareLink(f.b, f.recipe, tokA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other household made a link: %v", err)
	}
	l, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ShareLinks(f.b, f.recipe); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other household listed links: %v", err)
	}
	if err := f.s.RevokeShareLink(f.b, l.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other household revoked: %v", err)
	}
	if _, err := f.s.ResolveShareLink(context.Background(), tokA); err != nil {
		t.Fatalf("link no longer serves: %v", err)
	}
}

func TestShareTokenIsUniqueAndSpent(t *testing.T) {
	f := newLinkFixture(t)
	l, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokA); !errors.Is(err, ErrShareTokenTaken) {
		t.Fatalf("duplicate token: %v, want ErrShareTokenTaken", err)
	}
	// A revoked token stays spent, so it can never name another recipe.
	if err := f.s.RevokeShareLink(f.a, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokA); !errors.Is(err, ErrShareTokenTaken) {
		t.Fatalf("revoked token reused: %v, want ErrShareTokenTaken", err)
	}
	if _, err := f.s.MakeShareLink(f.a, f.recipe, "short"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("short token: %v, want ErrInvalid", err)
	}
}

func TestDeletingTheRecipeDeletesItsLinks(t *testing.T) {
	f := newLinkFixture(t)
	if _, err := f.s.MakeShareLink(f.a, f.recipe, tokA); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Delete(f.a, f.recipe); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ResolveShareLink(context.Background(), tokA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("link outlived its recipe: %v", err)
	}
}

func TestShareLinksNeedIdentityAndHousehold(t *testing.T) {
	f := newLinkFixture(t)
	if _, err := f.s.MakeShareLink(noHouseholdCtx(t), f.recipe, tokA); !errors.Is(err, ErrNoHousehold) {
		t.Fatalf("no household: %v", err)
	}
	if _, err := f.s.MakeShareLink(context.Background(), f.recipe, tokA); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("no identity: %v", err)
	}
}

func TestDeletingAHouseholdDeletesItsShareLinks(t *testing.T) {
	s, d := newTestStore(t)
	_, ids := seedCatalog(t, d)
	id, err := s.Create(authedCtx(t), libraryRecipe("Focaccia", ids))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MakeShareLink(authedCtx(t), id, tokA); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM households WHERE id = ?`, testHouseholdID); err != nil {
		t.Fatalf("delete household: %v", err)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM share_links`); n != 0 {
		t.Fatalf("%d share links outlived their household", n)
	}
}

func TestRevokingAnExpiredLinkIsNotFound(t *testing.T) {
	f := newLinkFixture(t)
	l, err := f.s.MakeShareLink(f.a, f.recipe, tokA)
	if err != nil {
		t.Fatal(err)
	}
	*f.clock = l.ExpiresAt.Add(time.Hour)
	if err := f.s.RevokeShareLink(f.a, l.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoking an expired link: %v, want ErrNotFound", err)
	}
}
