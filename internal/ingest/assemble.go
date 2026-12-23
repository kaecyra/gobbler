package ingest

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kaecyra/gobbler/internal/catalog"
	"github.com/kaecyra/gobbler/internal/ingest/extract"
	"github.com/kaecyra/gobbler/internal/parse"
	"github.com/kaecyra/gobbler/internal/quantity"
	"github.com/kaecyra/gobbler/internal/recipe"
)

// Issues the assembler reports on Draft.Issues, alongside the codes extract
// and parse report. Like theirs they are data about a less certain draft.
const (
	// IssueUnreadableYield: a yield was stated but could not be read.
	IssueUnreadableYield = parse.IssueUnreadableYield
	// IssueNoName: the source gave no recipe name.
	IssueNoName = "no_name"
	// IssueNoIngredients: no ingredient lines were found.
	IssueNoIngredients = "no_ingredients"
	// IssueNoSteps: no steps were found.
	IssueNoSteps = "no_steps"
)

// Confidences and penalties. Each penalty is subtracted from 1.
const (
	// textTitleConfidence is the confidence in a title taken from the first
	// lines of pasted text, which is a guess from layout.
	textTitleConfidence = 0.8
	// textNotesConfidence is the confidence in a description made from the
	// text that is neither ingredients nor steps.
	textNotesConfidence = 0.5
	// splitTitleConfidence is the confidence in a step title read off the front
	// of a step's text (splitLead), below the default threshold so the review
	// screen marks the step to check.
	splitTitleConfidence = 0.6

	penaltyNoName        = 0.3
	penaltyNoIngredients = 0.5
	penaltyNoSteps       = 0.3
)

var caloriesRE = regexp.MustCompile(`^\s*(\d+)`)

// assemble reads an extraction result into a scored Draft.
func (p *Pipeline) assemble(ctx context.Context, src Source, res extract.Result) (Draft, error) {
	rs := newResolver(ctx, p.deps.Catalog)
	d := Draft{
		ParserVersion: ParserVersion,
		Source:        src,
		Method:        res.Method,
		Threshold:     p.cfg.ConfidenceThreshold,
		Issues:        append([]string(nil), res.Issues...),
	}
	a := &assembler{rs: rs, d: &d}

	var structure float64
	switch {
	case res.Recipe != nil:
		a.fromRaw(*res.Recipe)
		structure = a.requiredStructure()
	case res.Method == extract.MethodText:
		sec, err := parse.SplitSections(res.Text)
		if err != nil {
			return Draft{}, fmt.Errorf("split recipe text: %w", err)
		}
		a.fromSections(sec)
		structure = sec.Confidence
	default:
		structure = a.requiredStructure()
	}
	inferGraph(d.Components)
	set := newEquipmentSet()
	if res.Recipe != nil {
		for _, t := range res.Recipe.Tools {
			a.named(set, t, false)
		}
	}
	a.scanEquipment(set)
	d.Equipment = set.items
	if rs.err != nil {
		return Draft{}, fmt.Errorf("read catalog while drafting: %w", rs.err)
	}

	flagged := src.CheckText != "" && applyNumberCheck(&d, src.CheckText, p.cfg.ConfidenceThreshold)
	d.Proposed = ProposedFor(d.Components, nil)
	d.score(structure)
	if flagged {
		// A flagged number is a gap whatever the average says (ADR-00053).
		d.BelowThreshold = true
	}
	return d, nil
}

type assembler struct {
	rs *resolver
	d  *Draft
}

