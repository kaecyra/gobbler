// Package shared is the public page of a share link: /shared/{token}
// (ADR-00060, ADR-00029 as amended). Anyone holding a live token may open it,
// signed in or not, and it shows the one recipe the token names as it is now,
// drawn with the recipe page's own components and none of the household's own
// data. The token is the only credential, so every handler here reads through
// the link service by token and by nothing else, and a token that is unknown,
// revoked or expired is one 404.
//
// What the visitor sees depends on who they are (ADR-00060, Who sees what): with
// no identity the recipe sits behind a dialog that offers to sign in and add it
// or to just read it; a member of another household is offered "Add to my
// recipes"; a member of the recipe's own household is sent to the recipe page.
// The start-a-household dialog for a person in no household is its own part
// (#652) and is not drawn here.
package shared

import (
	"context"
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
	Add(ctx context.Context, c apisharing.Caller, token string) (int64, error)
}

// Profiles is what the pages use from the profile service
// (*apiprofile.Service satisfies it): the sharer's name and avatar as the
// anonymous relation sees them.
type Profiles interface {
	SharedBy(ctx context.Context, email, householdName string) (apiprofile.Shown, error)
	OpenSharedByAvatar(ctx context.Context, email string) ([]byte, error)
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
}

// Routes returns the routes of the shared page, relative to Pattern.
//
//	GET  /{token}          the recipe, or the recipe page of its own household's member
//	GET  /{token}/picture  the recipe's picture, under the share's own path
//	GET  /{token}/avatar   the sharer's uploaded avatar, as an anonymous viewer sees it
//	POST /{token}/add      add the recipe to the signed-in member's household
func Routes(d Deps) chi.Router {
	h := &handler{Deps: d}
	r := chi.NewRouter()
	r.Get("/{token}", h.page)
	r.Get("/{token}/picture", h.picture)
	r.Get("/{token}/avatar", h.avatar)
	r.Post("/{token}/add", h.add)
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
	page := Page{
		Token: token, Base: base, RecipeName: sh.Recipe.Name, Expires: sh.Link.ExpiresAt,
		By: by, ByAvatar: avatarSrc(base, by.Avatar), Viewer: who,
	}
	recipeview.RenderPublic(w, r, recipeview.Public{
		LinkID: sh.Link.LinkID, Base: base, Recipe: sh.Recipe, Catalog: sh.Catalog, Picture: pic,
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
}

// ExpiresText is the day the link stops working: "4 January", in UTC so the
// page does not depend on the server's zone.
func (p Page) ExpiresText() string { return p.Expires.UTC().Format("2 January") }

// SignInHref is sign-in with the return to this page and the add pending: the
// page adds the recipe once, then goes to it (ADR-00030, the same-site return
// rule is signin.LocalPath's).
func (p Page) SignInHref() string {
	return layout.SignInPath + "?next=" + url.QueryEscape(p.Base+"?"+addParam+"=1")
}

// AddPath is where the add form posts.
func (p Page) AddPath() string { return p.Base + "/add" }

// addParam, set on the return from sign-in, tells the page to press its own Add
// button once.
const addParam = "add"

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
	etag := `"` + key + `"`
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
		http.Redirect(w, r, Page{Base: Pattern + "/" + token}.SignInHref(), http.StatusSeeOther)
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
