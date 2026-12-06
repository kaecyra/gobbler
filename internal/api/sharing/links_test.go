package sharing_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/store"
)

// linkService builds the link service over the fixture's store, with tokens
// that count up so a test can name them.
func linkService(t *testing.T, f fixture) *apisharing.LinkService {
	t.Helper()
	d := f.rec
	n := 0
	svc, err := apisharing.NewLinks(apisharing.LinkDeps{
		Store:   d,
		Token:   func() (string, error) { n++; return fmt.Sprintf("%022d", n), nil },
		Members: household.New(f.db),
		Catalog: catalog.New(f.db),
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestLinkServiceRefusesACallerThatIsNotAMember(t *testing.T) {
	f := newFixture(t)
	svc := linkService(t, f)
	ctx := identity(t)
	ops := map[string]func() error{
		"Make":   func() error { _, err := svc.Make(ctx, f.stranger, f.annRecipeID); return err },
		"List":   func() error { _, err := svc.List(ctx, f.stranger, f.annRecipeID); return err },
		"Revoke": func() error { return svc.Revoke(ctx, f.stranger, 1) },
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, apisharing.ErrNotMember) {
			t.Errorf("%s as a non-member = %v, want ErrNotMember", name, err)
		}
	}
}

func TestAnotherHouseholdCannotMakeListOrRevokeALink(t *testing.T) {
	f := newFixture(t)
	svc := linkService(t, f)
	ctx := identity(t)
	link, err := svc.Make(ctx, f.ann, f.annRecipeID)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	if _, err := svc.Make(ctx, f.jo, f.annRecipeID); !errors.Is(err, apisharing.ErrNotFound) {
		t.Errorf("Make for another household's recipe = %v, want ErrNotFound", err)
	}
	if _, err := svc.List(ctx, f.jo, f.annRecipeID); !errors.Is(err, apisharing.ErrNotFound) {
		t.Errorf("List another household's recipe = %v, want ErrNotFound", err)
	}
	if err := svc.Revoke(ctx, f.jo, link.ID); !errors.Is(err, apisharing.ErrNotFound) {
		t.Errorf("Revoke another household's link = %v, want ErrNotFound", err)
	}
	if _, err := svc.Resolve(ctx, link.Token); err != nil {
		t.Errorf("the link stopped serving after a refused revoke: %v", err)
	}
}

func TestAMemberMakesListsRevokesAndAnyoneResolves(t *testing.T) {
	f := newFixture(t)
	svc := linkService(t, f)
	ctx := identity(t)
	link, err := svc.Make(ctx, f.ann, f.annRecipeID)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	live, err := svc.List(ctx, f.ann, f.annRecipeID)
	if err != nil || len(live) != 1 || live[0].ID != link.ID {
		t.Fatalf("List = %v (%v)", live, err)
	}
	got, err := svc.Resolve(ctx, link.Token)
	if err != nil || got.RecipeID != f.annRecipeID {
		t.Fatalf("Resolve = %+v (%v)", got, err)
	}
	if err := svc.Revoke(ctx, f.ann, link.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := svc.Resolve(ctx, link.Token); !errors.Is(err, apisharing.ErrNotFound) {
		t.Errorf("Resolve after revoke = %v, want ErrNotFound", err)
	}
}

func TestNewLinksRefusesAMissingCollaborator(t *testing.T) {
	if _, err := apisharing.NewLinks(apisharing.LinkDeps{}); err == nil {
		t.Fatal("NewLinks with no collaborators succeeded")
	}
}

func TestLinkServiceDefaultsToSecureTokens(t *testing.T) {
	f := newFixture(t)
	svc, err := apisharing.NewLinks(apisharing.LinkDeps{Store: f.rec, Members: household.New(f.db)})
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.Make(identity(t), f.ann, f.annRecipeID)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	if len(link.Token) != 22 {
		t.Fatalf("token %q is not 22 characters", link.Token)
	}
}

// Reading a shared recipe needs only the token; an unknown, a revoked and an
// expired token are one answer.
func TestReadNeedsOnlyALiveToken(t *testing.T) {
	f := newFixture(t)
	svc := linkService(t, f)
	ctx := identity(t)
	link, err := svc.Make(ctx, f.ann, f.annRecipeID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Read(context.Background(), link.Token)
	if err != nil || got.Recipe.Name != "Stew" || got.Household != "Smiths" {
		t.Fatalf("Read = %q from %q (%v), want Stew from Smiths", got.Recipe.Name, got.Household, err)
	}
	if err := svc.Revoke(ctx, f.ann, link.ID); err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{"revoked": link.Token, "unknown": "0000000000000000000000"} {
		if _, err := svc.Read(context.Background(), tok); !errors.Is(err, apisharing.ErrNotFound) {
			t.Errorf("Read with a %s token = %v, want ErrNotFound", name, err)
		}
		if _, _, err := svc.PictureKey(context.Background(), tok); !errors.Is(err, apisharing.ErrNotFound) {
			t.Errorf("PictureKey with a %s token = %v, want ErrNotFound", name, err)
		}
	}
}

type fakePictures struct{ asked []int64 }

func (p *fakePictures) Key(ctx context.Context, id int64) (string, bool, error) {
	h, _ := household.FromContext(ctx)
	p.asked = append(p.asked, h.ID, id)
	return "recipes/1/v1.webp", true, nil
}

// The picture is read in the household the token names, for the recipe it
// names, and for no other.
func TestPictureKeyIsOfTheRecipeTheTokenNames(t *testing.T) {
	f := newFixture(t)
	pics := &fakePictures{}
	svc, err := apisharing.NewLinks(apisharing.LinkDeps{Store: f.rec, Members: household.New(f.db), Catalog: catalog.New(f.db), Pictures: pics})
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.Make(identity(t), f.ann, f.annRecipeID)
	if err != nil {
		t.Fatal(err)
	}
	key, ok, err := svc.PictureKey(context.Background(), link.Token)
	if err != nil || !ok || key != "recipes/1/v1.webp" {
		t.Fatalf("PictureKey = %q %v (%v)", key, ok, err)
	}
	if want := []int64{f.ann.Household.ID, f.annRecipeID}; len(pics.asked) != 2 || pics.asked[0] != want[0] || pics.asked[1] != want[1] {
		t.Errorf("the picture was read as household/recipe %v, want %v", pics.asked, want)
	}
}

func TestAddCopiesTheRecipeIntoTheCallersHouseholdAndRefusesItsOwn(t *testing.T) {
	f := newFixture(t)
	svc := linkService(t, f)
	ctx := identity(t)
	link, err := svc.Make(ctx, f.ann, f.annRecipeID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := svc.Add(ctx, f.jo, link.Token)
	if err != nil {
		t.Fatalf("Add as another household: %v", err)
	}
	got, err := f.rec.Get(household.WithContext(ctx, f.jo.Household), id)
	if err != nil || got.Name != "Stew" || got.SharedFrom == nil || got.SharedFrom.Household != "Smiths" {
		t.Fatalf("copy = %+v (%v), want Stew from Smiths", got, err)
	}
	if _, err := svc.Add(ctx, f.ann, link.Token); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Add to the recipe's own household = %v, want ErrInvalid", err)
	}
	if _, err := svc.Add(ctx, f.stranger, link.Token); !errors.Is(err, apisharing.ErrNotMember) {
		t.Errorf("Add as a non-member = %v, want ErrNotMember", err)
	}
	if _, err := svc.Add(ctx, f.jo, "0000000000000000000000"); !errors.Is(err, apisharing.ErrNotFound) {
		t.Errorf("Add with an unknown token = %v, want ErrNotFound", err)
	}
}

func TestReadAndAddFailWithoutACatalog(t *testing.T) {
	f := newFixture(t)
	svc, err := apisharing.NewLinks(apisharing.LinkDeps{Store: f.rec, Members: household.New(f.db)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Read(context.Background(), "x"); !errors.Is(err, apisharing.ErrNoCatalog) {
		t.Errorf("Read = %v, want ErrNoCatalog", err)
	}
}
