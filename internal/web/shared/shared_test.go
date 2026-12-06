package shared_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	"github.com/kaecyra/gobbler/internal/apikey"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/media"
	"github.com/kaecyra/gobbler/internal/oauth"
	domainprofile "github.com/kaecyra/gobbler/internal/profile"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/settings"
	"github.com/kaecyra/gobbler/internal/store"
	"github.com/kaecyra/gobbler/internal/web/layout"
	"github.com/kaecyra/gobbler/internal/web/shared"
)

const (
	annEmail  = "ann@example.com" // Smiths, who share
	joEmail   = "jo@example.com"  // Joneses, another household
	loneEmail = "lone@example.com"
)

// The household's private data. None of it may reach the shared page.
const (
	privateNote    = "PRIVATE-NOTE-7f3a"
	privateMade    = "PRIVATE-MADE-7f3a"
	privateOldDesc = "PRIVATE-OLDER-DESCRIPTION-7f3a"
	liveDesc       = "The live description."
)

// fixture is two households over one database: the Smiths, who have a recipe
// with private notes, a made-it log, a rating and a revision, and the Joneses.
type fixture struct {
	db      *sql.DB
	st      *store.Store
	links   *apisharing.LinkService
	prof    *apiprofile.Service
	setting *settings.Store
	media   media.Store
	smiths  household.Household
	joneses household.Household
	recipe  int64
	token   string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	hs := household.New(d)
	f := &fixture{db: d, st: store.New(d), media: media.NewLocal(t.TempDir())}
	if f.setting, err = settings.New(d, nil); err != nil {
		t.Fatal(err)
	}
	if f.smiths, err = hs.Create(ctx, "Smiths", annEmail); err != nil {
		t.Fatal(err)
	}
	if f.joneses, err = hs.Create(ctx, "Joneses", joEmail); err != nil {
		t.Fatal(err)
	}
	cat := catalog.New(d)
	salt, err := cat.CreateIngredient(ctx, catalog.Ingredient{Name: "zz test salt", Aisle: "pantry", Reviewed: true})
	if err != nil {
		t.Fatal(err)
	}
	ann := f.asHousehold(f.smiths, annEmail)
	r := recipe.Recipe{
		Name: "Red wine braised short ribs", Description: privateOldDesc, Rating: ptr(5), VideoID: "dQw4w9WgXcQ",
		Components: []recipe.Component{{
			Lines: []recipe.IngredientLine{{Amount: quantity.Amount{Qty: qty(t, "2"), Unit: quantity.MustUnit("tsp")}, Ingredient: recipe.IngredientID(salt.ID), Rule: quantity.RuleLinear, Raw: "2 tsp salt"}},
			Steps: []recipe.Step{{ID: "s1", Text: "Brown the ribs."}},
		}},
		AuthorNotes: []recipe.AuthorNote{{Text: "Wine: any dry red works."}},
	}
	if f.recipe, err = f.st.Create(ann, r); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.AddNote(ann, f.recipe, privateNote, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.AddMadeIt(ann, f.recipe, store.MadeIt{Comment: privateMade}); err != nil {
		t.Fatal(err)
	}
	r.Description = liveDesc
	if err := f.st.Update(ann, f.recipe, r); err != nil {
		t.Fatal(err)
	}

	ps := domainprofile.New(d)
	f.prof, err = apiprofile.New(apiprofile.Deps{
		Profiles: ps, Households: hs, Keys: apikey.New(d), Grants: oauth.New(d),
		Avatars: domainprofile.NewAvatars(ctx, ps, f.media, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.links, err = apisharing.NewLinks(apisharing.LinkDeps{
		Store: f.st, Members: hs, Catalog: cat, Pictures: pictureKeys{},
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := f.links.Make(f.identity(t, annEmail), apisharing.Caller{Person: annEmail, Household: f.smiths}, f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	f.token = link.Token
	return f
}

// pictureKeys gives every recipe a picture under a fixed key.
type pictureKeys struct{}

func (pictureKeys) Key(context.Context, int64) (string, bool, error) {
	return "recipes/1/v7.webp", true, nil
}

func ptr[T any](v T) *T { return &v }

func qty(t *testing.T, s string) quantity.Quantity {
	t.Helper()
	q, err := quantity.ParseQuantity(s)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (f *fixture) asHousehold(h household.Household, email string) context.Context {
	ctx := household.WithContext(context.Background(), h)
	return f.identityIn(ctx, email)
}

// identityIn returns ctx carrying the verified identity of email, which only
// the auth middleware can mint.
func (f *fixture) identityIn(ctx context.Context, email string) context.Context {
	a, err := auth.New(config.Config{Server: config.Server{ListenAddr: "127.0.0.1:8080", DevAuthBypass: true}})
	if err != nil {
		panic(err)
	}
	var got context.Context
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	req.Header.Set(auth.DevIdentityHeader, email)
	a.Middleware(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Context() })).ServeHTTP(httptest.NewRecorder(), req)
	if got == nil {
		panic("middleware did not call the handler")
	}
	return got
}

func (f *fixture) identity(t *testing.T, email string) context.Context {
	t.Helper()
	return f.identityIn(context.Background(), email)
}

// handler is the shared routes behind what the real router puts in front of
// them: for a named viewer the verified identity and their household, for "" no
// identity at all.
func (f *fixture) handler(t *testing.T, viewer string) http.Handler {
	t.Helper()
	return f.handlerWith(t, viewer, f.links)
}

func (f *fixture) handlerWith(t *testing.T, viewer string, links shared.Links) http.Handler {
	t.Helper()
	r := chi.NewRouter()
	// The real router puts cross-origin protection in front of every handler.
	r.Use(http.NewCrossOriginProtection().Handler)
	hs := household.New(f.db)
	households, err := apihouseholds.New(apihouseholds.Deps{Households: hs, Settings: f.setting})
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(config.Config{Server: config.Server{ListenAddr: "127.0.0.1:8080", DevAuthBypass: true}})
	if err != nil {
		t.Fatal(err)
	}
	if viewer != "" {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				req.Header.Set(auth.DevIdentityHeader, viewer)
				next.ServeHTTP(w, req)
			})
		})
		r.Use(a.Middleware(layout.IsPublic))
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if h, err := hs.ForEmail(req.Context(), viewer); err == nil {
					req = req.WithContext(apihouseholds.WithContext(req.Context(), h))
				}
				next.ServeHTTP(w, req)
			})
		})
	}
	r.Mount(shared.Pattern, shared.Routes(shared.Deps{Links: links, Profiles: f.prof, Media: f.media, Households: households}))
	return r
}

