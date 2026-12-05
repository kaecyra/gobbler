package web

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apirecipes "github.com/kaecyra/gobbler/internal/api/recipes"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	websharing "github.com/kaecyra/gobbler/internal/web/sharing"
)

// shareLinks builds what the recipe page's Share dialog and the routes that
// send a copy, make and revoke links are served from (ADR-00060).
func shareLinks(d Deps) (*websharing.Links, error) {
	svc, err := apisharing.NewLinks(apisharing.LinkDeps{Store: apirecipes.NewStore(d.DB), Members: apihouseholds.NewStore(d.DB)})
	if err != nil {
		return nil, fmt.Errorf("build share link service: %w", err)
	}
	return &websharing.Links{
		Service: svc, Profiles: apiprofile.NewStore(d.DB),
		PublicBaseURL: d.Config.OIDC.PublicBaseURL, DevBypass: d.Config.Server.DevAuthBypass,
	}, nil
}

// mountShareLinks mounts the Share dialog's routes and returns the links, which
// mountFeatures hands to mountSharing so a send can redraw the dialog; the recipe
// page gets only a flag saying whether to show the Share button. If the links
// cannot be built, which only a nil dependency causes, every route still exists
// and answers 500 with the cause, as the other pages do, it returns nil, and the
// recipe page shows no Share button.
func mountShareLinks(r chi.Router, d Deps) *websharing.Links {
	links, err := shareLinks(d)
	if err != nil {
		log := d.Logger
		if log == nil {
			log = slog.Default()
		}
		log.Error("share links unavailable", "error", err.Error())
		r.Mount(websharing.LinksPattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "share links are not available: "+err.Error(), http.StatusInternalServerError)
		}))
		return nil
	}
	r.Mount(websharing.LinksPattern, websharing.LinksRoutes(links))
	return links
}
