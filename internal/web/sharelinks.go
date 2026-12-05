package web

import (
	"log/slog"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apirecipes "github.com/kaecyra/gobbler/internal/api/recipes"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	websharing "github.com/kaecyra/gobbler/internal/web/sharing"
)

// shareLinks builds what the recipe page's Share button and the routes that
// make and revoke links are served from (ADR-00060). It returns nil, after
// logging why, if the service cannot be built, which the deps below make
// unreachable; the page then shows no Share button.
func shareLinks(d Deps) *websharing.Links {
	hs := apihouseholds.NewStore(d.DB)
	svc, err := apisharing.NewLinks(apisharing.LinkDeps{Store: apirecipes.NewStore(d.DB), Members: hs})
	if err != nil {
		log := d.Logger
		if log == nil {
			log = slog.Default()
		}
		log.Error("share links unavailable", "error", err.Error())
		return nil
	}
	return &websharing.Links{
		Service: svc, Profiles: apiprofile.NewStore(d.DB),
		PublicBaseURL: d.Config.OIDC.PublicBaseURL, DevBypass: d.Config.Server.DevAuthBypass,
	}
}
