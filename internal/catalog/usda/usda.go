// Package usda enriches the canonical ingredient catalog from a USDA FoodData
// Central CSV download (ADR-00008). It fills a density and an FDC id on
// ingredients that lack them, and offers a candidate for foods that match no
// ingredient. An operator runs it over a full download with `gobbler
// import-usda`; the catalog-densities maintenance task runs it over the
// extract embedded in the binary (Shipped, ADR-00061), which ExtractFiles
// reduces from a download.
//
// These rules hold throughout:
//
//   - A value a human curated is never replaced: only an empty density or an
//     empty FDC id is filled, and the name, aliases, aisle and reviewed flag
//     are written back exactly as read (ADR-00008 obligation 2).
//   - Nothing is created: a food that matches no ingredient becomes an Offer in
//     the Report, for the catalog cleanup flow to act on (obligation 3).
//   - An ingredient linked to a food by its FDC id (curated on the seed,
//     ADR-00061) takes a missing density from that food, whatever the food's
//     name. Only an ingredient with no FDC id is matched by name.
//   - Only an exact match writes: a food fills an unlinked ingredient only when
//     its whole description equals the ingredient's name or an alias. "Milk, dry, nonfat"
//     is not "milk"; matching on a leading segment would put the density of
//     whichever family member sorts first onto the generic ingredient. Such a
//     food is reported as a PartialMatch instead, and the owner opts it in by
//     adding its description as an alias and re-running.
//   - Re-running on the same input changes nothing: a filled field is no longer
//     empty, and the candidate chosen for an ingredient is independent of file
//     order.
//
// # Input format
//
// The input is a directory holding three files from a FoodData Central CSV
// download (https://fdc.nal.usda.gov/download-datasets), for example the
// Foundation Foods or SR Legacy archive:
//
//	food.csv          fdc_id, data_type, description
//	food_portion.csv  fdc_id, seq_num, amount, measure_unit_id,
//	                  portion_description, modifier, gram_weight
//	measure_unit.csv  id, name
//
// Other columns are ignored. Branded foods are skipped: their names are
// product names, not ingredients.
package usda

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/kaecyra/gobbler/internal/catalog"
)

// Input file names inside the download directory.
const (
	foodFile        = "food.csv"
	foodPortionFile = "food_portion.csv"
	measureUnitFile = "measure_unit.csv"
)

// brandedDataType is the food.csv data_type of commercial products. UNVERIFIED:
// the value is from memory. It could not be checked against the official
// Download Field Descriptions PDF (unreadable here) or the third-party
// catalogue that was checked, which describes data_type without listing values.
const brandedDataType = "branded_food"

// Catalog is what the import needs from the catalog store.
// *catalog.Store satisfies it.
type Catalog interface {
	MatchIngredient(ctx context.Context, term string) (catalog.Ingredient, bool, error)
	GetIngredient(ctx context.Context, id int64) (catalog.Ingredient, error)
	UpdateIngredient(ctx context.Context, in catalog.Ingredient) error
	ListIngredients(ctx context.Context) ([]catalog.Ingredient, error)
}

// Offer is a food that matched no catalog ingredient, suggested as a new
// canonical ingredient. It is only data: nothing is saved. There is one offer
// per food, so "Spices, cinnamon" and "Spices, cumin" stay separate.
type Offer struct {
	// Name is the suggested bare ingredient name (the first segment of the
	// FoodData Central description, lower-case). Several offers may share it.
	Name string `json:"name"`
	// FDCID and Description identify the food the suggestion came from.
	FDCID       int64  `json:"fdc_id"`
	Description string `json:"description"`
	// DensityGPerML is nil when the food has no plain volume portion.
	DensityGPerML *float64 `json:"density_g_per_ml"`
}

// PartialMatch is a food whose description starts with the name of an existing
// ingredient but is not that ingredient ("Milk, dry, nonfat" against "milk").
// Nothing is written for it. Adding Alias to the ingredient and re-running
// opts the food in.
type PartialMatch struct {
	// Ingredient is the name of the ingredient a leading part of the
	// description matched.
	Ingredient string `json:"ingredient"`
	// Alias is the normalized description to add as an alias to opt in.
	Alias       string `json:"alias"`
	FDCID       int64  `json:"fdc_id"`
	Description string `json:"description"`
	// DensityGPerML is nil when the food has no plain volume portion.
	DensityGPerML *float64 `json:"density_g_per_ml"`
}

// Report summarises one import. Every count is accumulated while the import
// runs.
type Report struct {
	// Foods is the number of non-branded foods read.
	Foods int
	// Matched is the number of distinct catalog ingredients that at least one
	// food matched exactly, or whose FDC id names a food with a density.
	Matched int
	// Filled is the number of ingredients that were updated.
	Filled int
	// Densities is the number of those updates that gave an ingredient a
	// density it lacked; the rest only linked an FDC id.
	Densities int
	// SkippedCurated is the number of matched ingredients left untouched
	// because every field the import could fill already held a value, or is
	// linked to a different food.
	SkippedCurated int
	// Unmatched is the number of foods that matched no ingredient at all.
	Unmatched int
	// Offers is one suggestion per unmatched food, ordered by name then FDC id.
	Offers []Offer
	// PartialMatches are foods matched only on a leading part of the
	// description, ordered by ingredient then FDC id. None was written.
	PartialMatches []PartialMatch
}