// setSignup turns the operator's sign-up-from-shares setting on or off.
func (f *fixture) setSignup(t *testing.T, on bool) {
	t.Helper()
	field := settings.Field{Integration: apihouseholds.SignupIntegration, Name: apihouseholds.SignupField}
	var err error
	if on {
		err = f.setting.SetValue(context.Background(), field, apihouseholds.SignupOn)
	} else {
		err = f.setting.Clear(context.Background(), field)
	}
	if err != nil {
		t.Fatal(err)
	}
}

type response struct {
	code     int
	body     string
	location string
}

func do(h http.Handler, method, path string, form url.Values) response {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return response{rec.Code, rec.Body.String(), rec.Header().Get("Location")}
}

func (f *fixture) page(t *testing.T, viewer string) response {
	t.Helper()
	return do(f.handler(t, viewer), http.MethodGet, "/shared/"+f.token, nil)
}

func contains(t *testing.T, label, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("%s lacks %q", label, w)
		}
	}
}

func lacks(t *testing.T, label, body string, not ...string) {
	t.Helper()
	for _, n := range not {
		if strings.Contains(body, n) {
			t.Errorf("%s holds %q", label, n)
		}
	}
}

// ADR-00060: an unknown, a revoked and an expired token answer the same 404.
func TestUnknownRevokedAndExpiredTokensAnswerOneNotFound(t *testing.T) {
	f := newFixture(t)
	ann := apisharing.Caller{Person: annEmail, Household: f.smiths}
	revoked, err := f.links.Make(f.identity(t, annEmail), ann, f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.links.Revoke(f.identity(t, annEmail), ann, revoked.ID); err != nil {
		t.Fatal(err)
	}
	expired, err := f.links.Make(f.identity(t, annEmail), ann, f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE share_links SET expires_at = ? WHERE id = ?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), expired.ID); err != nil {
		t.Fatal(err)
	}

	tokens := map[string]string{"unknown": strings.Repeat("z", 22), "revoked": revoked.Token, "expired": expired.Token}
	for _, viewer := range []string{"", joEmail} {
		h := f.handler(t, viewer)
		var bodies []string
		for name, tok := range tokens {
			for _, path := range []string{"/shared/" + tok, "/shared/" + tok + "/picture", "/shared/" + tok + "/avatar", "/shared/" + tok + "/thumbnail"} {
				got := do(h, http.MethodGet, path, nil)
				if got.code != http.StatusNotFound {
					t.Errorf("%s token %s as %q = %d, want 404", name, path, viewer, got.code)
				}
				if strings.HasSuffix(path, tok) {
					bodies = append(bodies, strings.ReplaceAll(got.body, tok, "TOKEN"))
				}
			}
			if got := do(h, http.MethodPost, "/shared/"+tok+"/signin", url.Values{}); got.code != http.StatusNotFound {
				t.Errorf("sign-in with a %s token as %q = %d, want 404", name, viewer, got.code)
			}
			if got := do(h, http.MethodPost, "/shared/"+tok+"/add", url.Values{}); got.code != http.StatusNotFound {
				t.Errorf("add with a %s token as %q = %d, want 404", name, viewer, got.code)
			}
		}
		for i := 1; i < len(bodies); i++ {
			if bodies[i] != bodies[0] {
				t.Errorf("as %q the 404 bodies differ between tokens:\n%q\n%q", viewer, bodies[0], bodies[i])
			}
		}
	}
}

