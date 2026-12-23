package layout

import (
	"context"
	"strconv"
	"sync"
)

// Waiting is something a nav entry counts, shown as a badge on it.
type Waiting struct {
	// ID is the badge's data-testid.
	ID string
	// one and many finish the entry's accessible name, after the number.
	one, many string
}

// What the nav counts: the signed-in member's household's drafts waiting for
// review (ADR-00049), and, for the operator, the new ingredients waiting for a
// decision (ADR-00064).
var (
	WaitingDrafts      = &Waiting{ID: "waiting-drafts", one: "draft waiting for review", many: "drafts waiting for review"}
	WaitingIngredients = &Waiting{ID: "waiting-ingredients", one: "ingredient waiting for a decision", many: "ingredients waiting for a decision"}
)

// WithWaiting tells the nav how to count what. count returns 0 when there are
// none, or when the number cannot be read. It runs at most once, and only when
// the nav renders an entry that shows it, so a fragment, a redirect and a page
// served to a non-member cost no query.
func WithWaiting(ctx context.Context, what *Waiting, count func(ctx context.Context) int) context.Context {
	return context.WithValue(ctx, what, sync.OnceValue(func() int { return count(ctx) }))
}

// waitingCount is the badge count for item, 0 for an entry that counts
// nothing.
func waitingCount(ctx context.Context, item navItem) int {
	if item.Waiting == nil {
		return 0
	}
	if f, ok := ctx.Value(item.Waiting).(func() int); ok {
		return f()
	}
	return 0
}

// menuWaiting is the count for the menu button: everything waiting in the
// entries behind it.
func menuWaiting(ctx context.Context) int {
	n := 0
	for _, item := range navItems {
		if item.Menu && visible(ctx, item) {
			n += waitingCount(ctx, item)
		}
	}
	return n
}

// navLabel is item's accessible name, with the count waiting when its badge
// shows one.
func navLabel(item navItem, waiting int) string {
	switch {
	case waiting == 1:
		return item.Label + ", 1 " + item.Waiting.one
	case waiting > 1:
		return item.Label + ", " + strconv.Itoa(waiting) + " " + item.Waiting.many
	}
	return item.Label
}

// menuLabel is the menu button's accessible name.
func menuLabel(waiting int) string {
	if waiting == 0 {
		return "More sections"
	}
	return "More sections, " + strconv.Itoa(waiting) + " waiting"
}
