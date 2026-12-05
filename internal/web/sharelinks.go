package web

import (
	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	apiprofile "github.com/kaecyra/gobbler/internal/api/profile"
	apirecipes "github.com/kaecyra/gobbler/internal/api/recipes"
	apisharing "github.com/kaecyra/gobbler/internal/api/sharing"
	websharing "github.com/kaecyra/gobbler/internal/web/sharing"
)

// shareLinks builds what the recipe page's Share dialog and the routes that
// send a copy, make and revoke links are served from (ADR-00060). NewLinks fails
// only when a dependency is nil, and both are built here, so a failure is a
// programming error and stops start-up with its cause, as the embedded static
// directory check in web.go does, instead of leaving the page without a Share
// button.
func shareLinks(d Deps) *websharing.Links {
	svc, err := apisharing.NewLinks(apisharing.LinkDeps{Store: apirecipes.NewStore(d.DB), Members: apihouseholds.NewStore(d.DB)})
	if err != nil {
		panic("share links: " + err.Error())
	}
	return &websharing.Links{
		Service: svc, Profiles: apiprofile.NewStore(d.DB),
		PublicBaseURL: d.Config.OIDC.PublicBaseURL, DevBypass: d.Config.Server.DevAuthBypass,
	}
}
