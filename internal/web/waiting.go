package web

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/kaecyra/gobbler/internal/api/caller"
	apihouseholds "github.com/kaecyra/gobbler/internal/api/households"
	"github.com/kaecyra/gobbler/internal/web/layout"
)

// draftCounter is what the nav's count needs from the recipe service
// (*apirecipes.Service satisfies it).
type draftCounter interface {
	WaitingDrafts(ctx context.Context, c caller.Caller) (int, error)
}

// ingredientCounter is what the operator's count needs from the catalog
// service (*apicatalog.Bound satisfies it).
type ingredientCounter interface {
	OperatorCountNewIngredients(ctx context.Context) (int, error)
}

// waitingCounts tells the layout how to count what waits for the person: their
// household's drafts, for the badge on the import entry of the nav (ADR-00049),
// and an operator's new ingredients, for the one on Operator (ADR-00064). Like
// the avatar, each count is lazy: one COUNT query, made only when a page
// renders the nav for somebody it concerns.
func waitingCounts(drafts draftCounter, ingredients ingredientCounter, log *slog.Logger) func(http.Handler) http.Handler {
	// A badge is a reminder on a page that works without it: when the count
	// fails the page is shown with no badge, and the failure is logged.
	orNone := func(ctx context.Context, n int, err error) int {
		if err != nil {
			log.WarnContext(ctx, "count what is waiting for the nav", "error", err.Error())
			return 0
		}
		return n
	}
	countDrafts := func(ctx context.Context) int {
		c := caller.FromContext(ctx)
		if _, member := apihouseholds.FromContext(ctx); !member || c.Person == "" {
			return 0
		}
		n, err := drafts.WaitingDrafts(ctx, c)
		return orNone(ctx, n, err)
	}
	countIngredients := func(ctx context.Context) int {
		if !layout.IsOperator(ctx) {
			return 0
		}
		n, err := ingredients.OperatorCountNewIngredients(ctx)
		return orNone(ctx, n, err)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := layout.WithWaiting(r.Context(), layout.WaitingDrafts, countDrafts)
			ctx = layout.WithWaiting(ctx, layout.WaitingIngredients, countIngredients)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// completeAfterWrites calls complete after every request that may have written
// something, once its transaction has ended, so an ingredient a recipe brought
// in is completed within seconds whichever page or tool saved it (ADR-00064).
// complete must return quickly; nil does nothing.
func completeAfterWrites(complete func(ctx context.Context)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if complete == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				complete(context.WithoutCancel(r.Context()))
			}
		})
	}
}
