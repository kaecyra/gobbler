package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/apikey"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/mcp"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/session"
	"github.com/kaecyra/gobbler/internal/store"
	"github.com/kaecyra/gobbler/internal/web/layout"
	"github.com/kaecyra/gobbler/internal/web/signin"
)

// The MCP endpoint's admission (ADR-00031, ADR-00034): a bearer credential and
// the membership check of its owner, never the session.

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

// bearerSite is the production router (no bypass, sign-in configured) with the
// settings the MCP endpoint needs.
type bearerSite struct {
	r        *chi.Mux
	db       *sql.DB
	sessions *session.Store
}

func newBearerSite(t *testing.T) *bearerSite {
	t.Helper()
	s := &bearerSite{db: testDB(t)}
	cfg := prodConfig()
	cfg.Ingestion = config.Ingestion{ConfidenceThreshold: 0.7, FetchTimeout: time.Second, UserAgent: "test"}
	cfg.MCP = config.MCP{Rate: 100, Burst: 100}
	var err error
	if s.sessions, err = session.New(s.db, time.Hour); err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(cfg, auth.WithSessions(s.sessions, layout.SignInPath), auth.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	si, err := signin.New(signin.Settings{Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, PublicBaseURL: cfg.OIDC.PublicBaseURL, Lifetime: time.Hour}, s.sessions)
	if err != nil {
		t.Fatal(err)
	}
	s.r, err = newRouter(Deps{Config: cfg, DB: s.db, Avatars: testAvatars(t, s.db), Auth: a, SignIn: si, Sessions: s.sessions, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *bearerSite) do(method, target string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.r.ServeHTTP(rec, r)
	return rec
}

func (s *bearerSite) mcp(secret string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initialize))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if secret != "" {
		r.Header.Set("Authorization", "Bearer "+secret)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.r.ServeHTTP(rec, r)
	return rec
}

func (s *bearerSite) member(t *testing.T, name, email string) household.Household {
	t.Helper()
	h, err := household.New(s.db).Create(context.Background(), name, email)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestMCPWithoutAValidKeyIs401NotARedirect(t *testing.T) {
	s := newBearerSite(t)
	keys := apikey.New(s.db)
	s.member(t, "Smiths", "ann@example.com")
	expired, err := keys.CreatePersonal(context.Background(), "ann@example.com", "old", time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	for name, secret := range map[string]string{"missing": "", "unknown": "gob_unknown", "expired": expired} {
		rec := s.mcp(secret, nil)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != metadataChallenge || rec.Header().Get("Location") != "" {
			t.Errorf("%s: = %d, WWW-Authenticate %q, Location %q; want 401 %s and no redirect", name, rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Header().Get("Location"), metadataChallenge)
		}
	}
	// A GET, which the session layer would redirect to sign-in, is the same.
	rec := s.do(http.MethodGet, "/mcp", nil)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("Location") != "" {
		t.Errorf("GET /mcp = %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestASessionCookieAloneNeverAuthenticatesMCP(t *testing.T) {
	s := newBearerSite(t)
	s.member(t, "Smiths", "ann@example.com")
	token, err := s.sessions.Create(context.Background(), "ann@example.com", session.Client{})
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: auth.SessionCookie, Value: token}
	// The cookie is good: it opens an HTML page of the same member.
	if rec := s.do(http.MethodGet, "/recipes", cookie); rec.Code != http.StatusOK {
		t.Fatalf("control: GET /recipes with the cookie = %d, want 200", rec.Code)
	}
	if rec := s.mcp("", cookie); rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != metadataChallenge {
		t.Errorf("POST /mcp with a session cookie = %d (%q), want 401 %s", rec.Code, rec.Header().Get("WWW-Authenticate"), metadataChallenge)
	}
}

func TestAKeyDoesNotAuthenticateAnHTMLPage(t *testing.T) {
	s := newBearerSite(t)
	s.member(t, "Smiths", "ann@example.com")
	secret, err := apikey.New(s.db).CreatePersonal(context.Background(), "ann@example.com", "k", 0)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/recipes", nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	s.r.ServeHTTP(rec, r)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("GET /recipes with only a key = %d %q, want the sign-in redirect", rec.Code, rec.Header().Get("Location"))
	}
}

func TestAKeyWhoseOwnerIsNotAMemberIsRefused(t *testing.T) {
	s := newBearerSite(t)
	s.member(t, "Smiths", "ann@example.com")
	// The key exists and is live, but its owner belongs to no household.
	secret, err := apikey.New(s.db).CreatePersonal(context.Background(), "nobody@example.com", "k", 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := s.mcp(secret, nil)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "not-a-member") {
		t.Errorf("= %d %q, want a plain 403", rec.Code, rec.Body.String())
	}
}

func TestMembersAndHouseholdsKeysAreAdmitted(t *testing.T) {
	s := newBearerSite(t)
	ctx := context.Background()
	h := s.member(t, "Smiths", "ann@example.com")
	keys := apikey.New(s.db)
	personal, _ := keys.CreatePersonal(ctx, "ann@example.com", "p", 0)
	shared, err := keys.CreateHousehold(ctx, h.ID, "ann@example.com", "h", 0)
	if err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{"personal": personal, "household": shared} {
		if rec := s.mcp(secret, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"serverInfo"`) {
			t.Errorf("%s key: initialize = %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestRevokingAMemberRefusesTheirKeyAtOnce(t *testing.T) {
	s := newBearerSite(t)
	ctx := context.Background()
	h := s.member(t, "Smiths", "ann@example.com")
	hs := household.New(s.db)
	hs.OnMemberLeave(apikey.New(s.db).RevokeForMember)
	code, err := hs.Invite(ctx, household.Invite{Kind: household.KindJoin, Email: "bob@example.com", HouseholdID: h.ID, IssuedBy: "ann@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hs.Accept(ctx, code, "bob@example.com", ""); err != nil {
		t.Fatal(err)
	}
	secret, _ := apikey.New(s.db).CreatePersonal(ctx, "bob@example.com", "p", 0)
	if rec := s.mcp(secret, nil); rec.Code != http.StatusOK {
		t.Fatalf("before: %d", rec.Code)
	}
	if err := hs.Remove(ctx, h.ID, "ann@example.com", "bob@example.com"); err != nil {
		t.Fatal(err)
	}
	if rec := s.mcp(secret, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("after removal = %d, want 401", rec.Code)
	}
}

// /mcp reads household data, so it is never a public path (ADR-00029); it is
// the bearer endpoint, which Admits to a member alone like any private page.
func TestMCPIsABearerPathAndNotAPublicOne(t *testing.T) {
	for _, p := range []string{"/mcp", "/mcp/", "/mcp/x"} {
		if layout.IsPublic(p) || !layout.IsBearerPath(p) || layout.Admits(p, false, false) || !layout.Admits(p, true, false) {
			t.Errorf("%s: public=%v bearer=%v admits non-member=%v member=%v", p, layout.IsPublic(p), layout.IsBearerPath(p), layout.Admits(p, false, false), layout.Admits(p, true, false))
		}
	}
	for _, p := range []string{"/mcpx", "/m", "/recipes/mcp"} {
		if layout.IsBearerPath(p) {
			t.Errorf("%s is a bearer path", p)
		}
	}
}

// A draft an agent makes over MCP waits on the ingest review screen for the
// members of its household, and for nobody else (ADR-00006, ADR-00018,
// ADR-00034). The router shares one pending table between the two.
func TestAnMCPDraftOpensOnTheReviewScreenOfItsHouseholdOnly(t *testing.T) {
	cfg := devConfig()
	cfg.Ingestion = config.Ingestion{ConfidenceThreshold: 0.7, FetchTimeout: time.Second, UserAgent: "test"}
	cfg.MCP = config.MCP{Rate: 100, Burst: 100}
	d := testDB(t)
	r := testRouter(t, cfg, Deps{DB: d})
	do(r, http.MethodGet, "/healthz", auth.DevEmail)
	// The dev households are seeded by the first request that needs them.
	if rec := do(r, http.MethodGet, "/", auth.DevEmail); rec.Code != http.StatusOK {
		t.Fatalf("seed: %d", rec.Code)
	}
	secret, err := apikey.New(d).CreatePersonal(context.Background(), auth.DevEmail, "agent", 0)
	if err != nil {
		t.Fatal(err)
	}
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_recipe_draft","arguments":{"name":"Agent flour toast","ingredients":["2 cups flour"],"steps":["Mix well."]}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(call))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var out struct {
		Result struct {
			StructuredContent struct {
				ReviewPath string `json:"review_path"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !strings.HasPrefix(out.Result.StructuredContent.ReviewPath, "/ingest/") {
		t.Fatalf("create_recipe_draft = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	path := out.Result.StructuredContent.ReviewPath
	if rec := do(r, http.MethodGet, path, auth.DevEmail); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Agent flour toast") {
		t.Errorf("the draft's own household: GET %s = %d", path, rec.Code)
	}
	if rec := do(r, http.MethodGet, path, auth.DevOtherEmail); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Agent flour toast") {
		t.Errorf("another household: GET %s = %d, want 404 without the draft", path, rec.Code)
	}
}

// asMember returns a context carrying h and the verified identity of email,
// which only the auth middleware can mint, for writing fixtures straight to the
// recipe store.
func asMember(t *testing.T, h household.Household, email string) context.Context {
	t.Helper()
	a, err := auth.New(devConfig())
	if err != nil {
		t.Fatal(err)
	}
	var got context.Context
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(household.WithContext(context.Background(), h))
	req.Header.Set(auth.DevIdentityHeader, email)
	a.Middleware(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Context() })).ServeHTTP(httptest.NewRecorder(), req)
	if got == nil {
		t.Fatal("the auth middleware did not call the handler")
	}
	return got
}

func (s *bearerSite) cookie(t *testing.T, email string) *http.Cookie {
	t.Helper()
	token, err := s.sessions.Create(context.Background(), email, session.Client{})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: auth.SessionCookie, Value: token}
}

const suspendedText = "Your household is suspended"

// ADR-00062 obligation 5: while a household is suspended, its member's pages
// answer with the suspended page, their profile and sign-out still open, MCP
// with the member's OAuth token, personal key or the household's key is 403,
// its share link answers 404 on every route, and its invitation cannot be
// accepted. Another household is untouched. Unsuspending restores every one of
// these with no other step.
func TestASuspendedHouseholdIsClosedUntilUnsuspended(t *testing.T) {
	s := newBearerSite(t)
	ctx := context.Background()
	const ann, jo, bob = "ann@example.com", "jo@example.com", "bob@example.com"
	smiths := s.member(t, "Smiths", ann)
	s.member(t, "Joneses", jo)
	hs := household.New(s.db)
	keys := apikey.New(s.db)
	personal, err := keys.CreatePersonal(ctx, ann, "p", 0)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := keys.CreateHousehold(ctx, smiths.ID, ann, "h", 0)
	if err != nil {
		t.Fatal(err)
	}
	credentials := map[string]string{
		"personal key": personal, "household key": shared,
		"OAuth token": s.token(t, ann, "https://gobbler.test/mcp"),
	}

	recipes := store.New(s.db)
	annCtx := asMember(t, smiths, ann)
	id, err := recipes.Create(annCtx, recipe.Recipe{Name: "Suspended toast", Components: []recipe.Component{{Steps: []recipe.Step{{ID: "s1", Text: "Toast it."}}}}})
	if err != nil {
		t.Fatal(err)
	}
	const token = "SuspendedToken0123456z"
	if _, err := recipes.MakeShareLink(annCtx, id, token); err != nil {
		t.Fatal(err)
	}
	code, err := hs.Invite(ctx, household.Invite{Kind: household.KindJoin, Email: bob, HouseholdID: smiths.ID, IssuedBy: ann})
	if err != nil {
		t.Fatal(err)
	}
	annCookie, joCookie, bobCookie := s.cookie(t, ann), s.cookie(t, jo), s.cookie(t, bob)
	sharePaths := []struct{ method, path string }{
		{http.MethodGet, "/shared/" + token},
		{http.MethodGet, "/shared/" + token + "/picture"},
		{http.MethodGet, "/shared/" + token + "/avatar"},
		{http.MethodGet, "/shared/" + token + "/thumbnail"},
		{http.MethodPost, "/shared/" + token + "/signin"},
		{http.MethodPost, "/shared/" + token + "/add"},
		{http.MethodPost, "/shared/" + token + "/household"},
	}

	if err := hs.Suspend(ctx, smiths.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/recipes", fmt.Sprintf("/recipes/%d", id), "/household", "/no/such/page"} {
		rec := s.do(http.MethodGet, p, annCookie)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), suspendedText) || strings.Contains(rec.Body.String(), "Suspended toast") {
			t.Errorf("suspended member GET %s = %d, want 403 with the suspended page and no recipe", p, rec.Code)
		}
	}
	if rec := s.do(http.MethodGet, "/not-a-member", annCookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), suspendedText) {
		t.Errorf("suspended member GET /not-a-member = %d, want 200 with the suspended page", rec.Code)
	}
	// /profile sends the viewer on to their own profile page.
	if rec := s.do(http.MethodGet, layout.ProfilePath, annCookie); rec.Code != http.StatusSeeOther {
		t.Errorf("suspended member GET %s = %d, want 303 to their profile", layout.ProfilePath, rec.Code)
	} else if own := rec.Header().Get("Location"); s.do(http.MethodGet, own, annCookie).Code != http.StatusOK {
		t.Errorf("suspended member GET %s = %d, want 200", own, s.do(http.MethodGet, own, annCookie).Code)
	}
	for name, secret := range credentials {
		if rec := s.mcp(secret, nil); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "suspended") {
			t.Errorf("%s while suspended: MCP = %d %q, want 403", name, rec.Code, rec.Body.String())
		}
	}
	for _, p := range sharePaths {
		rec := s.do(p.method, p.path, joCookie)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Suspended toast") {
			t.Errorf("share link while suspended: %s %s = %d, want 404", p.method, p.path, rec.Code)
		}
	}
	if n := recipeCount(t, s.db); n != 1 {
		t.Errorf("recipes after the refused add = %d, want 1", n)
	}
	accept := layout.InvitationsPath + "/" + code + "/accept"
	if rec := s.do(http.MethodPost, accept, bobCookie); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "This household is suspended") {
		t.Errorf("accept while suspended = %d, want 403 saying the household is suspended", rec.Code)
	}
	if rec := s.do(http.MethodGet, "/recipes", joCookie); rec.Code != http.StatusOK {
		t.Errorf("another household's member while one is suspended: GET /recipes = %d, want 200", rec.Code)
	}
	// Sign-out is the last check while suspended: it ends Ann's session.
	if rec := s.do(http.MethodPost, layout.SignOutPath, annCookie); rec.Code != http.StatusSeeOther {
		t.Errorf("suspended member sign-out = %d, want 303", rec.Code)
	}

	if err := hs.Unsuspend(ctx, smiths.ID); err != nil {
		t.Fatal(err)
	}
	annCookie = s.cookie(t, ann)
	if rec := s.do(http.MethodGet, "/recipes", annCookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Suspended toast") {
		t.Errorf("after unsuspending GET /recipes = %d, want 200 with the recipe", rec.Code)
	}
	for name, secret := range credentials {
		if rec := s.mcp(secret, nil); rec.Code != http.StatusOK {
			t.Errorf("%s after unsuspending: MCP = %d %q, want 200", name, rec.Code, rec.Body.String())
		}
	}
	if rec := s.do(http.MethodGet, "/shared/"+token, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Suspended toast") {
		t.Errorf("share link after unsuspending = %d, want 200 with the recipe", rec.Code)
	}
	if rec := s.do(http.MethodPost, "/shared/"+token+"/add", joCookie); rec.Code != http.StatusSeeOther {
		t.Errorf("add from the share link after unsuspending = %d, want 303", rec.Code)
	}
	if rec := s.do(http.MethodPost, accept, bobCookie); rec.Code != http.StatusSeeOther {
		t.Errorf("accept after unsuspending = %d, want 303", rec.Code)
	}
	if h, err := hs.ForEmail(ctx, bob); err != nil || h.ID != smiths.ID {
		t.Errorf("Bob after accepting = %+v, %v, want a member of the Smiths", h, err)
	}
}

