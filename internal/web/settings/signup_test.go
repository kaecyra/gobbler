package settings

import (
	"context"
	"errors"
	"strings"
	"testing"

	store "github.com/kaecyra/gobbler/internal/settings"
)

// ADR-00060: sign-up from shared recipes is one switch, off until the operator
// saves it on, and saving it off again clears it.
func TestSignupSectionIsOffUntilSavedOn(t *testing.T) {
	_, s, _ := integrationsFixture(t, nil)
	h := Routes(Deps{Backup: &fakeBackup{}, Integrations: Integrations{Store: s, Sections: []Section{SignupSection()}}})
	f := store.Field{Integration: "households", Name: "signup_from_shares"}
	ctx := context.Background()

	body := page(h)
	for _, want := range []string{`data-testid="integration-households"`, "Sign-up from shared recipes", `<option value="" selected>Off</option>`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if rec := postForm(h, "/values/households", true, "signup_from_shares", "on"); rec.Code != 200 {
		t.Fatalf("save on = %d", rec.Code)
	}
	if got, err := s.Value(ctx, f); err != nil || got != "on" {
		t.Fatalf("stored = %q, %v, want on", got, err)
	}
	if !strings.Contains(page(h), `<option value="on" selected>On</option>`) {
		t.Error("page does not show the setting on")
	}
	if rec := postForm(h, "/values/households", true, "signup_from_shares", "maybe"); rec.Code != 200 {
		t.Errorf("save maybe = %d, want the section re-rendered with a 200 for htmx", rec.Code)
	}
	if got, _ := s.Value(ctx, f); got != "on" {
		t.Errorf("a refused save changed the setting to %q", got)
	}
	postForm(h, "/values/households", true, "signup_from_shares", "")
	if _, err := s.Value(ctx, f); !errors.Is(err, store.ErrUnset) {
		t.Errorf("after saving off, Value err = %v, want ErrUnset", err)
	}
}
