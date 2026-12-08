package settings

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/mail"
	store "github.com/kaecyra/gobbler/internal/settings"
	"github.com/kaecyra/gobbler/internal/video"
)

var signupSetting = store.Field{Integration: apihouseholds.SignupIntegration, Name: apihouseholds.SignupField}

// featuresHandler is the page as serve wires it: the LLM, mail and YouTube
// integrations over a real store with a key, which the Features panel also
// reads.
func featuresHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	_, s, _ := integrationsFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes))
	return Routes(Deps{Backup: &fakeBackup{}, Integrations: featuresIntegrations(s, s)}), s
}

func featuresIntegrations(st IntegrationStore, r FeatureReader) Integrations {
	lister := &fakeLister{models: map[string][]llm.Model{llm.ProviderClaude: listing("m")}}
	return Integrations{Store: st, Features: r, Sections: []Section{
		LLMSection(LLMDeps{Values: st, Models: lister}),
		MailSection(),
		YouTubeSection(),
	}}
}

// featureRow is the part of body for one feature's row.
func featureRow(t *testing.T, body, name string) string {
	t.Helper()
	i := strings.Index(body, `data-testid="feature-`+name+`"`)
	if i < 0 {
		t.Fatalf("no feature %s on the page:\n%s", name, body)
	}
	rest := body[i:]
	if j := strings.Index(rest[1:], `<div class="feat"`); j >= 0 {
		return rest[:j+1]
	}
	return rest[:strings.Index(rest, "</section>")]
}

func setValues(t *testing.T, s *store.Store, integration string, kv ...string) {
	t.Helper()
	for i := 0; i < len(kv); i += 2 {
		if err := s.SetValue(context.Background(), store.Field{Integration: integration, Name: kv[i]}, kv[i+1]); err != nil {
			t.Fatal(err)
		}
	}
}

func setSecret(t *testing.T, s *store.Store, integration, name string) {
	t.Helper()
	if err := s.SetSecret(context.Background(), store.Field{Integration: integration, Name: name}, "secret-value"); err != nil {
		t.Fatal(err)
	}
}

// ADR-00060: the sign-up switch stores the setting the household service
// reads, off until turned on, and each press posts the other state. Without
// scripts a press is a POST and a redirect; with htmx it swaps the panel.
func TestSignupSwitchTogglesBothWays(t *testing.T) {
	h, s := featuresHandler(t)
	ctx := context.Background()
	row := featureRow(t, page(h), "signup")
	if !strings.Contains(row, `aria-checked="false"`) || !strings.Contains(row, `name="signup_from_shares" value="on"`) {
		t.Fatalf("the switch is not off, posting on:\n%s", row)
	}

	rec := postForm(h, "/features/signup", false, "signup_from_shares", "on")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != Pattern {
		t.Fatalf("no-script post = %d to %q, want a 303 back to the page", rec.Code, rec.Header().Get("Location"))
	}
	if got, err := s.Value(ctx, signupSetting); err != nil || got != apihouseholds.SignupOn {
		t.Fatalf("stored = %q, %v, want on", got, err)
	}
	row = featureRow(t, page(h), "signup")
	if !strings.Contains(row, `aria-checked="true"`) || !strings.Contains(row, `name="signup_from_shares" value=""`) {
		t.Fatalf("the switch is not on, posting off:\n%s", row)
	}

	rec = postForm(h, "/features/signup", true, "signup_from_shares", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<h1>") || !strings.Contains(rec.Body.String(), `id="features"`) {
		t.Fatalf("htmx post = %d, want the Features panel alone:\n%s", rec.Code, rec.Body)
	}
	if !strings.Contains(featureRow(t, rec.Body.String(), "signup"), `aria-checked="false"`) {
		t.Errorf("the swapped panel does not show the switch off:\n%s", rec.Body)
	}
	if _, err := s.Value(ctx, signupSetting); !errors.Is(err, store.ErrUnset) {
		t.Errorf("after turning it off, Value err = %v, want ErrUnset", err)
	}

	// No-script, back on and off again.
	postForm(h, "/features/signup", false, "signup_from_shares", "on")
	postForm(h, "/features/signup", false, "signup_from_shares", "")
	if _, err := s.Value(ctx, signupSetting); !errors.Is(err, store.ErrUnset) {
		t.Errorf("no-script off left Value err = %v, want ErrUnset", err)
	}
}

