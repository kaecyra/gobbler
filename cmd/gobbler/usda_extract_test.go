package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const usdaFixtureExtractDir = "../../internal/catalog/usda/testdata/fdc-extract"

func TestUSDAExtractCommandWritesTheExtractAndTheArchiveDigest(t *testing.T) {
	out := filepath.Join(t.TempDir(), "extract")
	archive := filepath.Join(t.TempDir(), "release.zip")
	if err := os.WriteFile(archive, []byte("not really a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"usda-extract", "-dir", usdaFixtureDir, "-out", out, "-release", "test-fixture", "-zip", archive}
	if code := execute(args, []command{usdaExtractCommand}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("usda-extract exit code = %d, want 0", code)
	}
	for _, name := range []string{"food.csv", "food_portion.csv", "measure_unit.csv"} {
		got, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join(usdaFixtureExtractDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from the committed fixture extract", name)
		}
	}
	rel, err := os.ReadFile(filepath.Join(out, "RELEASE"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("not really a zip"))
	if !strings.Contains(string(rel), "release: test-fixture\n") || !strings.Contains(string(rel), "sha256: "+hex.EncodeToString(sum[:])+"\n") {
		t.Errorf("RELEASE =\n%s", rel)
	}
}

func TestUSDAExtractCommandRequiresItsFlags(t *testing.T) {
	for _, args := range [][]string{
		{"usda-extract", "-out", t.TempDir(), "-release", "x"},
		{"usda-extract", "-dir", usdaFixtureDir, "-release", "x"},
		{"usda-extract", "-dir", usdaFixtureDir, "-out", t.TempDir()},
	} {
		if code := execute(args, []command{usdaExtractCommand}, &bytes.Buffer{}); code == 0 {
			t.Errorf("%v: want a non-zero exit", args)
		}
	}
}

func TestUSDAExtractCommandFailsOnAMissingArchive(t *testing.T) {
	args := []string{"usda-extract", "-dir", usdaFixtureDir, "-out", t.TempDir(), "-release", "x", "-zip", filepath.Join(t.TempDir(), "absent.zip")}
	if code := execute(args, []command{usdaExtractCommand}, &bytes.Buffer{}); code == 0 {
		t.Fatal("want a non-zero exit for an archive that does not exist")
	}
}
