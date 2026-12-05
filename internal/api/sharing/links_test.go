package sharing_test

import (
	"errors"
	"fmt"
	"testing"

	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	"github.com/kaecyra/gobbler/internal/household"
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
