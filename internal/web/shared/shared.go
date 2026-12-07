// Package shared is the public page of a share link: /shared/{token}
// (ADR-00060, ADR-00029 as amended). Anyone holding a live token may open it,
// signed in or not, and it shows the one recipe the token names as it is now,
// drawn with the recipe page's own components and none of the household's own
// data. The token is the only credential, so every handler here reads through
// the link service by token and by nothing else, and a token that is unknown,
// revoked or expired, or belongs to a suspended household (ADR-00062), is one
// 404.
//
// What the visitor sees depends on who they are (ADR-00060, Who sees what): with
// no identity the recipe sits behind a dialog that offers to sign in and add it
// or to just read it; a member of another household is offered "Add to my
// recipes"; a member of the recipe's own household is sent to the recipe page;
// a person signed in with no household has a dialog that starts one and adds
// the recipe, while the operator's sign-up setting is on, and otherwise one that
// says an invitation is needed.
package shared

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kaecyra/gobbler/internal/api/caller"
	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/recipepath"
	"github.com/kaecyra/gobbler/internal/web/layout"
	"github.com/kaecyra/gobbler/internal/web/recipeview"
)

// Pattern is where the router mounts Routes. The prefix is public
// (layout.SharedPrefix), so it must stay in step with it.
const Pattern = "/shared"

// Links is what the pages use from the link service
// (*apisharing.LinkService satisfies it). Everything but Add is read by token
// alone.
type Links interface {
	Read(ctx context.Context, token string) (apisharing.Shared, error)
	Resolve(ctx context.Context, token string) (apisharing.SharedRecipe, error)
	PictureKey(ctx context.Context, token string) (string, bool, error)
	Thumbnail(ctx context.Context, token string) (apisharing.Thumbnail, error)
	Add(ctx context.Context, c apisharing.Caller, token string) (int64, error)
}

// Profiles is what the pages use from the profile service
// (*apiprofile.Service satisfies it): the sharer's name and avatar as the
// anonymous relation sees them.
type Profiles interface {
	SharedBy(ctx context.Context, email, householdName string) (apiprofile.Shown, error)
	OpenSharedByAvatar(ctx context.Context, email string) ([]byte, error)
}

// Households is what the pages use from the household service
// (*apihouseholds.Service satisfies it). Signup is the one door to a household
// from a shared page: it refuses while the operator's setting is off, so the
// page never has to be trusted to hide the form.
type Households interface {
	Signup(ctx context.Context, c apihouseholds.Caller, name string) (apihouseholds.Household, error)
	// SignupOpen says whether the operator's setting is on. The page reads it
	// only to choose between its two dialogs; Signup is what enforces it.
	SignupOpen(ctx context.Context) (bool, error)
}

// Media is the store the pictures are read from (media.Store satisfies it).
type Media interface {
	Get(ctx context.Context, key string) ([]byte, error)
}

// Deps is what the routes need.
type Deps struct {
	Links    Links
	Profiles Profiles
	Media    Media
	// Households is optional: without it a person in no household is told an
	// invitation is needed.
	Households Households
}

// Routes returns the routes of the shared page, relative to Pattern.
//
//	GET  /{token}          the recipe, or the recipe page of its own household's member
//	GET  /{token}/picture  the recipe's picture, under the share's own path
//	GET  /{token}/avatar   the sharer's uploaded avatar, as an anonymous viewer sees it
//	GET  /{token}/thumbnail the preview image of the recipe's video, if one is stored
//	POST /{token}/signin   mark the add as pending, then sign in and return to the page
//	POST /{token}/add      add the recipe to the signed-in member's household
//	POST /{token}/household start a household for a person in none, then add the recipe to it
func Routes(d Deps) chi.Router {
	h := &handler{Deps: d}
	r := chi.NewRouter()
	r.Get("/{token}", h.page)
	r.Get("/{token}/picture", h.picture)
	r.Get("/{token}/avatar", h.avatar)
	r.Get("/{token}/thumbnail", h.thumbnail)
	r.Post("/{token}/signin", h.signin)
	r.Post("/{token}/add", h.add)
	r.Post("/{token}/household", h.start)
	return r
}

type handler struct{ Deps }

// viewer is how the person opening the page stands to it.
type viewer int