// candidate is what one food contributes to an ingredient.
type candidate struct {
	fdcID       int64
	description string
	density     *float64
}

// better reports whether c should be preferred over o for the same target: a
// food with a density beats one without, then the lowest FDC id wins, so the
// choice does not depend on the order of the file.
func (c candidate) better(o candidate) bool {
	if (c.density != nil) != (o.density != nil) {
		return c.density != nil
	}
	return c.fdcID < o.fdcID
}

// Import reads the FoodData Central CSV files in fsys and enriches cat. It
// stops at the first malformed record with an error naming the file and line.
// Each ingredient is updated independently, so a failure part-way leaves some
// ingredients filled and the rest untouched; re-running after fixing the cause
// completes the job and changes nothing already done. Each update is a
// read-then-write of one ingredient: only an edit landing between that read
// and write (the store offers no field-level fill) can be lost.
func Import(ctx context.Context, cat Catalog, fsys fs.FS) (Report, error) {
	return importFoods(ctx, cat, fsys, false)
}

// FillOverlay is Import for the ingredients of the household ctx carries,
// which only that household's scope can see (ADR-00018), such as the ones
// ingestion creates. It fills a missing density, by the ingredient's own FDC
// id or by an exact name, and touches only the household's own rows: central
// rows are Import's. It links no FDC id: the id is unique across every
// household, and a household's ingredient needs only the density.
func FillOverlay(ctx context.Context, cat Catalog, fsys fs.FS) (Report, error) {
	return importFoods(ctx, cat, fsys, true)
}

// importFoods is Import, or with overlay set FillOverlay.
func importFoods(ctx context.Context, cat Catalog, fsys fs.FS, overlay bool) (Report, error) {
	units, err := readMeasureUnits(fsys)
	if err != nil {
		return Report{}, err
	}
	densities, err := readDensities(fsys, units)
	if err != nil {
		return Report{}, err
	}

	var rep Report
	chosen := map[int64]candidate{}
	var partials []PartialMatch

	err = readCSV(fsys, foodFile, foodColumns, func(r row) error {
		if r.get("data_type") == brandedDataType {
			return nil
		}
		id, err := strconv.ParseInt(r.get("fdc_id"), 10, 64)
		if err != nil || id <= 0 {
			return r.errAt("fdc_id %q is not a positive integer", r.get("fdc_id"))
		}
		desc := r.get("description")
		if desc == "" {
			return r.errAt("food %d has no description", id)
		}
		rep.Foods++
		c := candidate{fdcID: id, description: desc, density: densities[id]}

		m, err := matchFood(ctx, cat, desc)
		if err != nil {
			return r.errAt("match food %d %q: %w", id, desc, err)
		}
		switch m.kind {
		case matchNone:
			rep.Unmatched++
			rep.Offers = append(rep.Offers, Offer{Name: suggestedName(desc), FDCID: id, Description: desc, DensityGPerML: c.density})
		case matchPartial:
			partials = append(partials, PartialMatch{
				Ingredient: m.ing.Name, Alias: normalizeText(desc),
				FDCID: id, Description: desc, DensityGPerML: c.density,
			})
		case matchExact:
			if overlay && m.ing.Central {
				return nil
			}
			if prev, seen := chosen[m.ing.ID]; !seen || c.better(prev) {
				chosen[m.ing.ID] = c
			}
		}
		return nil
	})
	if err != nil {
		return Report{}, err
	}

	// A linked ingredient takes its own food, whatever matched it by name:
	// fill leaves an ingredient alone when the candidate is a different food.
	all, err := cat.ListIngredients(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("list ingredients linked to a food: %w", err)
	}
	linkedTo := map[int64]int64{} // FDC id to the ingredient linked to it
	for _, in := range all {
		if in.USDAID == nil || (overlay && in.Central) {
			continue
		}
		linkedTo[*in.USDAID] = in.ID
		if d, ok := densities[*in.USDAID]; ok {
			chosen[in.ID] = candidate{fdcID: *in.USDAID, density: d}
		}
	}
	// A food already linked to one ingredient is not given to another by
	// name: an FDC id links one ingredient at most.
	for id, c := range chosen {
		if owner, ok := linkedTo[c.fdcID]; ok && owner != id && !overlay {
			delete(chosen, id)
		}
	}

	rep.Matched = len(chosen)
	ids := make([]int64, 0, len(chosen))
	for id := range chosen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		// Re-read just before writing: the scan above can run for a long time
		// and UpdateIngredient replaces the whole row, so filling a copy taken
		// at match time would revert any edit made since.
		current, err := cat.GetIngredient(ctx, id)
		if err != nil {
			return rep, fmt.Errorf("re-read ingredient %d before filling from FDC %d: %w", id, chosen[id].fdcID, err)
		}
		updated, changed := fill(current, chosen[id], !overlay)
		if !changed {
			rep.SkippedCurated++
			continue
		}
		if err := cat.UpdateIngredient(ctx, updated); err != nil {
			return rep, fmt.Errorf("fill ingredient %q from FDC %d: %w", updated.Name, chosen[id].fdcID, err)
		}
		rep.Filled++
		if current.DensityGPerML == nil && updated.DensityGPerML != nil {
			rep.Densities++
		}
	}

	slices.SortFunc(rep.Offers, func(a, b Offer) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.FDCID, b.FDCID))
	})
	slices.SortFunc(partials, func(a, b PartialMatch) int {
		return cmp.Or(strings.Compare(a.Ingredient, b.Ingredient), cmp.Compare(a.FDCID, b.FDCID))
	})
	rep.PartialMatches = partials

	slog.InfoContext(ctx, "usda import finished",
		"foods", rep.Foods, "matched", rep.Matched, "filled", rep.Filled, "densities", rep.Densities,
		"skipped_curated", rep.SkippedCurated, "unmatched", rep.Unmatched,
		"offers", len(rep.Offers), "partial_matches", len(rep.PartialMatches))
	return rep, nil
}