// The stored value is still only off or on.
func TestSignupSwitchRefusesAnyOtherValue(t *testing.T) {
	h, s := featuresHandler(t)
	setValues(t, s, apihouseholds.SignupIntegration, apihouseholds.SignupField, apihouseholds.SignupOn)
	rec := postForm(h, "/features/signup", true, "signup_from_shares", "maybe")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-testid="features-problem"`) {
		t.Errorf("htmx refusal = %d, want the panel with the problem:\n%s", rec.Code, rec.Body)
	}
	rec = postForm(h, "/features/signup", false, "signup_from_shares", "maybe")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "either off or on") {
		t.Errorf("no-script refusal = %d, want the page with the problem", rec.Code)
	}
	if got, _ := s.Value(context.Background(), signupSetting); got != apihouseholds.SignupOn {
		t.Errorf("a refused post changed the setting to %q", got)
	}
}

func TestFeatureRowsOnAndOff(t *testing.T) {
	tests := []struct {
		name string
		seed func(t *testing.T, s *store.Store)
		// want maps a feature to what its row must hold.
		want map[string]string
	}{
		{
			name: "nothing saved",
			seed: func(*testing.T, *store.Store) {},
			want: map[string]string{
				"invitation-email": `Needs settings in <a href="#integration-mail">Mail</a>`,
				"llm":              `Needs settings in <a href="#integration-llm">LLM</a>`,
				"youtube":          `Needs a key in <a href="#integration-youtube">YouTube</a>`,
			},
		},
		{
			name: "everything saved",
			seed: func(t *testing.T, s *store.Store) {
				setValues(t, s, mail.Integration, mail.FieldHost, "smtp.example.com", mail.FieldPort, "587", mail.FieldUser, "u", mail.FieldFrom, "a@example.com")
				setSecret(t, s, mail.Integration, mail.FieldPassword)
				for _, task := range llm.Tasks {
					setValues(t, s, llm.Integration, llm.ProviderField(task), llm.ProviderClaude, llm.ModelField(task), "m")
				}
				setSecret(t, s, llm.Integration, llm.KeyField(llm.ProviderClaude))
				setSecret(t, s, video.Integration, video.FieldAPIKey)
			},
			want: map[string]string{"invitation-email": ">On<", "llm": ">On<", "youtube": ">On<"},
		},
		{
			name: "a mail host with no password is off, as mail.Load has it",
			seed: func(t *testing.T, s *store.Store) {
				setValues(t, s, mail.Integration, mail.FieldHost, "smtp.example.com", mail.FieldPort, "587", mail.FieldUser, "u", mail.FieldFrom, "a@example.com")
			},
			want: map[string]string{"invitation-email": "Needs settings in"},
		},
		{
			name: "an LLM provider and model with no key is off",
			seed: func(t *testing.T, s *store.Store) {
				for _, task := range llm.Tasks {
					setValues(t, s, llm.Integration, llm.ProviderField(task), llm.ProviderClaude, llm.ModelField(task), "m")
				}
			},
			want: map[string]string{"llm": "Needs settings in"},
		},
		{
			name: "the LLM with the text task alone says what vision needs",
			seed: func(t *testing.T, s *store.Store) {
				setValues(t, s, llm.Integration, llm.ProviderField(llm.TaskText), llm.ProviderClaude, llm.ModelField(llm.TaskText), "m")
				setSecret(t, s, llm.Integration, llm.KeyField(llm.ProviderClaude))
			},
			want: map[string]string{"llm": `Vision needs settings in <a href="#integration-llm">LLM</a>`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, s := featuresHandler(t)
			tc.seed(t, s)
			body := page(h)
			for name, want := range tc.want {
				if row := featureRow(t, body, name); !strings.Contains(row, want) {
					t.Errorf("%s row lacks %q:\n%s", name, want, row)
				}
			}
		})
	}
}

// brokenReads fails every read of the integrations in broken.
type brokenReads struct {
	*store.Store
	broken map[string]bool
}

var errLocked = errors.New("database is locked")

func (b brokenReads) Value(ctx context.Context, f store.Field) (string, error) {
	if b.broken[f.Integration] {
		return "", errLocked
	}
	return b.Store.Value(ctx, f)
}

func (b brokenReads) Secret(ctx context.Context, f store.Field) (string, error) {
	if b.broken[f.Integration] {
		return "", errLocked
	}
	return b.Store.Secret(ctx, f)
}

func (b brokenReads) SecretState(ctx context.Context, f store.Field) (store.State, error) {
	if b.broken[f.Integration] {
		return store.StateUnset, errLocked
	}
	return b.Store.SecretState(ctx, f)
}

// A feature whose settings cannot be read says Unknown, never off, and the
// other rows are still read.
func TestFeatureRowUnknownWhenItsSettingsCannotBeRead(t *testing.T) {
	for _, tc := range []struct{ feature, integration string }{
		{"signup", apihouseholds.SignupIntegration},
		{"invitation-email", mail.Integration},
		{"llm", llm.Integration},
		{"youtube", video.Integration},
	} {
		t.Run(tc.feature, func(t *testing.T) {
			_, s, _ := integrationsFixture(t, bytes.Repeat([]byte{1}, store.KeyBytes))
			setSecret(t, s, video.Integration, video.FieldAPIKey)
			b := brokenReads{Store: s, broken: map[string]bool{tc.integration: true}}
			h := &handler{Deps: Deps{Integrations: featuresIntegrations(b, b), Logger: quietLog()}}
			fv := h.featuresView(context.Background(), "")
			for _, r := range fv.Rows {
				want := featureOff
				switch r.Name {
				case tc.feature:
					want = featureUnknown
				case "youtube":
					want = featureOn
				}
				if r.State != want {
					t.Errorf("%s = %s, want %s", r.Name, r.State, want)
				}
			}
			var buf bytes.Buffer
			if err := featuresSection(fv, false).Render(context.Background(), &buf); err != nil {
				t.Fatal(err)
			}
			row := featureRow(t, buf.String(), tc.feature)
			if !strings.Contains(row, ">Unknown<") || strings.Contains(row, "switch") || strings.Contains(row, "Needs") {
				t.Errorf("row is not Unknown alone:\n%s", row)
			}
			if tc.integration != apihouseholds.SignupIntegration {
				if got := fv.integrationStates()[tc.integration]; got != featureUnknown {
					t.Errorf("tab state = %s, want unknown", got)
				}
			}
		})
	}
}

// integrationTab is the tab button of one integration.
func integrationTab(t *testing.T, body, integration string) string {
	t.Helper()
	i := strings.Index(body, `id="integration-tab-`+integration+`"`)
	if i < 0 {
		t.Fatalf("no tab for %s:\n%s", integration, body)
	}
	rest := body[i:]
	return rest[:strings.Index(rest, "</button>")]
}

// The open tab is the integration just saved or cleared, otherwise the first;
// a save also answers with the Features panel out of band, so no row is
// stale, and the tab's dot follows.
func TestIntegrationTabsOpenThePostedOneAndRefreshFeatures(t *testing.T) {
	h, _ := featuresHandler(t)
	body := page(h)
	for integration, sel := range map[string]string{"llm": "true", "mail": "false", "youtube": "false"} {
		if tab := integrationTab(t, body, integration); !strings.Contains(tab, `aria-selected="`+sel+`"`) {
			t.Errorf("on load, %s tab: want aria-selected=%s:\n%s", integration, sel, tab)
		}
	}
	if !strings.Contains(integrationTab(t, body, "youtube"), `class="dot off"`) {
		t.Errorf("youtube dot is not off before a key is saved")
	}

	rec := postForm(h, "/values/youtube", true, video.FieldAPIKey, "k")
	body = rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d", rec.Code)
	}
	for integration, sel := range map[string]string{"llm": "false", "mail": "false", "youtube": "true"} {
		if tab := integrationTab(t, body, integration); !strings.Contains(tab, `aria-selected="`+sel+`"`) {
			t.Errorf("after the youtube save, %s tab: want aria-selected=%s:\n%s", integration, sel, tab)
		}
	}
	if !strings.Contains(body, `id="integration-youtube" aria-labelledby="integration-tab-youtube" data-testid`) || strings.Contains(body, `id="integration-mail" aria-labelledby="integration-tab-mail" data-testid`) {
		t.Errorf("only the youtube panel should be shown:\n%s", body)
	}
	if !strings.Contains(integrationTab(t, body, "youtube"), `class="dot ok"`) {
		t.Errorf("youtube dot is not ok after the key is saved")
	}
	if !strings.Contains(body, `hx-swap-oob="true"`) || !strings.Contains(featureRow(t, body, "youtube"), ">On<") {
		t.Errorf("the answer lacks the Features panel, out of band, with YouTube on:\n%s", body)
	}

	rec = postForm(h, "/secrets/youtube/api_key/clear", true)
	body = rec.Body.String()
	if !strings.Contains(integrationTab(t, body, "youtube"), `aria-selected="true"`) {
		t.Errorf("after the clear, the youtube tab is not open")
	}
	if !strings.Contains(featureRow(t, body, "youtube"), "Needs a key in") {
		t.Errorf("after the clear, YouTube is still on:\n%s", featureRow(t, body, "youtube"))
	}

	// A refused save keeps the refused integration open.
	rec = postForm(h, "/values/mail", true, mail.FieldHost, "smtp.example.com")
	if tab := integrationTab(t, rec.Body.String(), "mail"); !strings.Contains(tab, `aria-selected="true"`) {
		t.Errorf("after a refused mail save the mail tab is not open:\n%s", tab)
	}
}

// The LLM's provider and model selects sit two to a row; the timeout and the
// keys do not.
func TestLLMSelectsShareAGrid(t *testing.T) {
	h, _ := featuresHandler(t)
	body := page(h)
	i := strings.Index(body, `class="grid2"`)
	if i < 0 {
		t.Fatalf("no grid:\n%s", body)
	}
	grid := body[i:strings.Index(body, `name="timeout"`)]
	if n := strings.Count(grid, "<select"); n != 4 {
		t.Errorf("grid holds %d selects, want 4", n)
	}
	if strings.Count(body, `class="grid2"`) != 1 {
		t.Errorf("want one grid, for the LLM alone")
	}
}