const (
	// stranger has no identity.
	stranger viewer = iota
	// member belongs to another household than the recipe's.
	member
	// ownMember belongs to the recipe's own household.
	ownMember
	// noHousehold is signed in and belongs to none.
	noHousehold
)

// viewerOf works out who opens the page of the link sh from the request's own
// identity and household, which the middleware verified.
func viewerOf(ctx context.Context, sh apisharing.SharedRecipe) viewer {
	if _, ok := auth.EmailFromContext(ctx); !ok {
		return stranger
	}
	h, ok := apihouseholds.FromContext(ctx)
	switch {
	case !ok:
		return noHousehold
	case h.ID == sh.HouseholdID:
		return ownMember
	default:
		return member
	}
}

func (h *handler) page(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	sh, err := h.Links.Read(r.Context(), token)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("read shared recipe: %w", err))
		return
	}
	who := viewerOf(r.Context(), sh.Link)
	if who == ownMember {
		// The household has the recipe itself; its page is the one to read.
		http.Redirect(w, r, recipepath.View(sh.Link.RecipeID, sh.Recipe.Name), http.StatusFound)
		return
	}
	addNow := consumePending(w, r, token)
	by, err := h.Profiles.SharedBy(r.Context(), sh.Link.CreatedBy, sh.Household)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("name who shared: %w", err))
		return
	}
	base := Pattern + "/" + token
	pic, err := h.pictureSrc(r.Context(), token, base)
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	var open bool
	if who == noHousehold {
		if open, err = h.signupOpen(r.Context()); err != nil {
			layout.WriteError(w, r, err)
			return
		}
	}
	page := Page{
		SignupOpen: open,
		Token:      token, Base: base, RecipeName: sh.Recipe.Name, Expires: sh.Link.ExpiresAt,
		By: by, ByAvatar: avatarSrc(base, by.Avatar), Viewer: who, AddNow: addNow && who == member,
	}
	recipeview.RenderPublic(w, r, recipeview.Public{
		LinkID: sh.Link.LinkID, Base: base, Recipe: sh.Recipe, Catalog: sh.Catalog, Picture: pic, HasThumbnail: sh.HasThumbnail,
		Banner: banner(page), Actions: actions(page), Dialog: dialog(page),
	})
}

// Page is what the parts the shared page adds to the recipe are drawn from.
type Page struct {
	Token, Base, RecipeName string
	Expires                 time.Time
	// By is the sharer as the anonymous relation shows them, and ByAvatar the
	// address of their uploaded avatar, empty for the default drawing.
	By       apiprofile.Shown
	ByAvatar string
	Viewer   viewer
	// AddNow says the visitor followed this page's sign-in and has come back, so
	// the page presses Add once (see pendingCookie).
	AddNow bool
	// SignupOpen says the operator allows a household to be started from a
	// shared page, which a person in no household is offered.
	SignupOpen bool
}

// ExpiresText is the day the link stops working: "4 January", in UTC so the
// page does not depend on the server's zone.
func (p Page) ExpiresText() string { return p.Expires.UTC().Format("2 January") }

// SignInPath is where the dialog's sign-in form posts: the page's own sign-in
// route, which marks the add as pending and sends the visitor on to sign in and
// back to this page (signin). It is a POST so that a request from another site
// is refused before it sets anything.
func (p Page) SignInPath() string { return p.Base + signInRoute }

const signInRoute = "/signin"

// AddPath is where the add form posts.
func (p Page) AddPath() string { return p.Base + "/add" }

// HouseholdPath is where the start-a-household form posts.
func (p Page) HouseholdPath() string { return p.Base + householdRoute }

const householdRoute = "/household"

// pendingCookie marks an add as pending for one share across the sign-in round
// trip (ADR-00060). The dialog's sign-in route sets it, for a visitor with no
// identity only, with the token as its value; the page they come back to
// presses Add once and clears it. A link alone, such as a cross-site one that
// carries a query parameter, sets nothing, so it cannot make a signed-in member
// add a recipe. It is HttpOnly, SameSite=Lax (sent on the top-level return from
// the issuer) and short-lived, like the sign-in's own pending cookie.
const (
	pendingCookie   = "gobbler_share_add"
	pendingLifetime = 15 * time.Minute
)

func pendingCookieFor(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: pendingCookie, Value: value, Path: Pattern + "/", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	}
}

