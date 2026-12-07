package operator_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/apikey"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/media"
	"github.com/kaecyra/gobbler/internal/oauth"
	"github.com/kaecyra/gobbler/internal/profile"
	"github.com/kaecyra/gobbler/internal/session"
	"github.com/kaecyra/gobbler/internal/web"
	"github.com/kaecyra/gobbler/internal/web/signin"
)

const mcpInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

const pkceVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

// After the operator deletes a household that still has members, none of the
// former members' credentials admits them to a household page or to MCP: not
// a session, a personal API key, an OAuth token, nor the household's own key
// (ADR-00062). A member's delete runs no leave hooks, and the operator's runs
// the same deletion, so this is the end state the cascade and the membership
// check give, proved through the real router as production wires it.
func TestAfterTheOperatorDeletesAHouseholdNoFormerMemberCredentialAdmits(t *testing.T) {
	ctx := context.Background()
	const root, ann, cy = "root@example.com", "ann@example.com", "cy@example.com"
	cfg := config.Config{
		Server:    config.Server{ListenAddr: "0.0.0.0:8080", DataDir: t.TempDir()},
		OIDC:      config.OIDC{Issuer: "https://issuer.test", ClientID: "c", PublicBaseURL: "https://gobbler.test"},
		Operator:  config.Operator{Emails: []string{root}},
		Ingestion: config.Ingestion{ConfidenceThreshold: 0.7, FetchTimeout: time.Second, UserAgent: "test"},
		MCP:       config.MCP{Rate: 100, Burst: 100},
	}
	d, err := db.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewJSONHandler(io.Discard, nil))
	sessions, err := session.New(d, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(cfg, auth.WithSessions(sessions, "/login"), auth.WithLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	si, err := signin.New(signin.Settings{Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, PublicBaseURL: cfg.OIDC.PublicBaseURL, Lifetime: time.Hour}, sessions)
	if err != nil {
		t.Fatal(err)
	}
	router, err := web.New(web.Deps{
		Config: cfg, DB: d, Auth: a, SignIn: si, Sessions: sessions, Backup: idleBackup{}, Logger: quiet,
		Avatars: profile.NewAvatars(ctx, profile.New(d), media.NewLocal(t.TempDir()), quiet),
	})
	if err != nil {
		t.Fatal(err)
	}

	hs := household.New(d)
	h, err := hs.Create(ctx, "Alpha", ann)
	if err != nil {
		t.Fatal(err)
	}
	code, err := hs.Invite(ctx, household.Invite{Kind: household.KindJoin, Email: cy, HouseholdID: h.ID, IssuedBy: ann})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hs.Accept(ctx, code, cy, ""); err != nil {
		t.Fatal(err)
	}

	cookie := func(email string) *http.Cookie {
		t.Helper()
		tok, err := sessions.Create(ctx, email, session.Client{})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: auth.SessionCookie, Value: tok}
	}
	keys := apikey.New(d)
	personal := func(email string) string {
		t.Helper()
		s, err := keys.CreatePersonal(ctx, email, "k", 0)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	grants := oauth.New(d)
	token := func(email string) string {
		t.Helper()
		const redirect = "https://app.example/cb"
		c, err := grants.IssueCode(ctx, oauth.AuthRequest{
			Owner: email, ClientID: "gobc_test", ClientName: "Test", RedirectURI: redirect,
			CodeChallenge: oauth.Challenge(pkceVerifier), Resource: "https://gobbler.test/mcp",
		})
		if err != nil {
			t.Fatal(err)
		}
		toks, err := grants.ExchangeCode(ctx, oauth.ExchangeRequest{Code: c, ClientID: "gobc_test", RedirectURI: redirect, Verifier: pkceVerifier, Resource: "https://gobbler.test/mcp"})
		if err != nil {
			t.Fatal(err)
		}
		return toks.Access
	}
	householdKey, err := keys.CreateHousehold(ctx, h.ID, ann, "agent", 0)
	if err != nil {
		t.Fatal(err)
	}

	page := func(c *http.Cookie) int {
		r := httptest.NewRequest(http.MethodGet, "/recipes", nil)
		r.AddCookie(c)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		return rec.Code
	}
	mcp := func(secret string) int {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpInitialize))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		return rec.Code
	}

	type creds struct {
		cookie          *http.Cookie
		personal, token string
	}
	members := map[string]creds{}
	for _, e := range []string{ann, cy} {
		members[e] = creds{cookie: cookie(e), personal: personal(e), token: token(e)}
		c := members[e]
		if got := page(c.cookie); got != http.StatusOK {
			t.Fatalf("control: %s's session on /recipes = %d, want 200", e, got)
		}
		for name, secret := range map[string]string{"personal key": c.personal, "OAuth token": c.token} {
			if got := mcp(secret); got != http.StatusOK {
				t.Fatalf("control: %s's %s on /mcp = %d, want 200", e, name, got)
			}
		}
	}
	if got := mcp(householdKey); got != http.StatusOK {
		t.Fatalf("control: the household key on /mcp = %d, want 200", got)
	}

	form := url.Values{"confirm": {"Alpha"}}
	r := httptest.NewRequest(http.MethodPost, "/operator/households/"+strconv.FormatInt(h.ID, 10)+"/delete", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie(root))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("operator delete = %d:\n%s", rec.Code, rec.Body.String())
	}

	for e, c := range members {
		if got := page(c.cookie); got/100 == 2 {
			t.Errorf("%s's session still opens /recipes after the delete", e)
		}
		for name, secret := range map[string]string{"personal key": c.personal, "OAuth token": c.token} {
			if got := mcp(secret); got < 400 {
				t.Errorf("%s's %s on /mcp after the delete = %d, want a refusal", e, name, got)
			}
		}
	}
	if got := mcp(householdKey); got < 400 {
		t.Errorf("the household key on /mcp after the delete = %d, want a refusal", got)
	}
}