// ADR-00062 obligation 6, the MCP side: the operator's note on a household is
// in no answer its members' credentials get.
func TestTheOperatorNoteIsInNoMCPAnswer(t *testing.T) {
	s := newBearerSite(t)
	ctx := context.Background()
	const ann, note = "ann@example.com", "operator-note-7f3a: owes a backup"
	smiths := s.member(t, "Smiths", ann)
	hs := household.New(s.db)
	if err := hs.SetOperatorNote(ctx, smiths.ID, note); err != nil {
		t.Fatal(err)
	}
	if err := hs.SetHouseStyle(ctx, smiths.ID, "Metric first."); err != nil {
		t.Fatal(err)
	}
	if _, err := store.New(s.db).Create(asMember(t, smiths, ann), recipe.Recipe{Name: "Noted toast", Components: []recipe.Component{{Steps: []recipe.Step{{ID: "s1", Text: "Toast it."}}}}}); err != nil {
		t.Fatal(err)
	}
	keys := apikey.New(s.db)
	personal, err := keys.CreatePersonal(ctx, ann, "p", 0)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := keys.CreateHousehold(ctx, smiths.ID, ann, "h", 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := []string{
		initialize,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_house_style","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_recipes","arguments":{}}}`,
	}
	for name, secret := range map[string]string{"personal key": personal, "household key": shared} {
		for _, body := range calls {
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			r.Header.Set("Authorization", "Bearer "+secret)
			rec := httptest.NewRecorder()
			s.r.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %s = %d %s", name, body, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "operator-note-7f3a") {
				t.Errorf("%s: %s carried the operator note:\n%s", name, body, rec.Body.String())
			}
		}
	}
}

