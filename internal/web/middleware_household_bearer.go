package web

import (
	"errors"
	"net/http"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/mcp"
	"github.com/kaecyra/gobbler/internal/web/layout"
	weboauth "github.com/kaecyra/gobbler/internal/web/oauth"
)

// The machine-facing endpoint (layout.BearerPath) has its own identity source
// (ADR-00031, ADR-00034). The three pieces below keep it apart from the
// session and keep one admission rule:
//
//   - onSession wraps the session authenticator and skips it for the endpoint,
//     so a cookie never authenticates it and a request without one is never
//     redirected to sign-in;
//   - onBearer authenticates the endpoint by bearer credential alone (mcp.Bearer);
//   - membership (middleware_household.go) then decides admission for the
//     credential's owner with the same layout.Admits rule as for a session.

// bearerRequest reports whether the request is for the bearer endpoint, in
// either form of its path. Either form counts, so an encoding cannot carry a
// request to the endpoint past the bearer check, nor onto the session path.
func bearerRequest(r *http.Request) bool {
	return layout.IsBearerPath(r.URL.Path) || layout.IsBearerPath(r.URL.EscapedPath())
}

// onSession applies the session authenticator to every request but the bearer
// endpoint's.
func onSession(session func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		withSession := session(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if bearerRequest(r) {
				next.ServeHTTP(w, r)
				return
			}
			withSession.ServeHTTP(w, r)
		})
	}
}

// siteOf works out where the bearer endpoint is reached (weboauth.Origin). When
// the origin is unknown the site carries nothing: no token is accepted and a
// refusal names no metadata.
func siteOf(cfg config.Config) func(*http.Request) mcp.Site {
	return func(r *http.Request) mcp.Site {
		origin, err := weboauth.Origin(cfg.OIDC.PublicBaseURL, cfg.Server.DevAuthBypass, r)
		if err != nil {
			return mcp.Site{}
		}
		return mcp.Site{Origin: origin, MetadataURL: origin + weboauth.ResourceMetadataPath}
	}
}

// onBearer applies the bearer authenticator to the bearer endpoint's requests
// and passes every other request through. The request's site is on the context
// for the authenticator, the credential verifiers and every refusal after it.
func onBearer(site func(*http.Request) mcp.Site, bearer func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		withBearer := bearer(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if bearerRequest(r) {
				withBearer.ServeHTTP(w, r.WithContext(mcp.WithSite(r.Context(), site(r))))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// admitBearer is membership for the bearer endpoint, after mcp.Bearer verified
// the credential. A personal credential is admitted exactly as a session of
// its owner would be: by the owner's membership, found by members. A household
// credential acts for its household, which exists while the credential does
// (deleting a household deletes its keys). An OAuth token is personal: it acts
// as its grant's owner. Refusals are plain text, since the
// caller is a program. The caller has refused dot segments.
//
// A credential of a suspended household, or of a member of one, is refused
// with 403 (ADR-00062). A personal credential's request records its owner as
// seen through the same throttle a session's does; a household credential acts
// as no member, so it records nobody.
func admitBearer(members memberLookup, ops config.Operator, seen *seenThrottle, next http.Handler, w http.ResponseWriter, r *http.Request) {
	c, ok := mcp.CredentialFrom(r.Context())
	if !ok {
		// onBearer runs first; reaching here is a wiring fault, and failing
		// closed is the only safe answer.
		mcp.Unauthorized(w, r)
		return
	}
	if !layout.IsBearerPath(r.URL.Path) || !layout.IsBearerPath(r.URL.EscapedPath()) {
		layout.WriteError(w, r, layout.ErrNotFound)
		return
	}
	h := apihouseholds.Household{ID: c.HouseholdID, Name: c.HouseholdName}
	if c.HouseholdID == 0 {
		var err error
		h, err = members.ForEmail(r.Context(), c.Email)
		switch {
		case err == nil:
		case errors.Is(err, apihouseholds.ErrNotFound), errors.Is(err, apihouseholds.ErrInvalid):
			http.Error(w, "this credential's owner is not a member of a household", http.StatusForbidden)
			return
		default:
			layout.WriteError(w, r, err)
			return
		}
		seen.record(r.Context(), members, c.Email)
	}
	suspended, err := members.IsSuspended(r.Context(), h.ID)
	if err != nil {
		layout.WriteError(w, r, err)
		return
	}
	if suspended {
		http.Error(w, "this credential's household is suspended", http.StatusForbidden)
		return
	}
	if !admits(r, true, ops.IsOperator(c.Email)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	next.ServeHTTP(w, r.WithContext(apihouseholds.WithContext(r.Context(), h)))
}