func (a *assembler) fromRaw(raw extract.Raw) {
	d := a.d
	d.Name = stated(raw.Name, 1)
	d.Author = stated(raw.Author, 1)
	d.Description = stated(cleanDescription(raw.Description), 1)
	a.yield(raw.Yield)
	d.Calories = calories(raw.Calories)
	d.Prep = duration(raw.PrepDuration)
	d.Cook = duration(raw.CookDuration)
	d.Total = duration(raw.TotalDuration)
	d.VideoID = raw.VideoID
	d.ImageURLs = raw.ImageURLs
	d.MealType = mealTypeFor(raw.Categories)
	d.Cuisine = cuisineFor(raw.Cuisines)
	d.AuthorNotes = authorNotes(raw.Notes)

	// A raw recipe lists ingredients once: in the groups a recipe plugin
	// printed when extract found them, else in the first, unnamed component.
	// Steps that name a section get a component of their own, in source order,
	// or join the ingredient group of the same name.
	comps := []Component{{}}
	byName := map[string]int{}
	if len(raw.IngredientGroups) > 0 {
		comps = comps[:0]
		for _, g := range raw.IngredientGroups {
			name := strings.TrimSpace(g.Name)
			i, ok := byName[strings.ToLower(name)]
			if !ok {
				comps = append(comps, Component{Name: name})
				i = len(comps) - 1
				if name != "" {
					byName[strings.ToLower(name)] = i
				}
			}
			for _, text := range g.Lines {
				if l, ok := a.line(text); ok {
					comps[i].Lines = append(comps[i].Lines, l)
				}
			}
		}
	} else {
		for _, text := range raw.Ingredients {
			if l, ok := a.line(text); ok {
				comps[0].Lines = append(comps[0].Lines, l)
			}
		}
	}
	for _, s := range raw.Instructions {
		text := strings.TrimSpace(s.Text)
		if text == "" {
			continue
		}
		i := 0
		if name := strings.TrimSpace(s.Section); name != "" {
			var ok bool
			if i, ok = byName[strings.ToLower(name)]; !ok {
				comps = append(comps, Component{Name: name})
				i = len(comps) - 1
				byName[strings.ToLower(name)] = i
			}
		}
		title := strings.TrimSpace(s.Title)
		for _, piece := range splitNumberedSteps(text) {
			comps[i].Steps = append(comps[i].Steps, sourceStep(title, piece, 1))
			title = "" // the title names the first piece only
		}
	}
	if len(comps) > 1 && len(comps[0].Lines) == 0 && len(comps[0].Steps) == 0 {
		comps = comps[1:]
	}
	if len(comps[0].Lines) > 0 || len(comps[0].Steps) > 0 || len(comps) > 1 {
		d.Components = comps
	}
}

func (a *assembler) fromSections(sec parse.Sections) {
	d := a.d
	d.Issues = append(d.Issues, sec.Issues...)
	d.Name = stated(sec.Title, textTitleConfidence)
	d.Description = stated(strings.Join(sec.Notes, "\n"), textNotesConfidence)
	if m := sec.Meta; m != nil {
		// Labelled lines are as certain as structured data's fields: the
		// label names the field. Unreadable ones never reach Meta; the
		// split reported them in sec.Issues.
		d.Prep, d.Cook, d.Total = duration(m.Prep), duration(m.Cook), duration(m.Total)
		a.yield([]string{m.Yield})
		if m.Calories > 0 {
			d.Calories = Field[int]{Value: m.Calories, Confidence: 1}
		}
	}
	for _, sc := range sec.Components {
		c := Component{Name: sc.Name}
		for _, raw := range sc.Ingredients {
			if l, ok := a.line(raw); ok {
				c.Lines = append(c.Lines, l)
			}
		}
		for _, s := range sc.Steps {
			if text := strings.TrimSpace(s); text != "" {
				// A heading-less split guesses which text is a step.
				for _, piece := range splitNumberedSteps(text) {
					c.Steps = append(c.Steps, sourceStep("", piece, sec.Confidence))
				}
			}
		}
		d.Components = append(d.Components, c)
	}
}