// fill returns in with its empty density, and with linkID its empty FDC id,
// set from c, and whether anything changed. Nothing else is touched. An
// ingredient already linked to a different food is left alone entirely, so its
// density never comes from a food it is not linked to.
func fill(in catalog.Ingredient, c candidate, linkID bool) (catalog.Ingredient, bool) {
	if in.USDAID != nil && *in.USDAID != c.fdcID {
		return in, false
	}
	changed := false
	if in.USDAID == nil && linkID {
		id := c.fdcID
		in.USDAID = &id
		changed = true
	}
	if in.DensityGPerML == nil && c.density != nil {
		d := *c.density
		in.DensityGPerML = &d
		changed = true
	}
	return in, changed
}

type matchKind int

const (
	matchNone matchKind = iota
	matchExact
	matchPartial
)

type foodMatch struct {
	ing  catalog.Ingredient
	kind matchKind
}

// matchFood looks for an ingredient named by a FoodData Central description.
// The whole description must equal an ingredient name or alias to be exact.
// Failing that, shorter leading runs of segments are tried only to report a
// partial match, which the caller never writes.
func matchFood(ctx context.Context, cat Catalog, desc string) (foodMatch, error) {
	ing, ok, err := cat.MatchIngredient(ctx, desc)
	if err != nil {
		return foodMatch{}, err
	}
	if ok {
		return foodMatch{ing: ing, kind: matchExact}, nil
	}
	segs := segments(desc)
	for n := len(segs) - 1; n >= 1; n-- {
		ing, ok, err := cat.MatchIngredient(ctx, strings.Join(segs[:n], " "))
		if err != nil {
			return foodMatch{}, err
		}
		if ok {
			return foodMatch{ing: ing, kind: matchPartial}, nil
		}
	}
	return foodMatch{}, nil
}

func suggestedName(desc string) string {
	segs := segments(desc)
	if len(segs) == 0 {
		return normalizeText(desc)
	}
	return segs[0]
}

func segments(desc string) []string {
	var out []string
	for _, s := range strings.Split(desc, ",") {
		if s = normalizeText(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// readMeasureUnits returns measure_unit id to unit name. The "id" and "name"
// columns are the header of measure_unit.csv in the SR Legacy release the
// shipped extract was made from (extract/RELEASE).
func readMeasureUnits(fsys fs.FS) (map[string]string, error) {
	units := map[string]string{}
	err := readCSV(fsys, measureUnitFile, measureUnitColumns, func(r row) error {
		units[r.get("id")] = r.get("name")
		return nil
	})
	return units, err
}

// readDensities returns, per FDC id, the density from the food's plain volume
// portion of the largest volume: SR Legacy weighs portions to the whole gram,
// so a teaspoon's weight is far coarser than a cup's (Ketchup's tablespoon
// gives 272 g a cup, its cup 240 g). Equal volumes go to the lower seq_num
// (blank last), then to the earlier row. Portions without an amount or gram
// weight, and portions that are not a plain volume, give no density and are
// skipped; an unparsable number is an error.
func readDensities(fsys fs.FS, units map[string]string) (map[int64]*float64, error) {
	best := map[int64]densityOf{}
	err := readCSV(fsys, foodPortionFile, foodPortionColumns, func(r row) error {
		p, ok, err := portionDensity(r, units)
		if err != nil || !ok {
			return err
		}
		if prev, seen := best[p.fdcID]; !seen || p.ml > prev.ml || (p.ml == prev.ml && p.seq < prev.seq) {
			best[p.fdcID] = p
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]*float64, len(best))
	for id, p := range best {
		d := p.density
		out[id] = &d
	}
	return out, nil
}
