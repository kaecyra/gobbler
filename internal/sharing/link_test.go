package sharing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/randcode"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/store"
)

// fakeLinks is a LinkStore with a fixed set of taken tokens.
type fakeLinks struct {
	taken   map[string]bool
	tried   []string
	read    store.SharedRead
	readErr error
	// live, when set, is the link every token resolves to; otherwise every
	// token is unknown.
	live *store.SharedRecipe
	// reads, thumbs and adds count the calls that reached the store.
	reads, thumbs, adds int
}

func (f *fakeLinks) MakeShareLink(_ context.Context, id int64, token string) (store.ShareLink, error) {
	f.tried = append(f.tried, token)
	if f.taken[token] {
		return store.ShareLink{}, store.ErrShareTokenTaken
	}
	return store.ShareLink{ID: 1, RecipeID: id, Token: token}, nil
}
func (f *fakeLinks) ShareLinks(context.Context, int64) ([]store.ShareLink, error) { return nil, nil }
func (f *fakeLinks) RevokeShareLink(context.Context, int64) error                 { return nil }
func (f *fakeLinks) ResolveShareLink(context.Context, string) (store.SharedRecipe, error) {
	if f.live != nil {
		return *f.live, nil
	}
	return store.SharedRecipe{}, store.ErrNotFound
}

func (f *fakeLinks) ReadShared(context.Context, string) (store.SharedRead, error) {
	f.reads++
	return f.read, f.readErr
}
func (f *fakeLinks) SharedThumbnail(context.Context, string) (store.Thumbnail, error) {
	f.thumbs++
	if f.live != nil {
		return store.Thumbnail{Content: []byte("jpeg"), ContentType: "image/jpeg"}, nil
	}
	return store.Thumbnail{}, store.ErrNoThumbnail
}
func (f *fakeLinks) AddSharedRecipe(context.Context, string, store.ResolveIngredient) (int64, error) {
	f.adds++
	if f.live != nil {
		return 99, nil
	}
	return 0, errors.New("not used")
}

// suspensions is the set of suspended households; any other is not.
type suspensions map[int64]bool

func (s suspensions) IsSuspended(_ context.Context, id int64) (bool, error) { return s[id], nil }

type brokenSuspensions struct{}

func (brokenSuspensions) IsSuspended(context.Context, int64) (bool, error) {
	return false, errors.New("disk gone")
}

// ADR-00062: a suspended household's link answers as an unknown token does,
// on every path that opens it, and lifting the suspension reopens it.
func TestASuspendedHouseholdsLinkIsNotFoundUntilUnsuspended(t *testing.T) {
	link := store.SharedRecipe{HouseholdID: 9, RecipeID: 3}
	s := &fakeLinks{live: &link, read: store.SharedRead{Link: link, Household: "Smiths"}}
	susp := suspensions{9: true}
	l := NewLinks(s, sequence(), &fakeCatalog{}, susp)
	ctx := context.Background()

	if _, err := l.Resolve(ctx, "tok"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Resolve = %v, want ErrNotFound", err)
	}
	if _, err := l.Read(ctx, "tok"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Read = %v, want ErrNotFound", err)
	}
	if _, err := l.Thumbnail(ctx, "tok"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Thumbnail = %v, want ErrNotFound", err)
	}
	if _, err := l.Add(ctx, "tok"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Add = %v, want ErrNotFound", err)
	}
	if s.reads != 0 || s.thumbs != 0 || s.adds != 0 {
		t.Errorf("the store was reached while suspended: %d recipe reads, %d thumbnail reads, %d adds", s.reads, s.thumbs, s.adds)
	}

	delete(susp, 9)
	if _, err := l.Resolve(ctx, "tok"); err != nil {
		t.Errorf("Resolve after unsuspending: %v", err)
	}
	if _, err := l.Read(ctx, "tok"); err != nil {
		t.Errorf("Read after unsuspending: %v", err)
	}
	if _, err := l.Thumbnail(ctx, "tok"); err != nil {
		t.Errorf("Thumbnail after unsuspending: %v", err)
	}
	if id, err := l.Add(ctx, "tok"); err != nil || id != 99 {
		t.Errorf("Add after unsuspending = %d, %v", id, err)
	}
}

// A suspension that cannot be read is an error, not an open link.
func TestALinkWhoseSuspensionCannotBeReadIsAnError(t *testing.T) {
	link := store.SharedRecipe{HouseholdID: 9}
	l := NewLinks(&fakeLinks{live: &link}, sequence(), nil, brokenSuspensions{})
	if _, err := l.Resolve(context.Background(), "tok"); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Errorf("Resolve = %v, want the read's error", err)
	}
}

// fakeCatalog answers any id it is asked about, so a test sees which ids the
// shared catalog let through.
type fakeCatalog struct{ asked []int64 }

