package operator

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/household"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/profile"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/store"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// householdsEnv is the households pages over a real store, with the dev
// identity (auth.DevEmail) as the one operator.
type householdsEnv struct {
	db   *sql.DB
	hs   *household.Store
	deps Deps
}

func newHouseholdsEnv(t *testing.T) *householdsEnv {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, config.Config{Server: config.Server{DataDir: t.TempDir()}})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := db.Migrate(ctx, d, db.Migrations()); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	hs := household.New(d)
	svc, err := apihouseholds.New(apihouseholds.Deps{Households: hs, Operators: config.Operator{Emails: []string{auth.DevEmail}}})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := svc.Admin(hs, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &householdsEnv{db: d, hs: hs, deps: Deps{Admin: admin}}
}

func (e *householdsEnv) do(t *testing.T, asOperator bool, method, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	ctx := verified(t, req)
	if asOperator {
		ctx = layout.WithOperator(ctx)
	}
	rec := httptest.NewRecorder()
	Routes(e.deps).ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func (e *householdsEnv) create(t *testing.T, name, email string) household.Household {
	t.Helper()
	h, err := e.hs.Create(context.Background(), name, email)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (e *householdsEnv) join(t *testing.T, h household.Household, by, email string) {
	t.Helper()
	ctx := context.Background()
	code, err := e.hs.Invite(ctx, household.Invite{Kind: household.KindJoin, Email: email, HouseholdID: h.ID, IssuedBy: by})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.hs.Accept(ctx, code, email, ""); err != nil {
		t.Fatal(err)
	}
}

func path(h household.Household, rest string) string {
	return "/households/" + strconv.FormatInt(h.ID, 10) + rest
}

var rowPattern = regexp.MustCompile(`(?s)<tbody data-testid="household-row">.*?</tbody>`)

// row returns the list's row of the household named name.
func row(t *testing.T, page, name string) string {
	t.Helper()
	for _, r := range rowPattern.FindAllString(page, -1) {
		if strings.Contains(r, `data-testid="household-name">`+name+`<`) {
			return r
		}
	}
	t.Fatalf("no row for %s in:\n%s", name, page)
	return ""
}

func (e *householdsEnv) list(t *testing.T) string {
	t.Helper()
	rec := e.do(t, true, http.MethodGet, "/households", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /households = %d:\n%s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// ADR-00062: the pages and their actions are an operator's alone.
func TestHouseholdsPagesRefuseANonOperator(t *testing.T) {
	e := newHouseholdsEnv(t)
	h := e.create(t, "Alpha", "ann@example.com")
	form := url.Values{"name": {"Hijacked"}, "note": {"x"}, "confirm": {"Alpha"}}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/households"},
		{http.MethodGet, path(h, "")},
		{http.MethodPost, path(h, "/rename")},
		{http.MethodPost, path(h, "/note")},
		{http.MethodPost, path(h, "/suspend")},
		{http.MethodPost, path(h, "/unsuspend")},
		{http.MethodPost, path(h, "/delete")},
	} {
		if rec := e.do(t, false, c.method, c.path, form); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as a non-operator = %d, want 403", c.method, c.path, rec.Code)
		}
	}
	got, err := e.hs.ForEmail(context.Background(), "ann@example.com")
	if err != nil || got.Name != "Alpha" {
		t.Errorf("after the refused requests the household is %+v (%v), want Alpha unchanged", got, err)
	}
}

// ADR-00062 obligation 3: the founder is the earliest-joined remaining member,
// shown by display name (or the email's local part, ADR-00032) and email, and
// the next one takes the column when the founder leaves.
func TestHouseholdsListShowsTheEarliestRemainingMemberAsFounder(t *testing.T) {
	ctx := context.Background()
	e := newHouseholdsEnv(t)
	h := e.create(t, "Alpha", "ann@example.com")
	e.join(t, h, "ann@example.com", "cy@example.com")
	profiles := profile.New(e.db)
	if _, err := profiles.Ensure(ctx, "cy@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := profiles.Rename(ctx, "cy@example.com", "Cy Young"); err != nil {
		t.Fatal(err)
	}

	r := row(t, e.list(t), "Alpha")
	if !regexp.MustCompile(`household-founder">\s*ann\s*<`).MatchString(r) {
		t.Errorf("founder is not shown by the email's local part:\n%s", r)
	}
	if !strings.Contains(r, "ann@example.com") || strings.Contains(r, "cy@example.com") {
		t.Errorf("founder column does not name Ann alone:\n%s", r)
	}
	if !strings.Contains(r, `data-testid="household-members">2<`) {
		t.Errorf("member count is not 2:\n%s", r)
	}

	if err := e.hs.Leave(ctx, "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	r = row(t, e.list(t), "Alpha")
	if !strings.Contains(r, "Cy Young") || !strings.Contains(r, "cy@example.com") || strings.Contains(r, "ann@example.com") {
		t.Errorf("after the founder left the column does not name the next member:\n%s", r)
	}
}

// fillHousehold gives h a recipe with a note and a house style, each holding
// marker, so a page that shows any of them is caught.
func fillHousehold(t *testing.T, e *householdsEnv, h household.Household, marker string) {
	t.Helper()
	a, err := auth.New(config.Config{Server: config.Server{ListenAddr: "127.0.0.1:8080", DevAuthBypass: true}})
	if err != nil {
		t.Fatal(err)
	}
	var ctx context.Context
	a.Middleware(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	ctx = household.WithContext(ctx, h)
	s := store.New(e.db)
	id, err := s.CreateWithSnapshots(ctx, recipe.Recipe{
		Name: marker + " recipe",
		Components: []recipe.Component{{
			Lines: []recipe.IngredientLine{{Rule: quantity.RuleLinear, Raw: marker + " ingredient"}},
			Steps: []recipe.Step{{ID: "s1", Text: marker + " step"}},
		}},
	}, store.SnapshotInput{Kind: store.SnapshotText, Content: []byte(marker + " source")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddNote(ctx, id, marker+" note", false); err != nil {
		t.Fatal(err)
	}
	if err := e.hs.SetHouseStyle(context.Background(), h.ID, marker+" house style"); err != nil {
		t.Fatal(err)
	}
}

// ADR-00062 obligation 4: the pages show metadata about a household and
// nothing it wrote but its name.
func TestHouseholdsPagesShowNoHouseholdContent(t *testing.T) {
	e := newHouseholdsEnv(t)
	h := e.create(t, "Alpha", "ann@example.com")
	const marker = "zzsecret"
	fillHousehold(t, e, h, marker)

	list := e.list(t)
	if !strings.Contains(row(t, list, "Alpha"), `data-testid="household-recipes">1<`) {
		t.Errorf("the recipe is not counted:\n%s", row(t, list, "Alpha"))
	}
	one := e.do(t, true, http.MethodGet, path(h, ""), nil)
	if one.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", path(h, ""), one.Code)
	}
	for name, body := range map[string]string{"the list": list, "the household's page": one.Body.String()} {
		if strings.Contains(strings.ToLower(body), marker) {
			t.Errorf("%s shows the household's content:\n%s", name, body)
		}
	}
}

// ADR-00058: unpriced calls are counted beside the cost, never folded into it
// as free.
func TestHouseholdsListNeverShowsUnpricedCallsAsFree(t *testing.T) {
	ctx := context.Background()
	e := newHouseholdsEnv(t)
	priced := e.create(t, "Priced", "ann@example.com")
	unpriced := e.create(t, "Unpriced only", "bo@example.com")
	e.create(t, "Quiet", "cy@example.com")
	nothing := e.create(t, "Priced at nothing", "di@example.com")
	usage := llmusage.New(e.db, nil)
	const model = "fixture-households-model"
	if err := usage.SetPrice(ctx, llm.ProviderClaude, model, "2", "0"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, c := range []llmusage.Call{
		{At: now, Task: llm.TaskText, Provider: llm.ProviderClaude, Model: model, HouseholdID: priced.ID, Input: 1000000},
		{At: now, Task: llm.TaskText, Provider: llm.ProviderClaude, Model: "fixture-unpriced", HouseholdID: priced.ID, Input: 2},
		{At: now, Task: llm.TaskText, Provider: llm.ProviderClaude, Model: "fixture-unpriced", HouseholdID: unpriced.ID, Input: 2},
		{At: now, Task: llm.TaskText, Provider: llm.ProviderClaude, Model: "fixture-unpriced", HouseholdID: unpriced.ID, Input: 2},
		// A failed call on a priced model costs nothing and is priced.
		{At: now, Task: llm.TaskText, Provider: llm.ProviderClaude, Model: model, HouseholdID: nothing.ID, Err: "overloaded"},
		{At: now, Task: llm.TaskText, Provider: llm.ProviderClaude, Model: "fixture-unpriced", HouseholdID: nothing.ID, Input: 2},
	} {
		if err := usage.Record(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	list := e.list(t)
	cell := regexp.MustCompile(`(?s)data-testid="household-cost-recent">(.*?)</td>`)
	cost := func(name string) string {
		m := cell.FindStringSubmatch(row(t, list, name))
		if m == nil {
			t.Fatalf("no recent cost for %s", name)
		}
		return strings.Join(strings.Fields(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(m[1], " ")), " ")
	}
	// Each reads as the usage page reads the same numbers (costCell and the
	// cost stat's note).
	if got := cost("Priced"); got != "$2.00 1 unpriced, not in this total" {
		t.Errorf("priced household with one unpriced call = %q", got)
	}
	if got := cost("Unpriced only"); got != "Unpriced" {
		t.Errorf("household with only unpriced calls = %q, want it never shown as $0", got)
	}
	if got := cost("Priced at nothing"); got != "$0.00 1 unpriced, not in this total" {
		t.Errorf("household with a priced call at nothing and an unpriced one = %q", got)
	}
	if got := cost("Quiet"); got != "$0.00" {
		t.Errorf("household with no calls = %q", got)
	}
}

func TestHouseholdsListShowsLastActivityAndSuspension(t *testing.T) {
	ctx := context.Background()
	e := newHouseholdsEnv(t)
	seen := e.create(t, "Seen", "ann@example.com")
	e.create(t, "Unseen", "bo@example.com")
	if err := e.hs.RecordSeen(ctx, "ann@example.com", time.Now(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := e.hs.Suspend(ctx, seen.ID); err != nil {
		t.Fatal(err)
	}
	list := e.list(t)
	if r := row(t, list, "Seen"); !strings.Contains(r, ">Today</time>") || !strings.Contains(r, `data-testid="household-suspended"`) {
		t.Errorf("seen, suspended household:\n%s", r)
	}
	if r := row(t, list, "Unseen"); !strings.Contains(r, ">Never<") || strings.Contains(r, `data-testid="household-suspended"`) {
		t.Errorf("unseen, active household:\n%s", r)
	}
}

func wantRedirect(t *testing.T, what string, rec *httptest.ResponseRecorder, to string) {
	t.Helper()
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != to {
		t.Fatalf("%s = %d to %q, want 303 to %s:\n%s", what, rec.Code, rec.Header().Get("Location"), to, rec.Body.String())
	}
}

// Each action round-trips through the pages: done, then shown.
func TestHouseholdsActionsRoundTrip(t *testing.T) {
	ctx := context.Background()
	e := newHouseholdsEnv(t)
	h := e.create(t, "Alpha", "ann@example.com")
	e.join(t, h, "ann@example.com", "cy@example.com")
	back := HouseholdsPath + "/" + strconv.FormatInt(h.ID, 10)

	wantRedirect(t, "rename", e.do(t, true, http.MethodPost, path(h, "/rename"), url.Values{"name": {"Alpha Kitchen"}}), back)
	wantRedirect(t, "note", e.do(t, true, http.MethodPost, path(h, "/note"), url.Values{"note": {"Owes for disk\r\nCall in May"}}), back)
	wantRedirect(t, "suspend", e.do(t, true, http.MethodPost, path(h, "/suspend"), url.Values{}), back)
	r := row(t, e.list(t), "Alpha Kitchen")
	if !strings.Contains(r, "Owes for disk\nCall in May") || !strings.Contains(r, `data-testid="household-suspended"`) {
		t.Errorf("after rename, note and suspend:\n%s", r)
	}
	page := e.do(t, true, http.MethodGet, path(h, ""), nil).Body.String()
	if !strings.Contains(page, `data-testid="unsuspend"`) || strings.Contains(page, `data-testid="suspend"`) {
		t.Errorf("a suspended household's page does not offer unsuspend alone:\n%s", page)
	}
	wantRedirect(t, "unsuspend", e.do(t, true, http.MethodPost, path(h, "/unsuspend"), url.Values{}), back)
	if r := row(t, e.list(t), "Alpha Kitchen"); strings.Contains(r, `data-testid="household-suspended"`) {
		t.Errorf("after unsuspend:\n%s", r)
	}

	blank := e.do(t, true, http.MethodPost, path(h, "/rename"), url.Values{"name": {"  "}})
	if blank.Code != http.StatusUnprocessableEntity || !strings.Contains(blank.Body.String(), `data-testid="household-problem"`) {
		t.Errorf("a blank rename = %d, want 422 with the reason on the page:\n%s", blank.Code, blank.Body.String())
	}

	// ADR-00062 obligation 7: a wrong name deletes nothing; the name deletes the
	// household with its members still in it.
	for _, typed := range []string{"", "alpha kitchen", "Alpha"} {
		rec := e.do(t, true, http.MethodPost, path(h, "/delete"), url.Values{"confirm": {typed}})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "does not match") {
			t.Errorf("delete typing %q = %d, want 422 saying the name does not match", typed, rec.Code)
		}
	}
	if _, err := e.hs.ForEmail(ctx, "ann@example.com"); err != nil {
		t.Fatalf("a refused delete removed the household: %v", err)
	}
	wantRedirect(t, "delete", e.do(t, true, http.MethodPost, path(h, "/delete"), url.Values{"confirm": {"Alpha Kitchen"}}), HouseholdsPath)
	if strings.Contains(e.list(t), "Alpha Kitchen") {
		t.Error("the deleted household is still listed")
	}
	if rec := e.do(t, true, http.MethodGet, path(h, ""), nil); rec.Code != http.StatusNotFound {
		t.Errorf("the deleted household's page = %d, want 404", rec.Code)
	}
	if rec := e.do(t, true, http.MethodGet, "/households/nope", nil); rec.Code != http.StatusNotFound {
		t.Errorf("a malformed household = %d, want 404", rec.Code)
	}
}

func TestHouseholdsPagesWithoutAdminFailLoud(t *testing.T) {
	rec := httptest.NewRecorder()
	Routes(Deps{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/households", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("= %d, want 500", rec.Code)
	}
}
