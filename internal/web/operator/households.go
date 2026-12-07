package operator

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// HouseholdsPath is the operator's list of every household (ADR-00062).
const HouseholdsPath = Pattern + "/households"

// householdIDParam names a household in the paths under HouseholdsPath.
const householdIDParam = "household"

// HouseholdAdmin is what the households pages call: the operator's household
// administration (ADR-00062), which checks the operator itself.
// *households.Admin satisfies it.
type HouseholdAdmin interface {
	List(ctx context.Context, c apihouseholds.Caller) ([]apihouseholds.Listing, error)
	Rename(ctx context.Context, c apihouseholds.Caller, householdID int64, name string) error
	SetNote(ctx context.Context, c apihouseholds.Caller, householdID int64, note string) error
	Suspend(ctx context.Context, c apihouseholds.Caller, householdID int64) error
	Unsuspend(ctx context.Context, c apihouseholds.Caller, householdID int64) error
	Delete(ctx context.Context, c apihouseholds.Caller, householdID int64, confirm string) error
}

// householdRoutes adds the households pages to r. Without Admin they answer
// 500 with the reason, as the usage page does for a missing dependency.
func (h *handler) householdRoutes(r chi.Router) {
	one := "/households/{" + householdIDParam + "}"
	if h.Admin == nil {
		unavailable := func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the households pages are not available: the household administration is required", http.StatusInternalServerError)
		}
		r.Get("/households", unavailable)
		r.Get(one, unavailable)
		for _, action := range []string{"rename", "note", "suspend", "unsuspend", "delete"} {
			r.Post(one+"/"+action, unavailable)
		}
		return
	}
	r.Get("/households", h.households)
	r.Get(one, h.household)
	r.Post(one+"/rename", h.renameHousehold)
	r.Post(one+"/note", h.noteHousehold)
	r.Post(one+"/suspend", h.suspendHousehold)
	r.Post(one+"/unsuspend", h.unsuspendHousehold)
	r.Post(one+"/delete", h.deleteHousehold)
}

func householdPath(id int64) string { return HouseholdsPath + "/" + strconv.FormatInt(id, 10) }

// householdID reads the household named in the path. A malformed one is a
// household that does not exist.
func householdID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, householdIDParam), 10, 64)
	if err != nil || id <= 0 {
		return 0, apihouseholds.ErrNotFound
	}
	return id, nil
}

func (h *handler) households(w http.ResponseWriter, r *http.Request) {
	c, ok := operatorCaller(w, r)
	if !ok {
		return
	}
	list, err := h.Admin.List(r.Context(), c)
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	now := time.Now()
	v := householdsView{Rows: make([]householdRow, 0, len(list))}
	for _, l := range list {
		v.Rows = append(v.Rows, newHouseholdRow(l, now))
	}
	layout.Render(w, r, http.StatusOK, householdsPage(v))
}

func (h *handler) household(w http.ResponseWriter, r *http.Request) {
	c, ok := operatorCaller(w, r)
	if !ok {
		return
	}
	id, err := householdID(r)
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	h.renderHousehold(w, r, c, http.StatusOK, id, "")
}

// renderHousehold draws one household's page with status; problem is a
// page-level message about what the operator just tried.
func (h *handler) renderHousehold(w http.ResponseWriter, r *http.Request, c apihouseholds.Caller, status int, id int64, problem string) {
	list, err := h.Admin.List(r.Context(), c)
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	for _, l := range list {
		if l.ID == id {
			layout.Render(w, r, status, householdPage(householdView{Row: newHouseholdRow(l, time.Now()), Note: l.OperatorNote, Problem: problem}))
			return
		}
	}
	layout.Fail(w, r, apihouseholds.ErrNotFound)
}

