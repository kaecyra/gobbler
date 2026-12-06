package recipeview

import (
	"context"
	"fmt"
	"strings"

	apirecipes "github.com/kaecyra/gobbler/internal/api/recipes"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
	"github.com/kaecyra/gobbler/internal/recipe/display"
	"github.com/kaecyra/gobbler/internal/web/layout"
	"github.com/kaecyra/gobbler/internal/web/ribbon"
)

// hintTime is shown on cook and special times of a scaled view (ADR-00005):
// times are not scaled, so the page says they may need attention.
const hintTime = "time may change"

// hintLargerPan is shown on sized equipment of a view scaled up (ADR-00005,
// ADR-00019 as amended): equipment is not scaled, so the page says the pan may not hold
// the new amount.
const hintLargerPan = "may need a larger pan"

// equipmentHint is the hint beside one equipment line: the larger-pan hint on
// sized catalog equipment of a view scaled up, and nothing otherwise. A view
// scaled down needs a smaller pan at most, never a larger one.
func equipmentHint(scaledUp, sized bool) string {
	if scaledUp && sized {
		return hintLargerPan
	}
	return ""
}

// view is everything the template shows, already formatted. All quantity
// arithmetic happened in package quantity before it was built.
type view struct {
	ID          int64
	Name        string
	Description string
	// Picture is the address of the recipe's picture, empty for none, which
	// shows the placeholder band (ADR-00039).
	Picture string
	// Meta is the line under the title; history shows the same for a revision.
	Meta layout.RecipeMeta
	// VideoID is the recipe's YouTube video, empty for none. HasThumbnail says
	// whether a preview image is stored for it; without one the page shows a
	// plain placeholder (ADR-00021).
	VideoID      string
	HasThumbnail bool
	Tags         []string
	// Ribbon is the time ribbon under "Ready in about..."; Empty when no step
	// has a duration.
	Ribbon ribbon.Ribbon
	// Tips are the pinned notes, shown above the steps.
	Tips     []string
	Servings string
	Yield    string

	// Times lists prep, cook and the special times that are set, in that
	// order; Total is the derived total.
	Times []timeRow
	Total string
	// TotalNote says where a derived total came from, so the page shows which
	// rule produced it (ADR-00004).
	TotalNote string

	// Notice is an input problem shown in place of a bare error page, for
	// requests made by htmx.
	Notice string

	Scaled     bool
	Multiplier string
	Opts       display.Options

	Components []componentView
	Equipment  []equipmentView
	// Notes are the recipe author's notes, which end the step chain
	// (ADR-00041).
	Notes []noteView

	// Origin is the recipe and version this one was cloned from; nil when it
	// is not a clone or the original is gone.
	Origin *originView

	// Shared says who sent the recipe to this household; nil when it did not
	// arrive by a share (ADR-00060).
	Shared *sharedView

	// Share shows the Share button and its empty dialog, whose body the button
	// fetches when pressed (ADR-00060); false when share links are not wired.
	Share bool

	// Public is set on the page of a share link, shown to someone who may not
	// belong to the household (ADR-00060); nil on the household's own page. On
	// it ID is not the recipe's, which a visitor has no use for.
	Public *publicView

	// Proposal is the recipe's pending proposed edit, marked on the page; nil
	// when it has none (ADR-00035).
	Proposal *proposalView

	// CanReimport says the recipe has a source URL to fetch again, which shows
	// the "Re-import from source" button; Reimport is its pending re-import,
	// announced in a banner (ADR-00042).
	CanReimport bool
	Reimport    *reimportView
}

type originView struct {
	RecipeID int64
	Version  int64
}

// sharedView is the line on the page for a shared recipe: who sent it, from
// which household, and the date.
type sharedView struct {
	Name      string
	Household string
	Date      string
}

// text is "Shared by {name}, {household}, {date}". The sender's name falls back
// to the household's name when they set none (ADR-00060), and then the
// household is not said twice.
func (s sharedView) text() string {
	if s.Name == s.Household {
		return "Shared by " + s.Name + ", " + s.Date
	}
	return "Shared by " + s.Name + ", " + s.Household + ", " + s.Date
}

type timeRow struct {
	Label string
	Text  string
	Hint  string
}

type componentView struct {
	Name  string
	Lines []display.Line
	Steps []layout.RecipeStepView
	// FirstStep is the number of the component's first step, counted across
	// components in reading order.
	FirstStep int
}

// noteView is one author note as the step chain shows it. Lead is the bold
// title with its colon, empty when the note has none.
type noteView struct {
	Lead string
	Text string
}

// notesComponent is the part whose list of steps the author notes follow, so
// the chain runs on from its last step: the last part that shows steps. It is
// -1 when no part does, and the notes then make a list of their own.
func (v view) notesComponent() int {
	last := -1
	for ci, c := range v.Components {
		if len(c.Steps) > 0 || v.Proposal.comp(ci).hasStepAdds() {
			last = ci
		}
	}
	return last
}

type equipmentView struct {
	// Text is the line as written ("2 baking sheet"); Name is the catalog name
	// alone, which picks the chip's icon (ADR-00024).
	Text string
	Name string
	Hint string
}

