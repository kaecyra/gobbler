package sharing

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/api/caller"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	"github.com/kaecyra/gobbler/internal/recipepath"
	"github.com/kaecyra/gobbler/internal/web/layout"
	weboauth "github.com/kaecyra/gobbler/internal/web/oauth"
	webprofile "github.com/kaecyra/gobbler/internal/web/profile"
)

// LinksPattern is where the router mounts LinksRoutes. The recipe page holds an
// empty dialog; these routes fill it when Share is pressed, and change the links
// and the copies sent from it, answering with the dialog's body (ADR-00060).
const LinksPattern = "/shares/links"

// sharedPath is the page a link opens, below the public base URL; the token
// follows it (ADR-00060).
const sharedPath = "/shared/"

// dayLayout is how a link's dates are shown: "5 Dec". UTC, so the page does
// not depend on the server's zone.
const dayLayout = "2 Jan"

// LinkService is what the links dialog uses from internal/api/sharing;
// *apisharing.LinkService satisfies it.
type LinkService interface {
	Make(ctx context.Context, c apisharing.Caller, id int64) (apisharing.ShareLink, error)
	List(ctx context.Context, c apisharing.Caller, id int64) ([]apisharing.ShareLink, error)
	Revoke(ctx context.Context, c apisharing.Caller, id int64) error
}

// Profiles reads the profile of a link's maker, by email, for their name and
// avatar; the profile store satisfies it.
type Profiles interface {
	ByEmail(ctx context.Context, email string) (apiprofile.Profile, error)
}

// Links builds the share links dialog of a recipe and serves the routes that
// change it.
type Links struct {
	Service  LinkService
	Profiles Profiles
	// PublicBaseURL and DevBypass say where a link points: the configured
	// public base URL, or under the development bypass the request's own
	// origin (weboauth.Origin).
	PublicBaseURL string
	DevBypass     bool
}

// Dialog is the share links dialog of one recipe: one row per live link.
type Dialog struct {
	RecipeID int64
	Rows     []Row
	// Email is the address a copy was just sent to, kept in the field, and Sent
	// says one was sent, which shows the line under the field. The line reads
	// the same whether or not the address belongs to anyone (ADR-00018).
	Email string
	Sent  bool
}

// OpenPath is where the Share button fetches the dialog's body from.
func OpenPath(recipeID int64) string {
	return LinksPattern + "/" + strconv.FormatInt(recipeID, 10)
}

// SendPath is where the dialog's Send form posts: the send-a-copy handler.
func (d Dialog) SendPath() string {
	return Pattern + "/new/" + strconv.FormatInt(d.RecipeID, 10)
}

// Row is one live link.
type Row struct {
	ID int64
	// Name is the maker's display name, and Email seeds the default avatar;
	// AvatarSrc is the uploaded avatar, empty when they have none.
	Name      string
	Email     string
	AvatarSrc string
	Made      string
	Until     string
	// URL is the link's full address, which Copy puts on the clipboard.
	URL string
}

// MakePath is where the dialog's New link form posts.
func (d Dialog) MakePath() string {
	return LinksPattern + "/new/" + strconv.FormatInt(d.RecipeID, 10)
}

// RevokePath is where a row's Revoke form posts.
func (r Row) RevokePath() string {
	return LinksPattern + "/" + strconv.FormatInt(r.ID, 10) + "/revoke"
}

// Dialog lists the live links of recipe id of the request's household with
// their makers. A maker who never opened a profile shows under the name their
// email gives; a failed profile read is a failure.
func (l *Links) Dialog(r *http.Request, id int64) (Dialog, error) {
	ctx := r.Context()
	links, err := l.Service.List(ctx, caller.FromContext(ctx), id)
	if err != nil {
		return Dialog{}, fmt.Errorf("list share links of recipe %d: %w", id, err)
	}
	origin, err := weboauth.Origin(l.PublicBaseURL, l.DevBypass, r)
	if err != nil {
		return Dialog{}, fmt.Errorf("address of share links: %w", err)
	}
	d := Dialog{RecipeID: id, Rows: make([]Row, 0, len(links))}
	for _, k := range links {
		p, err := l.Profiles.ByEmail(ctx, k.CreatedBy)
		if err != nil && !errors.Is(err, apiprofile.ErrNotFound) {
			return Dialog{}, fmt.Errorf("read profile of the maker of share link %d: %w", k.ID, err)
		}
		if err != nil {
			p = apiprofile.Profile{Email: k.CreatedBy}
		}
		shown := p.As(apiprofile.SameHousehold)
		row := Row{
			ID: k.ID, Name: shown.Name, Email: k.CreatedBy,
			Made: k.CreatedAt.In(time.UTC).Format(dayLayout), Until: k.ExpiresAt.In(time.UTC).Format(dayLayout),
			URL: origin + sharedPath + k.Token,
		}
		if shown.Avatar != "" {
			row.AvatarSrc = webprofile.AvatarSrc(p.Address, shown.Avatar)
		}
		d.Rows = append(d.Rows, row)
	}
	return d, nil
}