// consumePending reports whether the request carries the pending add of this
// token, and clears it: a pending add is used once, whoever the visitor is.
func consumePending(w http.ResponseWriter, r *http.Request, token string) bool {
	c, err := r.Cookie(pendingCookie)
	if err != nil {
		return false
	}
	http.SetCookie(w, pendingCookieFor("", -1))
	return c.Value == token
}

// signin marks the add as pending for a visitor with no identity and sends them
// to sign in, to return to this page. It answers POST only, which the router's
// cross-origin protection checks: a link or a form on another site cannot set the
// mark. Someone already signed in has nothing to sign in for and goes to the
// page, with nothing pending.
func (h *handler) signin(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	sh, err := h.Links.Resolve(r.Context(), token)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("sign in to add shared recipe: %w", err))
		return
	}
	base := Pattern + "/" + token
	if viewerOf(r.Context(), sh) != stranger {
		http.Redirect(w, r, base, http.StatusSeeOther)
		return
	}
	http.SetCookie(w, pendingCookieFor(token, int(pendingLifetime/time.Second)))
	http.Redirect(w, r, layout.SignInPath+"?next="+url.QueryEscape(base), http.StatusSeeOther)
}

// pictureSrc is the address of the recipe's picture under the share's path,
// empty when it has none. The version goes in the query so a new picture is a new
// address; the picture route revalidates, so a revoked link stops serving it.
func (h *handler) pictureSrc(ctx context.Context, token, base string) (string, error) {
	key, ok, err := h.Links.PictureKey(ctx, token)
	if err != nil {
		return "", fmt.Errorf("find picture of shared recipe: %w", err)
	}
	if !ok {
		return "", nil
	}
	return base + "/picture?v=" + url.QueryEscape(version(key)), nil
}

// avatarSrc is the address of the sharer's uploaded avatar under the share's
// path, empty when they have none.
func avatarSrc(base, key string) string {
	if key == "" {
		return ""
	}
	return base + "/avatar?v=" + url.QueryEscape(version(key))
}

// version is the part of a media key that changes with the picture.
func version(key string) string { return strings.TrimSuffix(path.Base(key), ".webp") }

func (h *handler) picture(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	key, ok, err := h.Links.PictureKey(r.Context(), token)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("picture of shared recipe: %w", err))
		return
	}
	if !ok {
		layout.WriteError(w, r, fmt.Errorf("shared recipe has no picture: %w", layout.ErrNotFound))
		return
	}
	h.serve(w, r, key, "shared recipe picture")
}

func (h *handler) thumbnail(w http.ResponseWriter, r *http.Request) {
	t, err := h.Links.Thumbnail(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("thumbnail of shared recipe: %w", err))
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", t.ContentType)
	hd.Set("X-Content-Type-Options", "nosniff")
	// Revalidated each time, not kept for a day as the household's own is: the
	// address is the share's, which can be revoked.
	hd.Set("Cache-Control", "private, no-cache")
	if _, err := w.Write(t.Content); err != nil {
		slog.Warn("write shared thumbnail", "error", err.Error())
	}
}

func (h *handler) avatar(w http.ResponseWriter, r *http.Request) {
	sh, err := h.Links.Resolve(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("avatar of who shared: %w", err))
		return
	}
	b, err := h.Profiles.OpenSharedByAvatar(r.Context(), sh.CreatedBy)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("avatar of who shared: %w", err))
		return
	}
	writeImage(w, b)
}

// serve answers a media object with its ETag and no cache without revalidation:
// the address is the share's, which can be revoked, so the browser asks each
// time and the handler checks the token again.
func (h *handler) serve(w http.ResponseWriter, r *http.Request, key, what string) {
	// The tag is the picture's version alone: the key names the recipe's id.
	etag := `"` + version(key) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	b, err := h.Media.Get(r.Context(), key)
	if err != nil {
		// The object is gone from the store: the page turns the 404 into the
		// placeholder band, and the fault is the operator's to hear of.
		slog.WarnContext(r.Context(), "shared picture missing from the media store", "error", err.Error(), "what", what)
		layout.WriteError(w, r, fmt.Errorf("%s: %w", what, layout.ErrNotFound))
		return
	}
	writeImage(w, b)
}

