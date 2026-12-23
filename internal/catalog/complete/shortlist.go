package complete

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/kaecyra/gobbler/internal/catalog/usda"
)

// ShortlistSize is how many foods the model chooses from for one ingredient.
const ShortlistSize = 40

var wordRE = regexp.MustCompile(`[a-z]+`)

// Shortlist returns the at most n foods whose descriptions share the most of
// name's words, fewest other words first, then by id. A food sharing none is
// left out. It is pure, so the same name always gets the same list.
func Shortlist(name string, foods []usda.Food, n int) []usda.Food {
	want := words(name)
	type scored struct {
		food          usda.Food
		shared, total int
	}
	var hits []scored
	for _, f := range foods {
		have := words(f.Description)
		shared := 0
		for w := range want {
			if have[w] {
				shared++
			}
		}
		if shared > 0 {
			hits = append(hits, scored{f, shared, len(have)})
		}
	}
	slices.SortFunc(hits, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.shared, a.shared), cmp.Compare(a.total, b.total), cmp.Compare(a.food.ID, b.food.ID))
	})
	hits = hits[:min(n, len(hits))]
	out := make([]usda.Food, len(hits))
	for i, h := range hits {
		out[i] = h.food
	}
	return out
}

// words is the set of s's words, each roughly singular.
func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range wordRE.FindAllString(strings.ToLower(s), -1) {
		out[singular(w)] = true
	}
	return out
}

func singular(w string) string {
	if len(w) <= 3 {
		return w
	}
	for _, r := range []struct{ suffix, with string }{{"ies", "y"}, {"oes", "o"}, {"s", ""}} {
		if stem, ok := strings.CutSuffix(w, r.suffix); ok {
			return stem + r.with
		}
	}
	return w
}