// requiredStructure scores a draft by whether its required fields are present:
// a name, ingredient lines and steps. It records an issue for each missing one.
func (a *assembler) requiredStructure() float64 {
	d := a.d
	var lines, steps int
	for _, c := range d.Components {
		lines += len(c.Lines)
		steps += len(c.Steps)
	}
	s := 1.0
	if d.Name.Value == "" {
		s -= penaltyNoName
		d.Issues = append(d.Issues, IssueNoName)
	}
	if lines == 0 {
		s -= penaltyNoIngredients
		d.Issues = append(d.Issues, IssueNoIngredients)
	}
	if steps == 0 {
		s -= penaltyNoSteps
		d.Issues = append(d.Issues, IssueNoSteps)
	}
	return s
}

// line parses one ingredient line. A blank line is skipped, not reported.
func (a *assembler) line(raw string) (Line, bool) {
	if strings.TrimSpace(raw) == "" {
		return Line{}, false
	}
	r := parse.IngredientLine(raw, a.rs, a.rs)
	l := Line{
		Raw:        r.Raw,
		Name:       r.Name,
		Amount:     r.Amount,
		ToTaste:    r.ToTaste,
		Optional:   r.Optional,
		Confidence: r.Confidence,
		Issues:     r.Issues,
	}
	if r.Matched {
		l.Ingredient = recipe.IngredientID(r.Match.ID)
	}
	for _, q := range r.Qualifiers {
		kind := recipe.QualifierKind(q.Kind)
		if !kind.Valid() {
			kind = recipe.QualNote
		}
		l.Qualifiers = append(l.Qualifiers, recipe.Qualifier{Kind: kind, Text: q.Text})
	}
	return l, true
}

// ProposedFor lists what confirming comps would add to the catalog: the
// names of lines matched to no catalog ingredient, normalised, once each, in
// reading order. The assembler calls it with no prior list; the review screen
// calls it again after edits, passing the draft's earlier list so a name
// already proposed keeps its aisle.
func ProposedFor(comps []Component, prior []ProposedIngredient) []ProposedIngredient {
	aisle := make(map[string]string, len(prior))
	for _, p := range prior {
		aisle[p.Name] = p.Aisle
	}
	var out []ProposedIngredient
	seen := map[string]bool{}
	for _, c := range comps {
		for _, l := range c.Lines {
			name := normalizeName(l.Name)
			if l.Ingredient != 0 || name == "" || seen[name] {
				continue
			}
			seen[name] = true
			a, ok := aisle[name]
			if !ok {
				a = proposedAisle
			}
			out = append(out, ProposedIngredient{Name: name, Aisle: a})
		}
	}
	return out
}