// act runs one action on the household in the path and sends the browser to
// next, or redraws the household's page with what was wrong with the input.
func (h *handler) act(w http.ResponseWriter, r *http.Request, next func(id int64) string,
	do func(ctx context.Context, c apihouseholds.Caller, id int64) error) {
	c, ok := operatorCaller(w, r)
	if !ok {
		return
	}
	id, err := householdID(r)
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	err = do(r.Context(), c, id)
	if reason, ok := apihouseholds.InvalidReason(err); ok {
		h.renderHousehold(w, r, c, http.StatusUnprocessableEntity, id, reason)
		return
	}
	if errors.Is(err, apihouseholds.ErrConfirmation) {
		h.renderHousehold(w, r, c, http.StatusUnprocessableEntity, id, "The name typed does not match the household's name. Nothing was deleted.")
		return
	}
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	http.Redirect(w, r, next(id), http.StatusSeeOther)
}

func (h *handler) renameHousehold(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, householdPath, func(ctx context.Context, c apihouseholds.Caller, id int64) error {
		return h.Admin.Rename(ctx, c, id, r.PostFormValue("name"))
	})
}

func (h *handler) noteHousehold(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, householdPath, func(ctx context.Context, c apihouseholds.Caller, id int64) error {
		return h.Admin.SetNote(ctx, c, id, r.PostFormValue("note"))
	})
}

func (h *handler) suspendHousehold(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, householdPath, h.Admin.Suspend)
}

func (h *handler) unsuspendHousehold(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, householdPath, h.Admin.Unsuspend)
}

func (h *handler) deleteHousehold(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, func(int64) string { return HouseholdsPath }, func(ctx context.Context, c apihouseholds.Caller, id int64) error {
		return h.Admin.Delete(ctx, c, id, r.PostFormValue("confirm"))
	})
}

// householdsView is the list page.
type householdsView struct {
	Rows []householdRow
}

// householdView is one household's page.
type householdView struct {
	Row     householdRow
	Note    string
	Problem string
}

// householdRow is one household as the pages show it: metadata about the
// household and never its content (ADR-00062).
type householdRow struct {
	ID                 int64
	Path               string
	Name               string
	Created            string
	Founder, FounderAt string
	Members, Recipes   string
	Recent, Lifetime   costView
	LastSeen           string
	LastSeenAt         string
	Suspended          bool
	SuspendedOn        string
	Note               string
}

// costView is an LLM cost cell. A call with no price adds nothing to Micros,
// so unpriced calls are counted beside the total and never read as free
// (ADR-00058).
type costView struct {
	Value, Note string
}

const dateLayout = "2006-01-02"

func newCostView(c apihouseholds.LLMCost) costView {
	if c.Micros == 0 && c.Unpriced > 0 {
		return costView{Value: "Unpriced", Note: calls(c.Unpriced)}
	}
	v := costView{Value: llmusage.FormatCost(c.Micros)}
	if c.Unpriced > 0 {
		v.Note = "+ " + number(c.Unpriced) + " unpriced"
	}
	return v
}

func calls(n int64) string {
	if n == 1 {
		return "1 call"
	}
	return number(n) + " calls"
}

// founderName is the founder's display name, or the email's local part when
// none is set (ADR-00032).
func founderName(l apihouseholds.Listing) string {
	return apiprofile.Profile{Email: l.FounderEmail, DisplayName: l.FounderDisplayName}.Name()
}

func newHouseholdRow(l apihouseholds.Listing, now time.Time) householdRow {
	row := householdRow{
		ID: l.ID, Path: householdPath(l.ID), Name: l.Name, Created: l.CreatedAt.UTC().Format(dateLayout),
		Members: number(l.Members), Recipes: number(l.Recipes),
		Recent: newCostView(l.RecentCost), Lifetime: newCostView(l.LifetimeCost),
		LastSeen: "Never", Suspended: l.Suspended(), Note: l.OperatorNote,
	}
	if l.FounderEmail != "" {
		row.Founder, row.FounderAt = founderName(l), l.FounderEmail
	}
	if !l.LastSeen.IsZero() {
		ago := layout.Ago(l.LastSeen.In(now.Location()), now)
		row.LastSeen, row.LastSeenAt = strings.ToUpper(ago[:1])+ago[1:], usageTime(l.LastSeen)
	}
	if row.Suspended {
		row.SuspendedOn = l.SuspendedAt.UTC().Format(dateLayout)
	}
	return row
}
