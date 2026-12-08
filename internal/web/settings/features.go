package settings

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/llm"
	"github.com/kaecyra/gobbler/internal/mail"
	store "github.com/kaecyra/gobbler/internal/settings"
	"github.com/kaecyra/gobbler/internal/video"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// signupPath is where the sign-up switch posts, below Pattern, and
// signupFieldName the form field it posts: "" for off or SignupOn.
const (
	signupPath      = Pattern + "/features/signup"
	signupFieldName = apihouseholds.SignupField
)

// FeatureReader reads saved settings, secrets among them, for the checks that
// say whether a feature is on: mail.Load and llm.Load take one, the same
// reads the mailer and the LLM router make. *settings.Store satisfies it. What
// it returns stays in those checks; no value read through it reaches the page.
type FeatureReader interface {
	Value(ctx context.Context, f store.Field) (string, error)
	Secret(ctx context.Context, f store.Field) (string, error)
}

// featureState is whether a feature is in force, and the tint of its
// integration's tab dot.
type featureState string

const (
	featureOn  featureState = "on"
	featureOff featureState = "off"
	// featurePartial is on for some of what the feature does: the LLM with
	// one task set up and not the other.
	featurePartial featureState = "partial"
	// featureUnknown is a state whose settings could not be read; the read
	// is logged.
	featureUnknown featureState = "unknown"
)

// feature is one row of the Features panel. The rows are the features list
// below; there is no registry.
type feature struct {
	Name, Label, Description string
	// Integration is the integration whose tab holds the settings that turn
	// the feature on; empty for the sign-up switch, which is its own setting.
	Integration string
	// Needs is the start of what an off row says, before the tab's name:
	// "Needs settings in" or "Needs a key in".
	Needs string
	// state reads whether the feature is on. A partial state comes with what
	// the off part needs, said the same way as Needs.
	state func(ctx context.Context, h *handler) (featureState, string, error)
}

// features are the rows of the Features panel, in page order. A row with an
// integration that is not registered on the page is left out, since it would
// link to a tab that is not there.
var features = []feature{
	{
		Name: "signup", Label: "Sign-up from shared recipes",
		Description: "A signed-in person with no household can start one from a shared recipe link.",
		state:       signupState,
	},
	{
		Name: "invitation-email", Label: "Invitation email",
		Description: "Invitations are sent by mail instead of copied by hand.",
		Integration: mail.Integration, Needs: "Needs settings in",
		state: mailState,
	},
	{
		Name: "llm", Label: "LLM help on import",
		Description: "Reads photos and finishes drafts the parser could not.",
		Integration: llm.Integration, Needs: "Needs settings in",
		state: llmState,
	},
	{
		Name: "youtube", Label: "YouTube descriptions",
		Description: "A YouTube link imports the recipe from its description.",
		Integration: video.Integration, Needs: "Needs a key in",
		state: youtubeState,
	},
}

// signupState is the stored sign-up setting (ADR-00060): on only when it is
// SignupOn, as the household service reads it.
func signupState(ctx context.Context, h *handler) (featureState, string, error) {
	v, err := h.Integrations.Store.Value(ctx, store.Field{Integration: apihouseholds.SignupIntegration, Name: apihouseholds.SignupField})
	switch {
	case errors.Is(err, store.ErrUnset):
		return featureOff, "", nil
	case err != nil:
		return featureUnknown, "", fmt.Errorf("read the sign-up setting: %w", err)
	case v == apihouseholds.SignupOn:
		return featureOn, "", nil
	}
	return featureOff, "", nil
}

// mailState is on when mail.Load finds settings to send with, the test every
// send makes (mail.Mailer). Not configured is off; any other error is a fault
// in what is saved, so the state is unknown rather than off.
func mailState(ctx context.Context, h *handler) (featureState, string, error) {
	_, err := mail.Load(ctx, h.Integrations.Features)
	switch {
	case err == nil:
		return featureOn, "", nil
	case errors.Is(err, mail.ErrNotConfigured):
		return featureOff, "", nil
	}
	return featureUnknown, "", fmt.Errorf("load mail settings: %w", err)
}

// llmState reads each task's settings with llm.Load, the read the LLM router
// makes before every call (router.Available): a provider, a model and that
// provider's key. Both tasks set up is on, one is partial, neither is off.
func llmState(ctx context.Context, h *handler) (featureState, string, error) {
	var off []llm.Task
	for _, t := range llm.Tasks {
		_, err := llm.Load(ctx, h.Integrations.Features, t)
		switch {
		case errors.Is(err, llm.ErrNotConfigured):
			off = append(off, t)
		case err != nil:
			return featureUnknown, "", fmt.Errorf("load %s LLM settings: %w", t, err)
		}
	}
	switch len(off) {
	case 0:
		return featureOn, "", nil
	case len(llm.Tasks):
		return featureOff, "", nil
	}
	return featurePartial, taskLabel(off[0]) + " needs settings in", nil
}