// normalizeName is the catalog's stored form of a name: trimmed, lower-case,
// single spaces.
func normalizeName(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// proposedAisle files a proposed ingredient until it is reviewed. It is the
// shopping list's own name for "no aisle" (see the test that pins them).
const proposedAisle = catalog.Uncategorised

func stated(s string, confidence float64) Field[string] {
	s = strings.TrimSpace(s)
	if s == "" {
		return Field[string]{}
	}
	return Field[string]{Value: s, Confidence: confidence}
}

// duration reads a time field that extract has already parsed. A field that
// was stated but not read stays absent; extract reports it as an issue.
func duration(d time.Duration) Field[time.Duration] {
	if d <= 0 {
		return Field[time.Duration]{}
	}
	return Field[time.Duration]{Value: d, Confidence: 1}
}

// step builds a step, reading its duration from the text: the sum of every
// duration written in it, taking the upper bound of a range.
func step(title, text string, confidence float64) Step {
	var total time.Duration
	for _, f := range parse.FindDurations(text) {
		total += f.Max
	}
	return Step{Text: text, Duration: total, Confidence: confidence, Kind: stageKindOf(title, text), Title: title}
}

// enumeratorPattern matches the number a source writes into a step: an
// optional "Step", the number, and its punctuation ("1.", "1)", "(1)", "1:",
// "1 -", "Step 1:"; a space may come before the punctuation, "1 . Mix"). It is
// the one definition of an enumerator: stepNumberRE reads it at the start of a
// step, enumeratorRE finds it inside one. The section parser (internal/parse)
// keeps the number on a pasted step's text, so this is the only place a source
// number is recognised and removed.
const enumeratorPattern = `(?i:step)\s*\d+\s*[.:)\-\x{2013}\x{2014}]?|\(\d+\)|\d+\s*[.):]|\d+\s+[-\x{2013}\x{2014}]`

// stepNumberRE is an enumerator opening a step, with the whitespace after it.
// The whitespace is required, so a leading quantity ("1.5 cups", "350°F",
// "1/2 the dough") and a bare time ("10 minutes") never match.
var stepNumberRE = regexp.MustCompile(`^(?:` + enumeratorPattern + `)\s+`)

// enumeratorRE finds an enumerator inside a step: at its start or right after
// the end of a sentence, with or without a space ("baking dish.4. Lightly"),
// never after a bare word ("divide into 2. Shape"). Group 1 is the enumerator.
var enumeratorRE = regexp.MustCompile(`(?:^|[.!?)]\s*)((?:` + enumeratorPattern + `))\s+`)

// trailingEnumeratorRE finds an enumerator left at the end of a step with
// nothing after it ("Mix. 2."), after the end of a sentence.
// Group 1 is the enumerator.
var trailingEnumeratorRE = regexp.MustCompile(`[.!?)]\s*(` + enumeratorPattern + `)\s*$`)

var enumeratorNumberRE = regexp.MustCompile(`\d+`)

// enumeratorValue reads the number out of an enumerator ("Step 3:" gives 3).
func enumeratorValue(enum string) (int, bool) {
	n, err := strconv.Atoi(enumeratorNumberRE.FindString(enum))
	return n, err == nil
}

// stripStepNumber removes the source's own step number from the start of a
// step. gobbler numbers steps itself, in an order that can differ from the
// source's. Text that would be left empty, or a dash form that leads into a
// range ("1 - 2 minutes"), is returned unchanged.
func stripStepNumber(text string) string {
	loc := stepNumberRE.FindStringIndex(text)
	if loc == nil {
		return text
	}
	rest := strings.TrimSpace(text[loc[1]:])
	if rest == "" {
		return text
	}
	if leadsIntoRange(text[:loc[1]], rest) {
		return text
	}
	// A run cut off after its last number ("1. Mix. 2.") loses that number,
	// but only when it is the next one in the run: "1. Bake. 350." keeps 350.
	if t := trailingEnumeratorRE.FindStringSubmatchIndex(rest); t != nil {
		own, ok := enumeratorValue(text[:loc[1]])
		trail, tok := enumeratorValue(rest[t[2]:t[3]])
		if ok && tok && trail == own+1 {
			rest = strings.TrimSpace(rest[:t[0]+1])
		}
	}
	return rest
}

// leadsIntoRange reports whether a matched enumerator is really a dash
// between two numbers ("1 - 2 minutes").
func leadsIntoRange(match, rest string) bool {
	return strings.ContainsAny(match, "-\u2013\u2014") && rest[0] >= '0' && rest[0] <= '9'
}

// splitNumberedSteps splits a source step that holds several numbered steps
// ("1. Mix. 2. Bake.") at each enumerator (#492). Only a run counting up by
// one from 1 at the start of the text counts, with at least two in it, so a
// mid-sentence "bake 2. Then", a lone "1.", a quantity ("1.5 cups") and a
// descending or gapped run never split. Anything else returns text whole.
// The numbers stay; stripStepNumber removes them from each piece.
func splitNumberedSteps(text string) []string {
	var starts []int
	next := 1
	for _, m := range enumeratorRE.FindAllStringSubmatchIndex(text, -1) {
		enum, rest := text[m[2]:m[3]], strings.TrimSpace(text[m[1]:])
		if rest == "" || leadsIntoRange(text[m[2]:m[1]], rest) {
			continue
		}
		if len(starts) == 0 && m[2] != 0 {
			return []string{text}
		}
		if n, ok := enumeratorValue(enum); !ok || n != next {
			break
		}
		starts = append(starts, m[2])
		next++
	}
	if len(starts) < 2 {
		return []string{text}
	}
	out := make([]string, 0, len(starts))
	for i, s := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		out = append(out, strings.TrimSpace(text[s:end]))
	}
	return out
}

