package usda

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ReleaseFile is the file beside an extract that names the FoodData Central
// release it was reduced from (ADR-00061 obligation 6).
const ReleaseFile = "RELEASE"

// SourceURL is the page the FoodData Central downloads are published on.
const SourceURL = "https://fdc.nal.usda.gov/download-datasets"

// The columns an extract keeps: exactly the ones Import reads, so the extract
// carries nothing the task does not use. readCSV ignores extra columns and
// needs only these.
var (
	foodColumns        = []string{"fdc_id", "data_type", "description"}
	foodPortionColumns = []string{"fdc_id", "seq_num", "amount", "measure_unit_id", "portion_description", "modifier", "gram_weight"}
	measureUnitColumns = []string{"id", "name"}
)

// Release names the FoodData Central download an extract was reduced from.
type Release struct {
	// Name is the release's name, the download's directory name, such as
	// "FoodData_Central_sr_legacy_food_csv_2018-04".
	Name string
	// SHA256 is the hex digest of the downloaded archive; empty when the
	// generator was not given the archive.
	SHA256 string
}

// ExtractFiles reduces a full FoodData Central CSV download in src to the rows
// Import needs to compute densities, and returns the extract's files by name:
// food.csv, food_portion.csv, measure_unit.csv and RELEASE.
//
// A food is kept when it is not branded and at least one of its portions is a
// plain volume that gives a density (portionUnit and densityGPerML, the same
// tests Import applies). Only those portions are kept, with the measure units
// they reference, and only the columns Import reads. Import over the extract
// therefore computes the same density for every kept food as over the full
// download, and matches the same foods to the same ingredients wherever a
// density is at stake.
//
// The output is a function of the input alone: rows sorted by id (portions by
// FDC id, keeping their order within a food, which breaks seq_num ties in
// Import), fields written exactly as read, so the same release always gives
// the same bytes.
func ExtractFiles(src fs.FS, rel Release) (map[string][]byte, error) {
	if strings.TrimSpace(rel.Name) == "" {
		return nil, errors.New("the release name is required")
	}
	units, err := readMeasureUnits(src)
	if err != nil {
		return nil, err
	}

	type portion struct {
		fdcID int64
		rec   []string
	}
	var portions []portion
	keptFood := map[int64]bool{}
	err = readCSV(src, foodPortionFile, foodPortionColumns, func(r row) error {
		p, ok, err := portionDensity(r, units)
		if err != nil || !ok {
			return err
		}
		id := p.fdcID
		rec := make([]string, len(foodPortionColumns))
		for i, c := range foodPortionColumns {
			rec[i] = r.get(c)
		}
		portions = append(portions, portion{fdcID: id, rec: rec})
		keptFood[id] = true
		return nil
	})
	if err != nil {
		return nil, err
	}

	type food struct {
		fdcID int64
		rec   []string
	}
	var foods []food
	err = readCSV(src, foodFile, foodColumns, func(r row) error {
		if r.get("data_type") == brandedDataType {
			return nil
		}
		id, err := strconv.ParseInt(r.get("fdc_id"), 10, 64)
		if err != nil || id <= 0 {
			return r.errAt("fdc_id %q is not a positive integer", r.get("fdc_id"))
		}
		if !keptFood[id] {
			return nil
		}
		foods = append(foods, food{fdcID: id, rec: []string{r.get("fdc_id"), r.get("data_type"), r.get("description")}})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(foods, func(a, b food) int { return cmp.Compare(a.fdcID, b.fdcID) })
	for i := 1; i < len(foods); i++ {
		if foods[i].fdcID == foods[i-1].fdcID {
			return nil, fmt.Errorf("%s: food %d appears twice", foodFile, foods[i].fdcID)
		}
	}

	// A portion of a food that is not kept (branded, or absent from food.csv)
	// is dropped with it.
	inFood := make(map[int64]bool, len(foods))
	for _, f := range foods {
		inFood[f.fdcID] = true
	}
	portions = slices.DeleteFunc(portions, func(p portion) bool { return !inFood[p.fdcID] })
	slices.SortStableFunc(portions, func(a, b portion) int { return cmp.Compare(a.fdcID, b.fdcID) })

	usedUnits := map[string]bool{}
	for _, p := range portions {
		usedUnits[p.rec[3]] = true
	}
	unitIDs := make([]string, 0, len(usedUnits))
	for id := range usedUnits {
		unitIDs = append(unitIDs, id)
	}
	slices.SortFunc(unitIDs, compareIDs)

	out := map[string][]byte{}
	foodRecs := make([][]string, len(foods))
	for i, f := range foods {
		foodRecs[i] = f.rec
	}
	if out[foodFile], err = encodeCSV(foodColumns, foodRecs); err != nil {
		return nil, err
	}
	portionRecs := make([][]string, len(portions))
	for i, p := range portions {
		portionRecs[i] = p.rec
	}
	if out[foodPortionFile], err = encodeCSV(foodPortionColumns, portionRecs); err != nil {
		return nil, err
	}
	unitRecs := make([][]string, len(unitIDs))
	for i, id := range unitIDs {
		unitRecs[i] = []string{id, units[id]}
	}
	if out[measureUnitFile], err = encodeCSV(measureUnitColumns, unitRecs); err != nil {
		return nil, err
	}
	out[ReleaseFile] = rel.encode()
	return out, nil
}

// WriteExtract writes the files ExtractFiles returns into dir, creating it.
func WriteExtract(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create extract directory: %w", err)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			return fmt.Errorf("write extract file %s: %w", name, err)
		}
	}
	return nil
}

