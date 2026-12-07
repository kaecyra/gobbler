package nonmember

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// Pattern is where the router mounts Routes. The layout owns the path, since
// its admission rule lets a non-member open it (layout.Admits).
const Pattern = layout.NotAMemberPath

// Routes returns the page's route, relative to Pattern. A household member who
// opens it has no use for it and is sent home. A member of a suspended
// household is shown the suspended page there.
func Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := apihouseholds.FromContext(r.Context()); ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		render(w, r, http.StatusOK)
	})
	return r
}

// Refuse answers a request from a verified non-member with the page, in place
// and with status 403, so the response says nothing about whether the path
// exists. A request marked WithSuspended is answered with the suspended page
// the same way.
func Refuse(w http.ResponseWriter, r *http.Request) {
	render(w, r, http.StatusForbidden)
}

type suspendedKey struct{}

// WithSuspended marks ctx as the request of a member of a suspended household
// (ADR-00062). The membership middleware admits such a request as it admits a
// non-member's, with no household on it, and this package answers it with the
// suspended page in place of the not-a-member page.
func WithSuspended(ctx context.Context) context.Context {
	return context.WithValue(ctx, suspendedKey{}, true)
}

// Suspended reports whether ctx was marked by WithSuspended.
func Suspended(ctx context.Context) bool {
	v, _ := ctx.Value(suspendedKey{}).(bool)
	return v
}

func render(w http.ResponseWriter, r *http.Request, status int) {
	email, _ := auth.EmailFromContext(r.Context())
	if Suspended(r.Context()) {
		layout.Render(w, r, status, suspendedPage(email))
		return
	}
	layout.Render(w, r, status, page(email))
}
