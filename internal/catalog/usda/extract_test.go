package usda

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// fixtureExtractDir is the committed extract of testdata/fdc, made with
// `gobbler usda-extract -dir internal/catalog/usda/testdata/fdc -out
// internal/catalog/usda/testdata/fdc-extract -release test-fixture`.
const fixtureExtractDir = "testdata/fdc-extract"

// extractNames are the files an extract holds.
var extractNames = []string{foodFile, foodPortionFile, measureUnitFile, ReleaseFile}

func TestExtractReproducesTheCommittedExtractByteForByte(t *testing.T) {
	got, err := ExtractFiles(os.DirFS("testdata/fdc"), Release{Name: "test-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	assertExtract(t, got, os.DirFS(fixtureExtractDir))
	// Running it again gives the same bytes: nothing depends on map order.
	again, err := ExtractFiles(os.DirFS("testdata/fdc"), Release{Name: "test-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	assertExtract(t, again, os.DirFS(fixtureExtractDir))
}

// assertExtract checks files against the extract in dir, byte for byte, and
// that neither holds a file the other lacks.
func assertExtract(t *testing.T, files map[string][]byte, dir fs.FS) {
	t.Helper()
	var names []string
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	want := slices.Clone(extractNames)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("extract files = %v, want %v", names, want)
	}
	for _, name := range names {
		committed, err := fs.ReadFile(dir, name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(files[name], committed) {
			t.Errorf("%s differs from the committed extract:\ngot:\n%s\nwant:\n%s", name, files[name], committed)
		}
	}
}

// The extract keeps the foods with a density and drops the rest: the branded
// butter, the cheddar with only "cup, shredded" and a slice, and the survey
// milk whose portion is not a plain volume. Import over it fills the same
// densities as over the full download.
func TestExtractGivesTheSameDensitiesAsTheFullDownload(t *testing.T) {
	files, err := ExtractFiles(os.DirFS("testdata/fdc"), Release{Name: "test-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	foods := string(files[foodFile])
	for _, dropped := range []string{"BUTTER", "Cheese, cheddar", "Milk, whole"} {
		if strings.Contains(foods, dropped) {
			t.Errorf("extract keeps %q, which gives no density", dropped)
		}
	}
	if strings.Contains(string(files[measureUnitFile]), "slice") {
		t.Errorf("extract keeps the slice measure unit, which no kept portion uses")
	}

	units, err := readMeasureUnits(os.DirFS("testdata/fdc"))
	if err != nil {
		t.Fatal(err)
	}
	full, err := readDensities(os.DirFS("testdata/fdc"), units)
	if err != nil {
		t.Fatal(err)
	}
	ex := mapFS(files)
	exUnits, err := readMeasureUnits(ex)
	if err != nil {
		t.Fatal(err)
	}
	reduced, err := readDensities(ex, exUnits)
	if err != nil {
		t.Fatal(err)
	}
	if len(full) != len(reduced) {
		t.Fatalf("densities: full download %d, extract %d", len(full), len(reduced))
	}
	for id, d := range full {
		if reduced[id] == nil || *reduced[id] != *d {
			t.Errorf("food %d density: full download %v, extract %v", id, *d, reduced[id])
		}
	}
}

func TestExtractRecordsTheReleaseAndArchiveDigest(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	files, err := ExtractFiles(os.DirFS("testdata/fdc"), Release{Name: "FoodData_Central_example", SHA256: sum})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := ReadRelease(mapFS(files))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Name != "FoodData_Central_example" || rel.SHA256 != sum {
		t.Errorf("release = %+v", rel)
	}
	if !strings.Contains(string(files[ReleaseFile]), "source: "+SourceURL+"\n") {
		t.Errorf("RELEASE does not name the source page:\n%s", files[ReleaseFile])
	}
}

func TestExtractRefusesBadInput(t *testing.T) {
	if _, err := ExtractFiles(os.DirFS("testdata/fdc"), Release{Name: " "}); err == nil {
		t.Error("an extract without a release name was made")
	}
	bad := fstest.MapFS{
		measureUnitFile: {Data: []byte("id,name\n1000,cup\n")},
		foodPortionFile: {Data: []byte("fdc_id,seq_num,amount,measure_unit_id,portion_description,modifier,gram_weight\n1,1,one,1000,,,125\n")},
		foodFile:        {Data: []byte("fdc_id,data_type,description\n1,sr_legacy_food,Flour\n")},
	}
	if _, err := ExtractFiles(bad, Release{Name: "x"}); err == nil || !strings.Contains(err.Error(), "food_portion.csv line 2") {
		t.Errorf("err = %v, want one naming food_portion.csv line 2", err)
	}
	twice := fstest.MapFS{
		measureUnitFile: {Data: []byte("id,name\n1000,cup\n")},
		foodPortionFile: {Data: []byte("fdc_id,seq_num,amount,measure_unit_id,portion_description,modifier,gram_weight\n1,1,1,1000,,,125\n")},
		foodFile:        {Data: []byte("fdc_id,data_type,description\n1,sr_legacy_food,Flour\n1,sr_legacy_food,Flour again\n")},
	}
	if _, err := ExtractFiles(twice, Release{Name: "x"}); err == nil || !strings.Contains(err.Error(), "appears twice") {
		t.Errorf("err = %v, want a food that appears twice", err)
	}
	if _, err := ExtractFiles(fstest.MapFS{}, Release{Name: "x"}); err == nil {
		t.Error("an extract was made from an empty directory")
	}
}

func TestWriteExtractWritesEveryFile(t *testing.T) {
	files, err := ExtractFiles(os.DirFS("testdata/fdc"), Release{Name: "test-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "extract")
	if err := WriteExtract(dir, files); err != nil {
		t.Fatal(err)
	}
	assertExtract(t, files, os.DirFS(dir))
}

// The shipped extract names a FoodData Central release and the digest of its
// archive (ADR-00061 obligation 6), and the import reads it.
func TestShippedExtractNamesItsRelease(t *testing.T) {
	rel, err := ReadRelease(Shipped())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rel.Name, "FoodData_Central_") {
		t.Errorf("release name = %q, want a FoodData Central download name", rel.Name)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(rel.SHA256) {
		t.Errorf("release sha256 = %q, want 64 hex digits", rel.SHA256)
	}
	units, err := readMeasureUnits(Shipped())
	if err != nil {
		t.Fatal(err)
	}
	densities, err := readDensities(Shipped(), units)
	if err != nil {
		t.Fatal(err)
	}
	if len(densities) == 0 {
		t.Error("the shipped extract gives no density")
	}
}

// With GOBBLER_FDC_RELEASE_DIR pointing at the unpacked download named in
// RELEASE, the generator reproduces the shipped extract byte for byte
// (ADR-00061 obligation 6). The download is not in the repository, so the
// test is skipped without it; docs/operations.md says how to run it.
func TestShippedExtractIsReproducedFromItsRelease(t *testing.T) {
	dir := os.Getenv("GOBBLER_FDC_RELEASE_DIR")
	if dir == "" {
		t.Skip("GOBBLER_FDC_RELEASE_DIR is not set")
	}
	rel, err := ReadRelease(Shipped())
	if err != nil {
		t.Fatal(err)
	}
	files, err := ExtractFiles(os.DirFS(dir), rel)
	if err != nil {
		t.Fatal(err)
	}
	assertExtract(t, files, Shipped())
}

func mapFS(files map[string][]byte) fstest.MapFS {
	out := fstest.MapFS{}
	for name, b := range files {
		out[name] = &fstest.MapFile{Data: b}
	}
	return out
}