// styleBlocks are the recipe's stylesheets, whose comments name the household's
// journal and history sections without drawing them.
var styleBlocks = regexp.MustCompile(`(?s)<style>.*?</style>`)

// ADR-00060, Obligation 6: the page holds none of the household's notes,
// journal, rating, revisions or links into its private pages.
func TestSharedPageHoldsNoneOfTheHouseholdsPrivateData(t *testing.T) {
	f := newFixture(t)
	for _, viewer := range []string{"", joEmail, loneEmail} {
		got := f.page(t, viewer)
		if got.code != http.StatusOK {
			t.Fatalf("as %q: %d", viewer, got.code)
		}
		contains(t, "the page as "+viewer, got.body,
			"Red wine braised short ribs", liveDesc, "2 tsp", "zz test salt", "Brown the ribs.", "Wine: any dry red works.", "Shared by")
		// The viewer's own header may link to their own pages; the recipe is
		// what must hold nothing of the household's.
		_, content, _ := strings.Cut(got.body, `<main id="content">`)
		content, _, _ = strings.Cut(content, "</main>")
		content = styleBlocks.ReplaceAllString(content, "")
		lacks(t, "the page as "+viewer, content,
			privateNote, privateMade, privateOldDesc, // notes, made-it log, revisions
			"From your notes", `data-testid="tip"`, `data-testid="rating"`, `data-testid="rating-new"`, "made-count",
			"/recipes/", "/journal", "/history", "/edit", "/shopping", "/shares", "/cook", "/household", "proposal", "Re-import",
			joEmail, annEmail, // no email
			"hx-get=\"/recipes",
		)
	}
}

func TestStrangerSeesTheRecipeBehindADialogThatNamesTheExpiry(t *testing.T) {
	f := newFixture(t)
	got := f.page(t, "")
	link, err := f.links.Resolve(context.Background(), f.token)
	if err != nil {
		t.Fatal(err)
	}
	until := link.ExpiresAt.UTC().Format("2 January")
	contains(t, "the stranger's page", got.body,
		`data-testid="shared-gate"`, "Keep this recipe", "Smiths shared Red wine braised short ribs with you.",
		"This link works until "+until, "Sign in with Google", "Just read it", `data-gate-close`,
		`action="/shared/`+f.token+`/signin"`, "/static/shared.js", "/static/shared.css")
	lacks(t, "the stranger's page", got.body, `data-testid="shared-add"`)
}

func TestMemberOfAnotherHouseholdIsOfferedAddAndNoDialog(t *testing.T) {
	f := newFixture(t)
	got := f.page(t, joEmail)
	contains(t, "the member's page", got.body, `data-testid="shared-add"`, "Add to my recipes", `action="/shared/`+f.token+`/add"`)
	lacks(t, "the member's page", got.body, `data-testid="shared-gate"`, "Keep this recipe")
}