func recipeCount(t *testing.T, d *sql.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM recipes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ADR-00062: an operator who is a member of a suspended household keeps the
// operator pages, which do not depend on membership (ADR-00018).
func TestASuspendedOperatorKeepsTheOperatorPages(t *testing.T) {
	cfg := devConfig()
	cfg.Operator = config.Operator{Emails: []string{auth.DevEmail}}
	d := testDB(t)
	r := testRouter(t, cfg, Deps{DB: d, Backup: idleBackup{}})
	if rec := do(r, http.MethodGet, "/", auth.DevEmail); rec.Code != http.StatusOK {
		t.Fatalf("seed: %d", rec.Code)
	}
	hs := household.New(d)
	h, err := hs.ForEmail(context.Background(), auth.DevEmail)
	if err != nil {
		t.Fatal(err)
	}
	if err := hs.Suspend(context.Background(), h.ID); err != nil {
		t.Fatal(err)
	}
	if rec := do(r, http.MethodGet, "/recipes", auth.DevEmail); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), suspendedText) {
		t.Errorf("GET /recipes = %d, want 403 with the suspended page", rec.Code)
	}
	if rec := do(r, http.MethodGet, "/operator/settings", auth.DevEmail); rec.Code != http.StatusOK {
		t.Errorf("GET /operator/settings = %d, want 200", rec.Code)
	}
}

