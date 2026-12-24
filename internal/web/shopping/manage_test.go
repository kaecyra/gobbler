package shopping

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestRenameChangesTheNameAndKeepsTheGrouping(t *testing.T) {
	f := newFixture(t)
	list := f.newList("Week")
	rec := f.do(http.MethodPost, "/"+id(list)+"/rename?group=recipe", url.Values{"name": {" Cottage "}})
	wantStatus(t, rec, http.StatusSeeOther)
	if got, want := rec.Header().Get("Location"), listURL(list)+"?group=recipe"; got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
	wantBody(t, f.do(http.MethodGet, "/"+id(list), nil), "<h1>Cottage</h1>")
}

func TestRenameToNothingIsAnInlineError(t *testing.T) {
	f := newFixture(t)
	list := f.newList("Week")
	rec := f.do(http.MethodPost, "/"+id(list)+"/rename", url.Values{"name": {"  "}})
	wantStatus(t, rec, http.StatusBadRequest)
	wantBody(t, rec, msgName, "<h1>Week</h1>")
}

func TestUntickAllIsOfferedOnlyWhileSomethingIsTicked(t *testing.T) {
	f := newFixture(t)
	list := f.newList("Week")
	f.addRecipe(list, f.waffl, "1")
	page := "/" + id(list)
	offered := func() bool {
		return strings.Contains(f.do(http.MethodGet, page, nil).Body.String(), `data-testid="untick-all"`)
	}
	if offered() {
		t.Error("offered with nothing ticked")
	}
	f.do(http.MethodPost, page+"/check", checkForm(fmt.Sprintf("i:%d", f.flour), "1"))
	if !offered() {
		t.Error("not offered with an item ticked")
	}
	wantStatus(t, f.do(http.MethodPost, page+"/untick", nil), http.StatusSeeOther)
	if offered() {
		t.Error("an item is still ticked after unticking all")
	}
}

func TestDeleteAsksFirstThenRemovesTheList(t *testing.T) {
	f := newFixture(t)
	list, kept := f.newList("Week"), f.newList("Cottage")
	f.addRecipe(list, f.waffl, "1")

	ask := f.do(http.MethodGet, "/"+id(list)+"/delete", nil)
	wantStatus(t, ask, http.StatusOK)
	wantBody(t, ask, "Delete Week?")
	wantStatus(t, f.do(http.MethodGet, "/"+id(list), nil), http.StatusOK)

	rec := f.do(http.MethodPost, "/"+id(list)+"/delete", nil)
	wantStatus(t, rec, http.StatusSeeOther)
	if got := rec.Header().Get("Location"); got != Pattern {
		t.Errorf("Location = %q, want %q", got, Pattern)
	}
	wantStatus(t, f.do(http.MethodGet, "/"+id(list), nil), http.StatusNotFound)
	wantStatus(t, f.do(http.MethodGet, "/"+id(kept), nil), http.StatusOK)
}