func (c *fakeCatalog) ResolveInTx(context.Context, *sql.Tx, string, string) (catalog.Ingredient, error) {
	return catalog.Ingredient{}, errors.New("not used")
}
func (c *fakeCatalog) GetIngredient(ctx context.Context, id int64) (catalog.Ingredient, error) {
	c.asked = append(c.asked, id)
	h, _ := household.FromContext(ctx)
	return catalog.Ingredient{ID: id, Name: fmt.Sprintf("in household %d", h.ID)}, nil
}
func (c *fakeCatalog) GetEquipment(_ context.Context, id int64) (catalog.Equipment, error) {
	c.asked = append(c.asked, id)
	return catalog.Equipment{ID: id}, nil
}

func sequence(tokens ...string) TokenSource {
	i := 0
	return func() (string, error) {
		if i == len(tokens) {
			return "", errors.New("source exhausted")
		}
		i++
		return tokens[i-1], nil
	}
}

func TestMakeDrawsAgainWhenATokenIsTaken(t *testing.T) {
	s := &fakeLinks{taken: map[string]bool{"first": true, "second": true}}
	link, err := NewLinks(s, sequence("first", "second", "third"), nil, suspensions{}).Make(context.Background(), 7)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	if link.Token != "third" || len(s.tried) != 3 {
		t.Fatalf("token %q after %v", link.Token, s.tried)
	}
}

func TestMakeGivesUpWhenEveryDrawCollides(t *testing.T) {
	s := &fakeLinks{taken: map[string]bool{"x": true}}
	src := func() (string, error) { return "x", nil }
	_, err := NewLinks(s, src, nil, suspensions{}).Make(context.Background(), 7)
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("err = %v", err)
	}
	if len(s.tried) != linkDraws {
		t.Fatalf("tried %d tokens, want %d", len(s.tried), linkDraws)
	}
}

func TestMakeReportsAFailedSource(t *testing.T) {
	_, err := NewLinks(&fakeLinks{}, sequence(), nil, suspensions{}).Make(context.Background(), 7)
	if err == nil || !strings.Contains(err.Error(), "source exhausted") {
		t.Fatalf("err = %v", err)
	}
}

// A share token is 22 base62 characters and no two draws agree (ADR-00060).
func TestNewTokenIs22Base62Characters(t *testing.T) {
	seen := map[string]bool{}
	for range 500 {
		tok, err := NewToken()
		if err != nil {
			t.Fatal(err)
		}
		if !randcode.Valid(tok, 22) {
			t.Fatalf("token %q is not 22 base62 characters", tok)
		}
		if seen[tok] {
			t.Fatalf("token %q drawn twice", tok)
		}
		seen[tok] = true
	}
}

// The catalog a page of a shared recipe reads answers in the household that
// shared it, and only for the ingredients and equipment that recipe uses.
func TestReadGivesACatalogLimitedToTheRecipesOwnReferences(t *testing.T) {
	s := &fakeLinks{live: &store.SharedRecipe{HouseholdID: 9}, read: store.SharedRead{
		Link:      store.SharedRecipe{HouseholdID: 9},
		Household: "Smiths",
		Recipe: recipe.Recipe{
			Components: []recipe.Component{{Lines: []recipe.IngredientLine{{Ingredient: 41}}}},
			Equipment:  []recipe.EquipmentLink{{Equipment: 7}},
		},
	}}
	cat := &fakeCatalog{}
	got, err := NewLinks(s, sequence(), cat, suspensions{}).Read(context.Background(), "tok")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	ing, err := got.Catalog.GetIngredient(context.Background(), 41)
	if err != nil || ing.Name != "in household 9" {
		t.Errorf("the recipe's ingredient = %+v (%v), want it read in the sharing household 9", ing, err)
	}
	if _, err := got.Catalog.GetEquipment(context.Background(), 7); err != nil {
		t.Errorf("the recipe's equipment: %v", err)
	}
	if _, err := got.Catalog.GetIngredient(context.Background(), 42); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("another ingredient of the household = %v, want ErrNotFound", err)
	}
	if _, err := got.Catalog.GetEquipment(context.Background(), 8); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other equipment = %v, want ErrNotFound", err)
	}
	if len(cat.asked) != 2 {
		t.Errorf("the catalog was asked about %v, want only the recipe's two references", cat.asked)
	}
}

func TestReadAndAddNeedACatalog(t *testing.T) {
	l := NewLinks(&fakeLinks{}, sequence(), nil, suspensions{})
	if _, err := l.Read(context.Background(), "tok"); !errors.Is(err, ErrNoCatalog) {
		t.Errorf("Read = %v, want ErrNoCatalog", err)
	}
	if _, err := l.Add(context.Background(), "tok"); !errors.Is(err, ErrNoCatalog) {
		t.Errorf("Add = %v, want ErrNoCatalog", err)
	}
}
