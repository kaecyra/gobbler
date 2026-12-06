// Package sharing is the web side of sharing a recipe (ADR-00018, Sharing;
// ADR-00060): the Share dialog on the recipe page, which sends a copy to another
// household and makes and revokes share links, and the household's inbox where
// any member accepts or declines what was sent to it.
package sharing

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/api/caller"
	apirecipes "github.com/kaecyra/gobbler/internal/api/recipes"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/recipepath"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Pattern is where the router mounts Routes.
const Pattern = "/shares"

// Service is what the pages use from internal/api/sharing;
// *apisharing.Service satisfies it.
type Service interface {
	Send(ctx context.Context, c apisharing.Caller, id int64, recipientEmail string) error
	Inbox(ctx context.Context, c apisharing.Caller) ([]apisharing.ShareOffer, error)
	Accept(ctx context.Context, c apisharing.Caller, id int64) (int64, error)
	Decline(ctx context.Context, c apisharing.Caller, id int64) error
}

// Recipes reads an accepted copy and keeps the thumbnail of its
// accepted copy's video (ADR-00021); *apirecipes.Service satisfies it.
type Recipes interface {
	Get(ctx context.Context, c apirecipes.Caller, id int64) (recipe.Recipe, error)
	KeepThumbnailAfter(ctx context.Context, c apirecipes.Caller, id int64, readVideoID func(context.Context) (string, error))
}

// Deps is what the routes need.
type Deps struct {
	Shares  Service
	Recipes Recipes
	// Links draws the Share dialog's body again after a send. Nil answers a
	// send with a redirect to the recipe.
	Links *Links
}

type handler struct{ Deps }

// Routes returns the routes of the sharing pages, relative to Pattern. The
// household acted for is the one the membership middleware stored on the
// request, never one the request names.
func Routes(d Deps) chi.Router {
	h := &handler{d}
	r := chi.NewRouter()
	r.Get("/", h.inbox)
	r.Post("/new/{recipeID}", h.send)
	r.Post("/{id}/accept", h.accept)
	r.Post("/{id}/decline", h.decline)
	return r
}

func idParam(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, name), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%s %q: %w", name, chi.URLParam(r, name), layout.ErrNotFound)
	}
	return id, nil
}

func (h *handler) inbox(w http.ResponseWriter, r *http.Request) {
	offers, err := h.Shares.Inbox(r.Context(), caller.FromContext(r.Context()))
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	layout.Render(w, r, http.StatusOK, inboxPage(newInboxView(offers)))
}

// send answers every well-formed address alike: a member of another household,
// a stranger and a member of the sender's own household all get the same
// answer, so the form cannot be used to find out who is a member.
func (h *handler) send(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "recipeID")
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	email := r.PostFormValue("email")
	if err := h.Shares.Send(r.Context(), caller.FromContext(r.Context()), id, email); err != nil {
		layout.Fail(w, r, err)
		return
	}
	if h.Links == nil || r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, recipepath.View(id, ""), http.StatusSeeOther)
		return
	}
	// The copy is sent. A failure to draw the dialog again is its own error,
	// logged and answered with what the dialog should say, not "could not send".
	d, err := h.Links.Dialog(r, id)
	if err != nil {
		w.Header().Set(ProblemHeader, "The copy was sent, but the links could not be shown.")
		layout.WriteError(w, r, fmt.Errorf("redraw share dialog of recipe %d after a send: %w", id, err))
		return
	}
	d.Sent, d.Email = true, email
	layout.Render(w, r, http.StatusOK, LinksBody(d))
}

func (h *handler) accept(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	c := caller.FromContext(r.Context())
	recipeID, err := h.Shares.Accept(r.Context(), c, id)
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	// The copy can carry a video with no stored thumbnail yet
	// (ADR-00021 decision 3); the accept is already done.
	h.Recipes.KeepThumbnailAfter(r.Context(), c, recipeID, func(ctx context.Context) (string, error) {
		rec, err := h.Recipes.Get(ctx, c, recipeID)
		return rec.VideoID, err
	})
	// The copy's title is not at hand; the view page completes the slug with a 302.
	http.Redirect(w, r, recipepath.View(recipeID, ""), http.StatusSeeOther)
}

func (h *handler) decline(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	if err := h.Shares.Decline(r.Context(), caller.FromContext(r.Context()), id); err != nil {
		layout.Fail(w, r, err)
		return
	}
	http.Redirect(w, r, Pattern, http.StatusSeeOther)
}

// timeLayout is how a date is shown; UTC, so the page does not depend on the
// server's zone.
const timeLayout = "2006-01-02"

type offerView struct {
	ID          int64
	RecipeName  string
	Sender      string
	Sent        string
	AcceptPath  string
	DeclinePath string
}

type inboxView struct{ Offers []offerView }

func newInboxView(offers []apisharing.ShareOffer) inboxView {
	v := inboxView{Offers: make([]offerView, 0, len(offers))}
	for _, o := range offers {
		base := Pattern + "/" + strconv.FormatInt(o.ID, 10)
		v.Offers = append(v.Offers, offerView{
			ID: o.ID, RecipeName: o.RecipeName, Sender: o.SenderName, Sent: o.SentAt.In(time.UTC).Format(timeLayout),
			AcceptPath: base + "/accept", DeclinePath: base + "/decline",
		})
	}
	return v
}
