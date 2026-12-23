package catalog

import (
	"context"
	"net/url"
	"testing"

	domain "github.com/kaecyra/gobbler/internal/catalog"
)

// central returns the seeded central entry called name.
func (f *fixture) central(name string) domain.Ingredient {
	f.t.Helper()
	in, ok, err := f.cat.MatchIngredient(context.Background(), name)
	if err != nil || !ok || !in.Central {
		f.t.Fatalf("central %q = %+v ok=%v err=%v", name, in, ok, err)
	}
	return in
}

func TestCentralEntryEditPageLocksTheName(t *testing.T) {
	f := newFixture(t)
	onion := f.central("onion")
	body := wantStatus(t, f.do("GET", "/catalog/"+idStr(onion), nil), 200)
	wantContains(t, body, `data-testid="central-note"`, `name="name" value="onion" required readonly`)
}

func TestHouseholdSetsItsOwnAliasAndAisleOnACentralEntry(t *testing.T) {
	f := newFixture(t)
	onion := f.central("onion")
	w := f.do("POST", "/catalog/"+idStr(onion), url.Values{
		"name": {"onion"}, "aliases": {"onions\nzz bulb"}, "aisle": {"zz veg"},
	})
	if w.Code != 303 {
		t.Fatalf("status = %d\n%s", w.Code, w.Body)
	}
	mine, _, _ := f.cat.MatchIngredient(identityContext(t, f.d), "zz bulb")
	if mine.ID != onion.ID || mine.Aisle != "zz veg" {
		t.Errorf("the household's alias resolves to %+v, want onion in its own aisle", mine)
	}
	// The central row itself is unchanged.
	if n := f.count(`SELECT COUNT(*) FROM ingredients WHERE id = ? AND aisle = ?`, onion.ID, onion.Aisle); n != 1 {
		t.Error("the central aisle changed")
	}
	// Renaming it is refused with a message, and changes nothing.
	w = f.do("POST", "/catalog/"+idStr(onion), url.Values{"name": {"zz renamed"}, "aliases": {""}, "aisle": {"x"}})
	wantContains(t, wantStatus(t, w, 400), "central")
	if n := f.count(`SELECT COUNT(*) FROM ingredients WHERE id = ? AND name = 'onion'`, onion.ID); n != 1 {
		t.Error("the central name changed")
	}
}