// LinksRoutes returns the routes that make and revoke links, relative to
// LinksPattern. The household acted for is the one the membership middleware
// stored on the request, never one the request names.
func LinksRoutes(l *Links) chi.Router {
	r := chi.NewRouter()
	r.Get("/{recipeID}", l.open)
	r.Post("/new/{recipeID}", l.make)
	r.Post("/{id}/revoke", l.revoke)
	return r
}

// open answers the Share button with the dialog's body, drawn when it is
// pressed so the recipe page does no share-link work of its own.
func (l *Links) open(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "recipeID")
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	d, err := l.Dialog(r, id)
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	layout.Render(w, r, http.StatusOK, LinksBody(d))
}

func (l *Links) make(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "recipeID")
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	if _, err := l.Service.Make(r.Context(), caller.FromContext(r.Context()), id); err != nil {
		layout.Fail(w, r, fmt.Errorf("make share link of recipe %d: %w", id, err))
		return
	}
	l.answer(w, r, id, "The link was made, but the links could not be shown.")
}

// revoke takes the recipe whose dialog is open as the form field "recipe", the
// list to draw afterwards. A link that is not live on that recipe is ErrNotFound
// and nothing is revoked, so the field cannot be used to revoke a link of the
// household's other recipes through this recipe's dialog.
func (l *Links) revoke(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		layout.Fail(w, r, err)
		return
	}
	recipeID, err := strconv.ParseInt(r.PostFormValue("recipe"), 10, 64)
	if err != nil || recipeID <= 0 {
		layout.Fail(w, r, fmt.Errorf("recipe %q: %w", r.PostFormValue("recipe"), layout.ErrNotFound))
		return
	}
	c := caller.FromContext(r.Context())
	links, err := l.Service.List(r.Context(), c, recipeID)
	if err != nil {
		layout.Fail(w, r, fmt.Errorf("list share links of recipe %d: %w", recipeID, err))
		return
	}
	if !slices.ContainsFunc(links, func(k apisharing.ShareLink) bool { return k.ID == id }) {
		layout.Fail(w, r, fmt.Errorf("share link %d of recipe %d: %w", id, recipeID, layout.ErrNotFound))
		return
	}
	if err := l.Service.Revoke(r.Context(), c, id); err != nil {
		layout.Fail(w, r, fmt.Errorf("revoke share link %d: %w", id, err))
		return
	}
	l.answer(w, r, recipeID, "The link was revoked, but the links could not be shown.")
}

// ProblemHeader carries, on an error response, what the dialog should say when
// the default for the form ("Could not send the copy.") would be wrong: the
// change was made and only drawing the list again failed.
const ProblemHeader = "X-Share-Problem"

// answer draws the dialog's body again for htmx, and without scripts goes back
// to the recipe. The change is already made, so a failure to draw the list is an
// error of its own: it is logged and answered 500 with done, and never reported
// as a failure of the change.
func (l *Links) answer(w http.ResponseWriter, r *http.Request, recipeID int64, done string) {
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, recipepath.View(recipeID, ""), http.StatusSeeOther)
		return
	}
	d, err := l.Dialog(r, recipeID)
	if err != nil {
		w.Header().Set(ProblemHeader, done)
		layout.WriteError(w, r, fmt.Errorf("redraw share dialog of recipe %d after the change: %w", recipeID, err))
		return
	}
	layout.Render(w, r, http.StatusOK, LinksBody(d))
}

//go:embed assets/links.css
var linksCSS string

//go:embed assets/links.js
var linksJS string

// linksAssets is the dialog's stylesheet and script, written into the page with
// the dialog: nothing is fetched, and no route serves them.
func linksAssets() templ.Component {
	return templ.Raw("<style>" + linksCSS + "</style><script>" + linksJS + "</script>")
}