func writeImage(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(b); err != nil {
		slog.Warn("write shared image", "error", err.Error())
	}
}

// add copies the recipe into the signed-in member's household and goes to the
// copy. Someone with no identity is sent to sign in and back; a member of the
// recipe's own household is sent to the recipe, which they already have.
func (h *handler) add(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	sh, err := h.Links.Resolve(r.Context(), token)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("add shared recipe: %w", err))
		return
	}
	switch viewerOf(r.Context(), sh) {
	case stranger:
		// Signing in is the dialog's, which marks the add as pending; here the
		// visitor has pressed nothing that may.
		http.Redirect(w, r, Pattern+"/"+token, http.StatusSeeOther)
		return
	case ownMember:
		http.Redirect(w, r, recipepath.View(sh.RecipeID, ""), http.StatusSeeOther)
		return
	}
	id, err := h.Links.Add(r.Context(), caller.FromContext(r.Context()), token)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("add shared recipe: %w", err))
		return
	}
	http.Redirect(w, r, recipepath.View(id, ""), http.StatusSeeOther)
}

// start makes a household named by the form for a signed-in person in none, then
// adds the recipe to it and goes to the copy (ADR-00060, Creating a household
// from a shared page). Household.Signup refuses while the operator's setting is
// off, so a posted form cannot make one the page did not offer. Someone with no
// identity is sent to the page, and someone with a household has no use for a
// second one: they go to the page too, which offers them Add.
//
// The two steps are not one transaction: when the household was made and the add
// failed, the person has a household and no recipe. householdWithoutRecipe tells
// them so, and the page, which now offers them Add, is where they try again.
func (h *handler) start(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	sh, err := h.Links.Resolve(r.Context(), token)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("start a household from shared recipe: %w", err))
		return
	}
	switch viewerOf(r.Context(), sh) {
	case ownMember:
		http.Redirect(w, r, recipepath.View(sh.RecipeID, ""), http.StatusSeeOther)
		return
	case stranger, member:
		http.Redirect(w, r, Pattern+"/"+token, http.StatusSeeOther)
		return
	}
	if h.Households == nil {
		layout.WriteError(w, r, fmt.Errorf("start a household: %w", apihouseholds.ErrSignupClosed))
		return
	}
	c := caller.FromContext(r.Context())
	hh, err := h.Households.Signup(r.Context(), c, r.PostFormValue("name"))
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("start a household from shared recipe: %w", err))
		return
	}
	c.Household = hh
	id, err := h.Links.Add(r.Context(), c, token)
	if err != nil {
		h.householdWithoutRecipe(w, r, token, hh, err)
		return
	}
	http.Redirect(w, r, recipepath.View(id, ""), http.StatusSeeOther)
}

// householdWithoutRecipe answers a start whose household was made and whose add
// then failed. It is the error page the repository uses when a page knows more
// about its failure than the status table (layout.ErrorPageView), with the
// failure's own status, because the person needs one fact: their household is
// ready and the recipe is not in it. The way on is the shared page, which offers
// them Add now, so Add is the retry; when the link died in between the page is
// gone too, so it is their recipes.
func (h *handler) householdWithoutRecipe(w http.ResponseWriter, r *http.Request, token string, hh apihouseholds.Household, err error) {
	status := http.StatusInternalServerError
	away := layout.ErrorAction{Label: "Back to the recipe", Href: Pattern + "/" + token, Primary: true}
	if errors.Is(err, apisharing.ErrNotFound) {
		status = http.StatusNotFound
		away = layout.ErrorAction{Label: "Go to your recipes", Href: "/recipes", Primary: true}
	}
	slog.ErrorContext(r.Context(), "household started but the shared recipe was not added",
		"household_id", hh.ID, "status", status, "error", err.Error())
	layout.Render(w, r, status, layout.ErrorPageView(layout.ErrorView{
		Status: status, Mascot: layout.MascotWink, Label: "Household",
		Heading: "Your household is ready",
		Body:    hh.Name + " was made, but the recipe wasn't added.",
		Actions: []layout.ErrorAction{away},
	}))
}

// signupOpen is the page's read of the sign-up setting; with no household
// service wired it is off.
func (h *handler) signupOpen(ctx context.Context) (bool, error) {
	if h.Households == nil {
		return false, nil
	}
	return h.Households.SignupOpen(ctx)
}