// ADR-00060, Who sees what: with the operator's setting on, a person in no
// household is offered to start one and add the recipe (mockup state 4).
func TestPersonInNoHouseholdIsOfferedToStartOneWhenSignupIsOn(t *testing.T) {
	f := newFixture(t)
	f.setSignup(t, true)
	got := f.page(t, loneEmail)
	if got.code != http.StatusOK {
		t.Fatalf("status %d", got.code)
	}
	link, err := f.links.Resolve(context.Background(), f.token)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, "the start dialog", got.body,
		`data-testid="shared-gate"`, "Start your household", "This link works until "+link.ExpiresAt.UTC().Format("2 January"),
		"Household name", `name="name"`, "Start household and add recipe", "Just read it",
		`action="/shared/`+f.token+`/household"`, `data-gate-close`)
	lacks(t, "the start dialog", got.body, "Sign in with Google", "You need an invitation", `data-testid="shared-add"`)
}

// With it off, the page says an invitation is needed and has no form that could
// make a household (mockup state 5).
func TestPersonInNoHouseholdIsToldToAskForAnInvitationWhenSignupIsOff(t *testing.T) {
	f := newFixture(t)
	got := f.page(t, loneEmail)
	if got.code != http.StatusOK {
		t.Fatalf("status %d", got.code)
	}
	contains(t, "the invitation dialog", got.body,
		`data-testid="shared-gate"`, "You need an invitation", "Ask Smiths for one, and you can add this recipe once you have joined.",
		"This link works until", "Just read it")
	lacks(t, "the invitation dialog", got.body, "Start your household", `name="name"`, "/household", "Sign in with Google", `data-testid="shared-add"`)
}