// densityOf is one food_portion record that gives a density.
type densityOf struct {
	fdcID   int64
	seq     int
	ml      float64 // the portion's volume
	density float64
}

// portionDensity reads one food_portion record and reports whether it gives a
// density: a plain volume portion with an amount and a gram weight. A blank
// seq_num sorts after every numbered portion. An unparsable number is an
// error; a portion that is not a plain volume is not.
func portionDensity(r row, units map[string]string) (densityOf, bool, error) {
	id, err := strconv.ParseInt(r.get("fdc_id"), 10, 64)
	if err != nil || id <= 0 {
		return densityOf{}, false, r.errAt("fdc_id %q is not a positive integer", r.get("fdc_id"))
	}
	amount, haveAmount, err := parseNumber(r.get("amount"))
	if err != nil {
		return densityOf{}, false, r.errAt("food %d amount: %w", id, err)
	}
	grams, haveGrams, err := parseNumber(r.get("gram_weight"))
	if err != nil {
		return densityOf{}, false, r.errAt("food %d gram_weight: %w", id, err)
	}
	seq := math.MaxInt
	if s := r.get("seq_num"); s != "" {
		if seq, err = strconv.Atoi(s); err != nil {
			return densityOf{}, false, r.errAt("food %d seq_num %q is not an integer", id, s)
		}
	}
	if !haveAmount || !haveGrams {
		return densityOf{}, false, nil
	}
	measure := units[r.get("measure_unit_id")]
	if r.get("measure_unit_id") == undeterminedUnit {
		measure = ""
	}
	unit, ok := portionUnit(measure, r.get("modifier"), r.get("portion_description"))
	if !ok {
		return densityOf{}, false, nil
	}
	d, ok := densityGPerML(amount, unit, grams)
	if !ok {
		return densityOf{}, false, nil
	}
	return densityOf{fdcID: id, seq: seq, ml: amount * unit.Factor.Float64(), density: d}, true, nil
}

// compareIDs orders numeric ids by value and anything else after them, by
// text, so the order never depends on map iteration.
func compareIDs(a, b string) int {
	ai, aerr := strconv.ParseInt(a, 10, 64)
	bi, berr := strconv.ParseInt(b, 10, 64)
	switch {
	case aerr == nil && berr == nil:
		return cmp.Compare(ai, bi)
	case aerr == nil:
		return -1
	case berr == nil:
		return 1
	}
	return strings.Compare(a, b)
}

func encodeCSV(header []string, recs [][]string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write(header); err != nil {
		return nil, fmt.Errorf("write CSV header: %w", err)
	}
	if err := w.WriteAll(recs); err != nil {
		return nil, fmt.Errorf("write CSV rows: %w", err)
	}
	return buf.Bytes(), nil
}

func (r Release) encode() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "release: %s\n", strings.TrimSpace(r.Name))
	fmt.Fprintf(&b, "source: %s\n", SourceURL)
	if r.SHA256 != "" {
		fmt.Fprintf(&b, "sha256: %s\n", r.SHA256)
	}
	return []byte(b.String())
}

// ReadRelease parses a RELEASE file.
func ReadRelease(fsys fs.FS) (Release, error) {
	raw, err := fs.ReadFile(fsys, ReleaseFile)
	if err != nil {
		return Release{}, fmt.Errorf("read %s: %w", ReleaseFile, err)
	}
	var rel Release
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		key, val, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "release":
			rel.Name = strings.TrimSpace(val)
		case "sha256":
			rel.SHA256 = strings.TrimSpace(val)
		}
	}
	if rel.Name == "" {
		return Release{}, fmt.Errorf("%s names no release", ReleaseFile)
	}
	return rel, nil
}