// ADR-00062 counts any request from a member: a personal credential's MCP
// requests record its owner as seen, at most once an hour, through the
// session's throttle. A household key acts as no member and records nobody.
func TestBearerRequestsRecordTheOwnerSeenAtMostOnceAnHour(t *testing.T) {
	clock := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	d := testDB(t)
	hs := household.New(d)
	h, err := hs.Create(context.Background(), "Smiths", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	counter := &seenCounter{Store: hs}
	throttle := newSeenThrottle(func() time.Time { return clock })
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	m := membershipAt(counter, config.Operator{}, throttle)(ok)
	call := func(c mcp.Credential) int {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req = req.WithContext(mcp.WithCredential(req.Context(), c))
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, req)
		return rec.Code
	}
	start := clock
	for i := range 121 {
		clock = start.Add(time.Duration(i) * time.Minute)
		if code := call(mcp.Credential{Kind: mcp.KindAPIKey, ID: 1, Email: "ann@example.com"}); code != http.StatusOK {
			t.Fatalf("request %d = %d", i, code)
		}
	}
	if counter.writes != 3 {
		t.Errorf("121 requests over 2h wrote last_seen_at %d times, want 3 (at 0, 1h and 2h)", counter.writes)
	}
	var seen sql.NullString
	if err := d.QueryRow(`SELECT last_seen_at FROM household_members WHERE email = ?`, "ann@example.com").Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if want := "2026-12-06T11:00:00.000000000Z"; seen.String != want {
		t.Errorf("last_seen_at = %q, want %q", seen.String, want)
	}
	before := counter.writes
	clock = clock.Add(2 * time.Hour)
	if code := call(mcp.Credential{Kind: mcp.KindAPIKey, ID: 2, Email: "ann@example.com", HouseholdID: h.ID, HouseholdName: h.Name}); code != http.StatusOK {
		t.Fatalf("household key = %d", code)
	}
	if counter.writes != before {
		t.Errorf("a household key's request recorded someone as seen")
	}
}
