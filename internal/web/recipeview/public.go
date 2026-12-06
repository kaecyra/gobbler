package recipeview

import (
	"fmt"
	"net/http"

	"github.com/a-h/templ"

	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// SharedThumbnailRoute is the video preview's path below a shared page's own
// (Public.Base), which the package that serves the link answers.
const SharedThumbnailRoute = "/thumbnail"

// publicView is what makes the recipe page the page of a share link
// (ADR-00060), which a visitor with no identity may open.
type publicView struct {
	// Base is the page's own path, /shared/{token}, which the scale and unit
	// links keep the visitor on.
	Base string
	// Banner stands where the household's breadcrumb is, Actions where its
	// Share, shopping and cook controls are, and Dialog after the recipe. They
	// come from the package that serves the link and know nothing of the
	// household.
	Banner, Actions, Dialog templ.Component
}

// Public is the recipe of a share link, to be drawn as the shared page. The
// recipe is the document alone: it carries no rating and no origin, and the
// household's notes, made-it log, revisions and proposals are never read for
// it, so the page has none to show.
type Public struct {
	// LinkID names the page where the recipe's own id would be. The visitor is
	// not given the id, and the picture band's variant follows this one. No
	// address on the page holds the recipe's id.
	LinkID int64
	// Base is the path of the page, /shared/{token}.
	Base   string
	Recipe recipe.Recipe
	// Catalog names the recipe's ingredients and equipment, in the household
	// that shared it.
	Catalog Catalog
	// Picture is the address of the recipe's picture under the share's own
	// path, empty for none, which shows the placeholder band.
	Picture string
	// HasThumbnail says the preview image of the recipe's video is stored, and
	// is then served at Base + SharedThumbnailRoute (ADR-00021).
	HasThumbnail bool
	// Banner, Actions and Dialog are the parts the page adds to the recipe
	// (publicView).
	Banner, Actions, Dialog templ.Component
}

// RenderPublic draws p as the shared page and writes it, or the error page. It
// takes the same scale, servings and units as the recipe page, in the same way.
func RenderPublic(w http.ResponseWriter, r *http.Request, p Public) {
	opts, notice, ok := viewOptions(w, r, p.Recipe)
	if !ok {
		return
	}
	v, err := buildView(r.Context(), p.Catalog, p.LinkID, p.Recipe, opts)
	if err != nil {
		layout.WriteError(w, r, fmt.Errorf("build view of a shared recipe: %w", err))
		return
	}
	v.Notice = notice
	v.Picture, v.HasThumbnail = p.Picture, p.HasThumbnail
	v.Public = &publicView{Base: p.Base, Banner: p.Banner, Actions: p.Actions, Dialog: p.Dialog}
	layout.Render(w, r, http.StatusOK, sharedPage(v))
}