func (f *fixture) householdOf(t *testing.T, email string) (household.Household, bool) {
	t.Helper()
	h, err := household.New(f.db).ForEmail(context.Background(), email)
	if errors.Is(err, household.ErrNotFound) {
		return household.Household{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return h, true
}

func TestStartingAHouseholdMakesItAndAddsTheRecipeToIt(t *testing.T) {
	f := newFixture(t)
	f.setSignup(t, true)
	got := do(f.handler(t, loneEmail), http.MethodPost, "/shared/"+f.token+"/household", url.Values{"name": {"  The Lones "}})
	if got.code != http.StatusSeeOther || !strings.HasPrefix(got.location, "/recipes/") {
		t.Fatalf("start = %d to %q, want 303 to the copy", got.code, got.location)
	}
	h, ok := f.householdOf(t, loneEmail)
	if !ok || h.Name != "The Lones" {
		t.Fatalf("household = %+v (%v), want one named The Lones", h, ok)
	}
	list, err := f.st.Search(f.asHousehold(h, loneEmail), store.SearchQuery{})
	if err != nil || len(list) != 1 {
		t.Fatalf("the new household's recipes = %v (%v), want the one copy", list, err)
	}
	copied, err := f.st.Get(f.asHousehold(h, loneEmail), list[0].ID)
	if err != nil || copied.SharedFrom == nil || copied.SharedFrom.Household != "Smiths" || copied.Rating != nil {
		t.Errorf("copy = %+v (%v), want an origin from the Smiths and no rating", copied.SharedFrom, err)
	}
	if !strings.HasPrefix(got.location, "/recipes/"+itoa(list[0].ID)) {
		t.Errorf("went to %q, want the copy %d", got.location, list[0].ID)
	}
}

// The server refuses a post while the setting is off; hiding the form is not
// the lock.
func TestStartingAHouseholdIsRefusedWhileSignupIsOff(t *testing.T) {
	f := newFixture(t)
	got := do(f.handler(t, loneEmail), http.MethodPost, "/shared/"+f.token+"/household", url.Values{"name": {"The Lones"}})
	if got.code != http.StatusForbidden {
		t.Errorf("start with the setting off = %d, want 403", got.code)
	}
	if _, ok := f.householdOf(t, loneEmail); ok {
		t.Error("a household was made with the setting off")
	}
}

func TestStartingAHouseholdNeedsAName(t *testing.T) {
	f := newFixture(t)
	f.setSignup(t, true)
	got := do(f.handler(t, loneEmail), http.MethodPost, "/shared/"+f.token+"/household", url.Values{"name": {"   "}})
	if got.code != http.StatusBadRequest {
		t.Errorf("start with no name = %d, want 400", got.code)
	}
	if _, ok := f.householdOf(t, loneEmail); ok {
		t.Error("a household was made with no name")
	}
}

// Only a signed-in person in no household may start one; anyone else is sent
// back to the page, and nothing is made.
func TestStartingAHouseholdIsOnlyForSomeoneInNone(t *testing.T) {
	f := newFixture(t)
	f.setSignup(t, true)
	path := "/shared/" + f.token + "/household"
	form := url.Values{"name": {"Another"}}
	if got := do(f.handler(t, ""), http.MethodPost, path, form); got.code != http.StatusSeeOther || got.location != "/shared/"+f.token {
		t.Errorf("a stranger = %d to %q, want 303 to the page", got.code, got.location)
	}
	if got := do(f.handler(t, joEmail), http.MethodPost, path, form); got.code != http.StatusSeeOther || got.location != "/shared/"+f.token {
		t.Errorf("a member of another household = %d to %q, want 303 to the page", got.code, got.location)
	}
	if got := do(f.handler(t, annEmail), http.MethodPost, path, form); got.code != http.StatusSeeOther || !strings.HasPrefix(got.location, "/recipes/"+itoa(f.recipe)) {
		t.Errorf("the own household = %d to %q, want 303 to its recipe", got.code, got.location)
	}
	var n int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM households`).Scan(&n); err != nil || n != 2 {
		t.Errorf("households = %d (%v), want the two there were", n, err)
	}
}

// failingAdd fails with err, for the case where a household was made and the
// copy then went wrong.
type failingAdd struct {
	shared.Links
	err error
}

func (f failingAdd) Add(context.Context, apisharing.Caller, string) (int64, error) { return 0, f.err }

// A household that was made and a copy that then failed is told to the person:
// the household is ready, the recipe is not in it, and the way on is the shared
// page (where Add is now offered) or, when the link died in between, their
// recipes. The household stays.
func TestFailedAddAfterStartingAHouseholdTellsThemTheHouseholdIsReady(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		status int
		href   string
	}{
		"the copy failed": {errors.New("the copy failed"), http.StatusInternalServerError, `href="/shared/`},
		"the link died":   {apisharing.ErrNotFound, http.StatusNotFound, `href="/recipes"`},
	} {
		f := newFixture(t)
		f.setSignup(t, true)
		h := f.handlerWith(t, loneEmail, failingAdd{f.links, c.err})
		got := do(h, http.MethodPost, "/shared/"+f.token+"/household", url.Values{"name": {"The Lones"}})
		if got.code != c.status || got.location != "" {
			t.Errorf("%s: = %d to %q, want a %d page", name, got.code, got.location, c.status)
		}
		want := c.href
		if c.status == http.StatusInternalServerError {
			want += f.token + `"`
		}
		contains(t, name, got.body, "Your household is ready", "The Lones was made, but the recipe wasn&#39;t added.", want)
		if c.status == http.StatusNotFound {
			lacks(t, name, got.body, `href="/shared/`)
		}
		if _, ok := f.householdOf(t, loneEmail); !ok {
			t.Errorf("%s: the household was rolled back; the page says it was made", name)
		}
	}
}

func TestStartingAHouseholdWithADeadTokenIsTheSame404(t *testing.T) {
	f := newFixture(t)
	f.setSignup(t, true)
	ann := apisharing.Caller{Person: annEmail, Household: f.smiths}
	revoked, err := f.links.Make(f.identity(t, annEmail), ann, f.recipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.links.Revoke(f.identity(t, annEmail), ann, revoked.ID); err != nil {
		t.Fatal(err)
	}
	h := f.handler(t, loneEmail)
	var bodies []string
	for _, tok := range []string{strings.Repeat("z", 22), revoked.Token} {
		got := do(h, http.MethodPost, "/shared/"+tok+"/household", url.Values{"name": {"The Lones"}})
		if got.code != http.StatusNotFound {
			t.Errorf("start with token %s = %d, want 404", tok, got.code)
		}
		bodies = append(bodies, strings.ReplaceAll(got.body, tok, "TOKEN"))
	}
	if bodies[0] != bodies[1] {
		t.Errorf("the 404 bodies differ:\n%q\n%q", bodies[0], bodies[1])
	}
	if _, ok := f.householdOf(t, loneEmail); ok {
		t.Error("a household was made from a dead link")
	}
}

func TestMemberOfTheOwnHouseholdIsSentToTheRecipePage(t *testing.T) {
	f := newFixture(t)
	got := f.page(t, annEmail)
	want := "/recipes/" + itoa(f.recipe) + "-red-wine-braised-short-ribs"
	if got.code != http.StatusFound || got.location != want {
		t.Errorf("own household = %d to %q, want 302 to %q", got.code, got.location, want)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestAddCopiesTheRecipeIntoTheMembersHouseholdAndGoesToIt(t *testing.T) {
	f := newFixture(t)
	h := f.handler(t, joEmail)
	got := do(h, http.MethodPost, "/shared/"+f.token+"/add", url.Values{})
	if got.code != http.StatusSeeOther || !strings.HasPrefix(got.location, "/recipes/") {
		t.Fatalf("add = %d to %q, want 303 to the copy", got.code, got.location)
	}
	list, err := f.st.Search(f.asHousehold(f.joneses, joEmail), store.SearchQuery{})
	if err != nil || len(list) != 1 {
		t.Fatalf("the Joneses' recipes = %v (%v), want the one copy", list, err)
	}
	copied, err := f.st.Get(f.asHousehold(f.joneses, joEmail), list[0].ID)
	if err != nil || copied.SharedFrom == nil || copied.SharedFrom.Household != "Smiths" || copied.Rating != nil {
		t.Errorf("copy = %+v (%v), want an origin from the Smiths and no rating", copied.SharedFrom, err)
	}
	// Pressing it again makes another copy; the Smiths still have one recipe.
	if again := do(h, http.MethodPost, "/shared/"+f.token+"/add", url.Values{}); again.code != http.StatusSeeOther || again.location == got.location {
		t.Errorf("second add = %d to %q, want another copy", again.code, again.location)
	}
	if mine, err := f.st.Search(f.asHousehold(f.smiths, annEmail), store.SearchQuery{}); err != nil || len(mine) != 1 {
		t.Errorf("the Smiths' recipes = %d (%v), want the one they had", len(mine), err)
	}
}

func TestAddNeedsASignedInMemberOfAnotherHousehold(t *testing.T) {
	f := newFixture(t)
	path := "/shared/" + f.token + "/add"
	if got := do(f.handler(t, ""), http.MethodPost, path, url.Values{}); got.code != http.StatusSeeOther || got.location != "/shared/"+f.token {
		t.Errorf("a stranger = %d to %q, want 303 to the page, which marks nothing", got.code, got.location)
	}
	if got := do(f.handler(t, loneEmail), http.MethodPost, path, url.Values{}); got.code != http.StatusForbidden {
		t.Errorf("a person in no household = %d, want 403", got.code)
	}
	if got := do(f.handler(t, annEmail), http.MethodPost, path, url.Values{}); got.code != http.StatusSeeOther || !strings.HasPrefix(got.location, "/recipes/"+itoa(f.recipe)) {
		t.Errorf("the own household = %d to %q, want 303 to its recipe, not a duplicate", got.code, got.location)
	}
	if mine, err := f.st.Search(f.asHousehold(f.smiths, annEmail), store.SearchQuery{}); err != nil || len(mine) != 1 {
		t.Errorf("the Smiths' recipes = %d (%v), want the one they had", len(mine), err)
	}
}

// The picture is served under the share's own path, and stops with the link.
func TestPictureIsServedUnderTheSharesOwnPath(t *testing.T) {
	f := newFixture(t)
	if err := f.media.Put(context.Background(), "recipes/1/v7.webp", []byte("PICTURE"), "image/webp"); err != nil {
		t.Fatal(err)
	}
	h := f.handler(t, "")
	page := f.page(t, "")
	contains(t, "the page", page.body, `/shared/`+f.token+`/picture?v=v7`)
	lacks(t, "the page", page.body, `/recipes/1/picture`)

	got := do(h, http.MethodGet, "/shared/"+f.token+"/picture", nil)
	if got.code != http.StatusOK || got.body != "PICTURE" {
		t.Errorf("picture = %d %q", got.code, got.body)
	}
	link, err := f.links.Resolve(context.Background(), f.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.links.Revoke(f.identity(t, annEmail), apisharing.Caller{Person: annEmail, Household: f.smiths}, link.LinkID); err != nil {
		t.Fatal(err)
	}
	if got := do(h, http.MethodGet, "/shared/"+f.token+"/picture", nil); got.code != http.StatusNotFound {
		t.Errorf("picture after revoking = %d, want 404", got.code)
	}
}

// Who shared: a display name, or the household's name, never the email.
func TestSharedByNamesThePersonOrTheirHouseholdNeverTheEmail(t *testing.T) {
	f := newFixture(t)
	got := f.page(t, "")
	contains(t, "the page", got.body, `data-testid="shared-by-name">Smiths<`)
	lacks(t, "the page", got.body, "ann@", ">ann<")

	ctx := f.identity(t, annEmail)
	if _, err := f.prof.Own(ctx, apiprofile.Caller{Person: annEmail}); err != nil {
		t.Fatal(err)
	}
	if err := f.prof.Rename(ctx, apiprofile.Caller{Person: annEmail}, "Ann <b>B</b>"); err != nil {
		t.Fatal(err)
	}
	got = f.page(t, "")
	contains(t, "the page", got.body, `data-testid="shared-by-name">Ann &lt;b&gt;B&lt;/b&gt;<`)
	lacks(t, "the page", got.body, "ann@")
}

// Scaling stays on the share's own address, and a bad value is the same
// refusal as on the recipe page.
func TestScaleLinksStayOnTheSharedPage(t *testing.T) {
	f := newFixture(t)
	got := do(f.handler(t, ""), http.MethodGet, "/shared/"+f.token+"?scale=2", nil)
	if got.code != http.StatusOK {
		t.Fatalf("scaled = %d", got.code)
	}
	contains(t, "the scaled page", got.body, `hx-get="/shared/`+f.token+`?scale=2"`, "4 tsp")
	lacks(t, "the scaled page", got.body, `href="/recipes/`)
	if bad := do(f.handler(t, ""), http.MethodGet, "/shared/"+f.token+"?scale=zero", nil); bad.code != http.StatusBadRequest {
		t.Errorf("a bad scale = %d, want 400", bad.code)
	}
}

// The sharer's uploaded avatar is served under the share's own path, as an
// anonymous viewer is shown it, and not from the profile's private address.
func TestSharedByAvatarIsServedUnderTheSharesOwnPath(t *testing.T) {
	f := newFixture(t)
	ctx := f.identity(t, annEmail)
	if _, err := f.prof.Own(ctx, apiprofile.Caller{Person: annEmail}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE profiles SET avatar = 'people/ann/avatar/v3.webp' WHERE email = ?`, annEmail); err != nil {
		t.Fatal(err)
	}
	if err := f.media.Put(ctx, "people/ann/avatar/v3.webp", []byte("AVATAR"), "image/webp"); err != nil {
		t.Fatal(err)
	}
	page := f.page(t, "")
	contains(t, "the page", page.body, `src="/shared/`+f.token+`/avatar?v=v3"`)
	lacks(t, "the page", page.body, "/profile/")
	got := do(f.handler(t, ""), http.MethodGet, "/shared/"+f.token+"/avatar", nil)
	if got.code != http.StatusOK || got.body != "AVATAR" {
		t.Errorf("avatar = %d %q", got.code, got.body)
	}
}

func (f *fixture) get(t *testing.T, viewer, path string, cookies ...*http.Cookie) (response, []*http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.handler(t, viewer).ServeHTTP(rec, req)
	return response{rec.Code, rec.Body.String(), rec.Header().Get("Location")}, rec.Result().Cookies()
}

func (f *fixture) post(t *testing.T, viewer, path string, hdr ...string) (response, []*http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	f.handler(t, viewer).ServeHTTP(rec, req)
	return response{rec.Code, rec.Body.String(), rec.Header().Get("Location")}, rec.Result().Cookies()
}

func cookieNamed(cs []*http.Cookie, name string) *http.Cookie {
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// The add that follows sign-in is pending only when the dialog's own sign-in
// route marked it: an address alone, such as a cross-site link to ?add=1, must
// not make a signed-in member add a recipe.
func TestPendingAddNeedsTheMarkTheSignInRouteSets(t *testing.T) {
	f := newFixture(t)
	page := "/shared/" + f.token

	// An address that asks for an add, with no mark, adds nothing.
	got, set := f.get(t, joEmail, page+"?add=1")
	lacks(t, "the page opened with ?add=1", got.body, "data-add-now")
	contains(t, "the page opened with ?add=1", got.body, `data-testid="shared-add"`)
	if cookieNamed(set, "gobbler_share_add") != nil {
		t.Error("a page view set the pending mark")
	}

	// The sign-in route marks it, for a visitor with no identity only.
	got, set = f.post(t, "", page+"/signin")
	mark := cookieNamed(set, "gobbler_share_add")
	if got.code != http.StatusSeeOther || got.location != "/login?next="+url.QueryEscape(page) || mark == nil {
		t.Fatalf("sign-in = %d to %q with mark %v, want 303 to /login and a mark", got.code, got.location, mark)
	}
	if mark.Value != f.token || !mark.HttpOnly || mark.SameSite != http.SameSiteLaxMode || mark.MaxAge <= 0 || mark.Path != "/shared/" {
		t.Errorf("mark = %+v, want the token, HttpOnly, SameSite=Lax, short-lived, under /shared/", mark)
	}
	if got, set := f.post(t, joEmail, page+"/signin"); got.location != page || cookieNamed(set, "gobbler_share_add") != nil {
		t.Errorf("sign-in as a member = %q with a mark %v, want the page and none", got.location, cookieNamed(set, "gobbler_share_add"))
	}

	// Back from sign-in with the mark, the page presses Add once and clears it.
	got, set = f.get(t, joEmail, page, &http.Cookie{Name: "gobbler_share_add", Value: f.token})
	contains(t, "the page with the mark", got.body, "data-add-now")
	if c := cookieNamed(set, "gobbler_share_add"); c == nil || c.MaxAge >= 0 {
		t.Errorf("the mark was not cleared: %+v", c)
	}
	// A mark for another token is not this page's, and is cleared too.
	got, _ = f.get(t, joEmail, page, &http.Cookie{Name: "gobbler_share_add", Value: "some-other-token"})
	lacks(t, "the page with another share's mark", got.body, "data-add-now")
}

// The preview of a shared recipe's video is served under the share's own path,
// and the player draws it from there, not from the recipe's private route.
func TestSharedVideoThumbnailIsServedUnderTheSharesPath(t *testing.T) {
	f := newFixture(t)
	page := f.page(t, "")
	lacks(t, "the page before an image is stored", page.body, `data-testid="video-thumbnail"`)
	contains(t, "the page", page.body, `data-testid="video"`)

	if err := f.st.SaveThumbnail(f.asHousehold(f.smiths, annEmail), "dQw4w9WgXcQ", []byte("PNG"), "image/png"); err != nil {
		t.Fatal(err)
	}
	page = f.page(t, "")
	contains(t, "the page", page.body, `src="/shared/`+f.token+`/thumbnail"`)
	lacks(t, "the page", page.body, "/video/thumbnail", "/recipes/")
	got := do(f.handler(t, ""), http.MethodGet, "/shared/"+f.token+"/thumbnail", nil)
	if got.code != http.StatusOK || got.body != "PNG" {
		t.Errorf("thumbnail = %d %q", got.code, got.body)
	}
}

// The ETag names the picture's version only: the media key holds the recipe's id.
func TestPictureETagHoldsNoRecipeId(t *testing.T) {
	f := newFixture(t)
	if err := f.media.Put(context.Background(), "recipes/1/v7.webp", []byte("PICTURE"), "image/webp"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/shared/"+f.token+"/picture", nil)
	rec := httptest.NewRecorder()
	f.handler(t, "").ServeHTTP(rec, req)
	if tag := rec.Header().Get("ETag"); tag != `"v7"` {
		t.Errorf("ETag = %s, want only the version", tag)
	}
}

// The sign-in route marks the add as pending, so it must not be reachable from
// another site: it answers POST only, behind the router's cross-origin
// protection, and a GET or a cross-site POST sets no mark.
func TestSignInSetsNoMarkForAGetOrACrossSitePost(t *testing.T) {
	f := newFixture(t)
	path := "/shared/" + f.token + "/signin"
	for name, hdr := range map[string][]string{
		"a cross-site POST":            {"Sec-Fetch-Site", "cross-site"},
		"a POST from a foreign origin": {"Origin", "https://attacker.example"},
	} {
		got, set := f.post(t, "", path, hdr...)
		if got.code != http.StatusForbidden || cookieNamed(set, "gobbler_share_add") != nil {
			t.Errorf("%s = %d with a mark %v, want 403 and none", name, got.code, cookieNamed(set, "gobbler_share_add"))
		}
	}
	got, set := f.get(t, "", path)
	if got.code != http.StatusMethodNotAllowed || cookieNamed(set, "gobbler_share_add") != nil {
		t.Errorf("a GET = %d with a mark %v, want 405 and none", got.code, cookieNamed(set, "gobbler_share_add"))
	}
	if got, set := f.post(t, "", path, "Sec-Fetch-Site", "same-origin"); got.code != http.StatusSeeOther || cookieNamed(set, "gobbler_share_add") == nil {
		t.Errorf("a same-origin POST = %d with a mark %v, want 303 and one", got.code, cookieNamed(set, "gobbler_share_add"))
	}
}