// buildView resolves catalog references and applies opts to every line.
func buildView(ctx context.Context, cat Catalog, id int64, r recipe.Recipe, o display.Options) (view, error) {
	v := view{
		ID: id, Name: r.Name, Description: r.Description, Meta: layout.NewRecipeMeta(r),
		VideoID: r.VideoID, Tags: r.Tags,
		Scaled: o.Scaled(), Multiplier: o.Mult.String(), Opts: o,
	}
	if f := r.SharedFrom; f != nil {
		v.Shared = &sharedView{Name: f.Name, Household: f.Household, Date: f.At.UTC().Format("2006-01-02")}
	}
	var steps []recipe.Step
	for _, ref := range r.LinearOrder() {
		steps = append(steps, r.Components[ref.ComponentIndex].Steps[ref.Position-1])
	}
	v.Ribbon = ribbon.Build(steps)
	var err error
	if v.Servings, err = display.ScaleQty(r.Servings, o); err != nil {
		return view{}, fmt.Errorf("servings: %w", err)
	}
	yq, err := display.ScaleQty(r.Yield.Qty, o)
	if err != nil {
		return view{}, fmt.Errorf("yield: %w", err)
	}
	v.Yield = strings.TrimSpace(yq + " " + r.Yield.Unit)
	times, err := display.BuildTimes(r)
	if err != nil {
		return view{}, err
	}
	for _, t := range times.Rows {
		row := timeRow{Label: t.Label, Text: t.Text}
		if t.Scales && v.Scaled {
			row.Hint = hintTime
		}
		v.Times = append(v.Times, row)
	}
	v.Total, v.TotalNote = times.Total, times.TotalNote

	number := display.StepNumbers(r)
	guidance, err := display.BuildMeanwhile(r, number)
	if err != nil {
		return view{}, err
	}

	during := duringSteps(r, number, guidance)

	lines := display.NewLineBuilder(cat, o)
	for _, c := range r.Components {
		cv := componentView{Name: c.Name}
		if len(c.Steps) > 0 {
			cv.FirstStep = number[c.Steps[0].ID]
		}
		for _, l := range c.Lines {
			lv, err := lines.Build(ctx, l)
			if err != nil {
				return view{}, err
			}
			cv.Lines = append(cv.Lines, lv)
		}
		for _, s := range c.Steps {
			sv := layout.NewRecipeStepView(s, number, guidance[s.ID])
			sv.During = during[s.ID]
			cv.Steps = append(cv.Steps, sv)
		}
		v.Components = append(v.Components, cv)
	}

	for _, n := range r.AuthorNotes {
		v.Notes = append(v.Notes, noteView{Lead: n.Lead(), Text: n.Text})
	}

	for _, link := range r.Equipment {
		eq, err := display.ResolveEquipment(ctx, cat, link)
		if err != nil {
			return view{}, err
		}
		v.Equipment = append(v.Equipment, equipmentView{Text: eq.Text, Name: eq.Name, Hint: equipmentHint(o.Mult.Cmp(quantity.Int(1)) > 0, eq.Sized)})
	}
	return v, nil
}

// duringSteps inverts the meanwhile guidance: for each step offered while a
// passive step waits, the numbers of those passive steps, ascending. It reads
// the guidance already derived, so the tag and the callout cannot disagree.
func duringSteps(r recipe.Recipe, number map[recipe.StepID]int, guidance map[recipe.StepID][]display.MeanwhileItem) map[recipe.StepID][]int {
	byNumber := map[int]recipe.StepID{}
	for id, n := range number {
		byNumber[n] = id
	}
	out := map[recipe.StepID][]int{}
	for _, ref := range r.LinearOrder() { // reading order keeps the passive numbers ascending
		for _, it := range guidance[ref.ID] {
			id := byNumber[it.Number]
			out[id] = append(out[id], number[ref.ID])
		}
	}
	return out
}

// withJournal adds what the journal contributes to the page: the pinned notes
// as tips, and how many times the recipe was made.
func (v *view) withJournal(notes []apirecipes.Note, made []apirecipes.MadeIt) {
	for _, n := range notes {
		if n.Pinned {
			v.Tips = append(v.Tips, n.Body)
		}
	}
	v.Meta.Made = len(made)
}

// readyIn is the time the eyebrow above the ribbon states: the derived total
// and nothing else. The ribbon's own sum of timed steps is not a total: it
// skips untimed steps and counts parallel ones twice, and ADR-00004 allows only
// the three total rules, of which TotalNote says which applied.
func (v view) readyIn() string { return v.Total }

// hasLines reports whether any component has an ingredient line, so a recipe
// of steps alone shows no empty Ingredients heading.
func (v view) hasLines() bool {
	for ci, c := range v.Components {
		if len(c.Lines) > 0 || v.Proposal.comp(ci).hasLineAdds() {
			return true
		}
	}
	if v.Proposal.marked() {
		for _, p := range v.Proposal.NewParts {
			if len(p.Lines) > 0 {
				return true
			}
		}
	}
	return false
}