// youtubeState is on while the Data API key is saved and readable; unset or
// unreadable is off, as the description lookup treats it (ADR-00054).
func youtubeState(ctx context.Context, h *handler) (featureState, string, error) {
	st, err := h.Integrations.Store.SecretState(ctx, store.Field{Integration: video.Integration, Name: video.FieldAPIKey})
	if err != nil {
		return featureUnknown, "", fmt.Errorf("read the YouTube Data API key state: %w", err)
	}
	if st == store.StateSet {
		return featureOn, "", nil
	}
	return featureOff, "", nil
}

type featuresView struct {
	// Problem is a refusal to show above the rows.
	Problem string
	Rows    []featureRowView
}

type featureRowView struct {
	Name, Label, Description string
	State                    featureState
	// Switch marks the sign-up row, drawn as a switch that posts to Action
	// the value of the other state, Next.
	Switch       bool
	Action, Next string
	// Needs and Tab are an off or partial row's "Needs … in <Tab>", linking
	// to the integration's tab, TabID.
	Needs, Tab, TabID string
}

// featuresView reads every row's state. A read that fails is logged and that
// row says Unknown; the rest of the page is still drawn.
func (h *handler) featuresView(ctx context.Context, problem string) featuresView {
	v := featuresView{Problem: problem}
	if h.Integrations.Store == nil || h.Integrations.Features == nil {
		return v
	}
	for _, f := range features {
		row := featureRowView{Name: f.Name, Label: f.Label, Description: f.Description}
		if f.Integration == "" {
			row.Switch, row.Action, row.Next = true, signupPath, apihouseholds.SignupOn
		} else {
			sec, ok := h.Integrations.section(f.Integration)
			if !ok {
				continue
			}
			row.Needs, row.Tab, row.TabID = f.Needs, sec.Title, integrationPanelID(f.Integration)
		}
		st, needs, err := f.state(ctx, h)
		if err != nil {
			h.logger().ErrorContext(ctx, "deployment page: feature state unknown", "feature", f.Name, "error", err.Error())
			st = featureUnknown
		}
		row.State = st
		if needs != "" {
			row.Needs = needs
		}
		if row.Switch && st == featureOn {
			row.Next = ""
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// integrationStates are the states of the features each integration turns
// on, keyed by integration, for the tabs' dots.
func (fv featuresView) integrationStates() map[string]featureState {
	out := map[string]featureState{}
	for _, f := range features {
		for _, r := range fv.Rows {
			if r.Name == f.Name && f.Integration != "" {
				out[f.Integration] = r.State
			}
		}
	}
	return out
}

// toggleSignup stores the sign-up switch's posted value, "" or SignupOn,
// through the same validation the setting always had (ADR-00060). The switch
// posts the value it changes to, so a repeated post is harmless.
func (h *handler) toggleSignup(w http.ResponseWriter, r *http.Request) {
	if h.Integrations.Store == nil {
		layout.WriteError(w, r, layout.ErrNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		h.featuresOutcome(w, r, http.StatusBadRequest, "That form could not be read.")
		return
	}
	v := r.PostForm.Get(apihouseholds.SignupField)
	if msg := validSignup(v); msg != "" {
		h.featuresOutcome(w, r, http.StatusUnprocessableEntity, msg)
		return
	}
	f := store.Field{Integration: apihouseholds.SignupIntegration, Name: apihouseholds.SignupField}
	var err error
	if v == "" {
		err = h.Integrations.Store.Clear(r.Context(), f)
	} else {
		err = h.Integrations.Store.SetValue(r.Context(), f, v)
	}
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("save the sign-up setting: %w", err))
		return
	}
	h.featuresOutcome(w, r, http.StatusOK, "")
}

// validSignup is the problem with a posted sign-up value, or "" when it is
// off ("") or on.
func validSignup(v string) string {
	if v != "" && v != apihouseholds.SignupOn {
		return "Sign-up from shared recipes is either off or on."
	}
	return ""
}

// featuresOutcome answers a switch post: the Features panel for HTMX, always a
// 200 since htmx does not swap a 4xx; otherwise a redirect back to the page
// after a success, and the whole page with the problem after a refusal.
func (h *handler) featuresOutcome(w http.ResponseWriter, r *http.Request, status int, problem string) {
	htmx := r.Header.Get("HX-Request") == "true"
	if !htmx && problem == "" {
		http.Redirect(w, r, Pattern, http.StatusSeeOther)
		return
	}
	if htmx {
		layout.Render(w, r, http.StatusOK, featuresSection(h.featuresView(r.Context(), problem), false))
		return
	}
	p, err := h.pageView(r.Context(), pageInput{featuresProblem: problem})
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	layout.Render(w, r, status, settingsPage(p))
}

// dotText is an integration tab dot's accessible name.
func dotText(st featureState) string {
	switch st {
	case featureOn, featurePartial:
		return ", configured"
	case featureUnknown:
		return ", state unknown"
	}
	return ", not configured"
}

// dotClass tints an integration tab's dot: ok when what it turns on is on,
// even in part; unknown when it could not be read; off otherwise.
func dotClass(st featureState) string {
	switch st {
	case featureOn, featurePartial:
		return "ok"
	case featureUnknown:
		return "unknown"
	}
	return "off"
}