// sourceStep builds a step the source stated. When the source gave no title
// and the text opens with a short lead sentence, the lead becomes the title,
// the rest the instruction, and the step is flagged low confidence
// (splitLead). The duration and stage kind are read from the whole text, as
// they were before the split, so no split can drop a time or the kind a lead
// like "Bake." named; a lead that opens with "serve" is the kind serve either
// way (stageKindOf).
func sourceStep(title, text string, confidence float64) Step {
	text = stripStepNumber(text)
	if title == "" {
		if lead, rest, ok := splitLead(text); ok {
			st := step(lead, text, min(confidence, splitTitleConfidence))
			st.Text = rest
			return st
		}
	}
	return step(title, text, confidence)
}

func calories(s string) Field[int] {
	m := caloriesRE.FindStringSubmatch(s)
	if m == nil {
		return Field[int]{}
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return Field[int]{}
	}
	return Field[int]{Value: n, Confidence: 1}
}

// yield reads the yield texts that start with a quantity. "4" gives servings 4
// and no yield, since a bare number names no unit, and reading goes on to the
// next text: WPRM states ["1", "1 loaf"], which gives servings 1 and a yield
// of one loaf. The first text with a unit ends the reading. "4 servings" gives
// servings 4 and a yield of 4 servings, unless a bare number already gave the
// servings, since a "Makes 4 servings" yield beside "Serves 4" would say the
// same thing twice; "1 loaf" gives a yield of one loaf.
func (a *assembler) yield(texts []string) {
	var stated bool
	for _, t := range texts {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		stated = true
		qty, unit, ok := parse.LeadingQuantity(t)
		if !ok {
			continue
		}
		if unit == "" {
			if a.d.Servings.Confidence == 0 {
				a.d.Servings = Field[quantity.Quantity]{Value: qty, Confidence: 1}
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(unit), "serving") {
			if a.d.Servings.Confidence > 0 {
				return
			}
			a.d.Servings = Field[quantity.Quantity]{Value: qty, Confidence: 1}
			unit = "servings"
		}
		a.d.Yield = Field[recipe.Yield]{Value: recipe.Yield{Qty: qty, Unit: unit}, Confidence: 1}
		return
	}
	if stated && a.d.Servings.Confidence == 0 {
		a.d.Issues = append(a.d.Issues, IssueUnreadableYield)
	}
}

// mealTypeByCategory maps a lower-case recipeCategory value to the one meal
// type it names. Values that fit none or several ("lunch", "appetizer") are
// left out on purpose: an empty meal type is unknown, a wrong one files the
// recipe under the wrong heading.
var mealTypeByCategory = map[string]recipe.MealType{
	"breakfast": recipe.MealBreakfast, "brunch": recipe.MealBreakfast,
	"dessert": recipe.MealDessert, "desserts": recipe.MealDessert,
	"main": recipe.MealMain, "main course": recipe.MealMain, "main dish": recipe.MealMain,
	"mains": recipe.MealMain, "dinner": recipe.MealMain, "entree": recipe.MealMain, "entrée": recipe.MealMain,
	"side": recipe.MealSide, "side dish": recipe.MealSide, "side dishes": recipe.MealSide, "sides": recipe.MealSide,
	"snack": recipe.MealSnack, "snacks": recipe.MealSnack,
	"drink": recipe.MealDrink, "drinks": recipe.MealDrink, "beverage": recipe.MealDrink, "beverages": recipe.MealDrink,
	"bread": recipe.MealBaked, "breads": recipe.MealBaked, "baking": recipe.MealBaked, "baked goods": recipe.MealBaked,
}

// mealTypeFor reads schema.org recipeCategory values (each may list several,
// comma separated) as a meal type. It returns one only when every category it
// knows names the same meal type; categories it does not know are ignored, and
// categories that disagree give "" (ADR-00006: the user decides).
func mealTypeFor(categories []string) recipe.MealType {
	var found recipe.MealType
	for _, c := range categories {
		for _, part := range strings.Split(c, ",") {
			m, ok := mealTypeByCategory[normalizeName(part)]
			switch {
			case !ok:
			case found == "":
				found = m
			case found != m:
				return ""
			}
		}
	}
	return found
}

// cuisineSynonyms maps a normalised recipeCuisine value to the cuisine it
// names when it is not the cuisine's own name. It is small on purpose: a value
// that fits no single cuisine ("european") is left out, because an empty
// cuisine is unknown and a guessed one is wrong (ADR-00025).
var cuisineSynonyms = map[string]recipe.Cuisine{
	"japanese food": recipe.CuisineJapanese, "japan": recipe.CuisineJapanese,
	"mexican food": recipe.CuisineMexican, "tex mex": recipe.CuisineMexican, "tex-mex": recipe.CuisineMexican,
	"italian food": recipe.CuisineItalian, "italy": recipe.CuisineItalian,
	"chinese food": recipe.CuisineChinese, "china": recipe.CuisineChinese,
	"thai food": recipe.CuisineThai, "thailand": recipe.CuisineThai,
	"indian food": recipe.CuisineIndian, "india": recipe.CuisineIndian,
	"korean food": recipe.CuisineKorean, "korea": recipe.CuisineKorean,
	"french food": recipe.CuisineFrench, "france": recipe.CuisineFrench,
	"greek food": recipe.CuisineGreek, "greece": recipe.CuisineGreek,
	"spain": recipe.CuisineSpanish, "german food": recipe.CuisineGerman, "germany": recipe.CuisineGerman,
	"vietnam": recipe.CuisineVietnamese, "british food": recipe.CuisineBritish, "english": recipe.CuisineBritish,
	"american food": recipe.CuisineAmerican, "southern": recipe.CuisineAmerican, "usa": recipe.CuisineAmerican,
	"middle-eastern": recipe.CuisineMiddleEastern, "middle east": recipe.CuisineMiddleEastern,
	"caribbean food": recipe.CuisineCaribbean, "jamaican": recipe.CuisineCaribbean,
	"barbecue": recipe.CuisineBBQ, "barbeque": recipe.CuisineBBQ, "bar-b-q": recipe.CuisineBBQ,
}

// cuisineBeats reports whether k replaces held, the cuisine read so far from
// a source's values. Otherwise the first match stands. Asian yields to any
// other cuisine except Other, which is not a specific one, so "Asian, Chinese"
// and "Chinese, Asian" both read as Chinese. American yields only to BBQ, so
// "American, BBQ" reads as BBQ but "American, Italian" stays American.
func cuisineBeats(k, held recipe.Cuisine) bool {
	switch held {
	case recipe.CuisineAsian:
		return k != recipe.CuisineOther
	case recipe.CuisineAmerican:
		return k == recipe.CuisineBBQ
	}
	return false
}

// cuisineFor reads schema.org recipeCuisine values (each may list several,
// comma separated) as a cuisine: a value that is a cuisine's name, compared
// case-insensitively, or a synonym of one. The first match stands unless a
// later one beats it (cuisineBeats). Values that match nothing are skipped,
// and when none matches the cuisine is empty, not an error.
func cuisineFor(cuisines []string) recipe.Cuisine {
	var held recipe.Cuisine
	for _, c := range cuisines {
		for _, part := range strings.Split(c, ",") {
			k := cuisineNamed(normalizeName(part))
			if k != "" && (held == "" || cuisineBeats(k, held)) {
				held = k
			}
		}
	}
	return held
}

// cuisineNamed is the cuisine a normalised value names, by label or synonym,
// or empty.
func cuisineNamed(name string) recipe.Cuisine {
	for _, k := range recipe.Cuisines() {
		if normalizeName(k.Label()) == name {
			return k
		}
	}
	return cuisineSynonyms[name]
}
