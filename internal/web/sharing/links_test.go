package sharing

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	"github.com/kaecyra/gobbler/internal/store"
)

type fakeLinks struct {
	links   []apisharing.ShareLink
	made    []int64
	revoked []int64
	err     error
}

func (f *fakeLinks) Make(_ context.Context, _ apisharing.Caller, id int64) (apisharing.ShareLink, error) {
	f.made = append(f.made, id)
	return apisharing.ShareLink{}, f.err
}

func (f *fakeLinks) List(context.Context, apisharing.Caller, int64) ([]apisharing.ShareLink, error) {
	return f.links, f.err
}

func (f *fakeLinks) Revoke(_ context.Context, _ apisharing.Caller, id int64) error {
	f.revoked = append(f.revoked, id)
	return f.err
}

type fakeProfiles map[string]apiprofile.Profile

func (f fakeProfiles) ByEmail(_ context.Context, email string) (apiprofile.Profile, error) {
	if p, ok := f[email]; ok {
		return p, nil
	}
	return apiprofile.Profile{}, apiprofile.ErrNotFound
}

var made = time.Date(2026, time.December, 5, 23, 30, 0, 0, time.UTC)

func twoLinks() []apisharing.ShareLink {
	return []apisharing.ShareLink{
		{ID: 3, RecipeID: 5, Token: "tokenAAAAAAAAAAAAAAAAAA", CreatedBy: "tim@example.test", CreatedAt: made, ExpiresAt: made.Add(store.ShareLinkLife)},
		{ID: 4, RecipeID: 5, Token: "tokenBBBBBBBBBBBBBBBBBB", CreatedBy: "sam@example.test", CreatedAt: made.Add(-15 * 24 * time.Hour), ExpiresAt: made.Add(15 * 24 * time.Hour)},
	}
}

func newLinks(f *fakeLinks) *Links {
	return &Links{
		Service:       f,
		Profiles:      fakeProfiles{"tim@example.test": {Email: "tim@example.test", DisplayName: "Tim <b>Gunter</b>"}},
		PublicBaseURL: "https://gobbler.example.test/",
	}
}

func post(h http.Handler, path string, htmx bool, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMakingALinkAnswersHtmxWithTheListAndAPlainPostWithARedirectToTheRecipe(t *testing.T) {
	f := &fakeLinks{links: twoLinks()}
	h := LinksRoutes(newLinks(f))

	rec := post(h, "/new/5", true, nil)
	if rec.Code != http.StatusOK || len(f.made) != 1 || f.made[0] != 5 {
		t.Fatalf("htmx make = %d, made %v, want 200 and recipe 5", rec.Code, f.made)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Tim &lt;b&gt;Gunter&lt;/b&gt;",  // a set name, escaped
		"sam",                            // no profile: the email's local part
		"Made 5 Dec · works until 4 Jan", // the link's own dates
		`data-url="https://gobbler.example.test/shared/tokenAAAAAAAAAAAAAAAAAA"`, // full URL, no double slash
		`action="/shares/links/3/revoke"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q\n%s", want, body)
		}
	}

	rec = post(h, "/new/5", false, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/recipes/5" {
		t.Errorf("plain make = %d to %q, want 303 to /recipes/5", rec.Code, rec.Header().Get("Location"))
	}
}

func TestRevokingALinkRevokesThatLinkAndDrawsTheRecipesList(t *testing.T) {
	f := &fakeLinks{links: twoLinks()[:1]}
	rec := post(LinksRoutes(newLinks(f)), "/4/revoke", true, url.Values{"recipe": {"5"}})
	if rec.Code != http.StatusOK || len(f.revoked) != 1 || f.revoked[0] != 4 {
		t.Fatalf("revoke = %d, revoked %v, want 200 and link 4", rec.Code, f.revoked)
	}
	if strings.Count(rec.Body.String(), `data-testid="share-link-row"`) != 1 {
		t.Errorf("body should list the one remaining link\n%s", rec.Body.String())
	}
}

func TestRevokeNeedsTheRecipeItRedraws(t *testing.T) {
	f := &fakeLinks{}
	rec := post(LinksRoutes(newLinks(f)), "/4/revoke", true, nil)
	if rec.Code != http.StatusNotFound || len(f.revoked) != 0 {
		t.Errorf("revoke without a recipe = %d, revoked %v, want 404 and nothing revoked", rec.Code, f.revoked)
	}
}

func TestALinkTheServiceRefusesIsNotAnswered200(t *testing.T) {
	f := &fakeLinks{err: store.ErrNotFound}
	h := LinksRoutes(newLinks(f))
	if rec := post(h, "/new/5", true, nil); rec.Code != http.StatusNotFound {
		t.Errorf("make = %d, want 404", rec.Code)
	}
	if rec := post(h, "/4/revoke", true, url.Values{"recipe": {"5"}}); rec.Code != http.StatusNotFound {
		t.Errorf("revoke = %d, want 404", rec.Code)
	}
}

func TestAProfileReadThatFailsFailsTheDialog(t *testing.T) {
	l := newLinks(&fakeLinks{links: twoLinks()})
	l.Profiles = failingProfiles{}
	_, err := l.Dialog(httptest.NewRequest(http.MethodGet, "/", nil), 5)
	if err == nil {
		t.Fatal("Dialog succeeded though the profile read failed")
	}
}

type failingProfiles struct{}

func (failingProfiles) ByEmail(context.Context, string) (apiprofile.Profile, error) {
	return apiprofile.Profile{}, errors.New("disk gone")
}
