package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/kaecyra/gobbler/internal/catalog/usda"
)

// usdaExtractCommand reduces a full FoodData Central CSV download to the
// extract shipped in the binary (ADR-00061): the foods with a usable volume
// portion, in the import's CSV layout, with the release named beside them.
// Run against the same release it reproduces the committed extract byte for
// byte.
var usdaExtractCommand = command{
	name:    "usda-extract",
	summary: "reduce a FoodData Central CSV download to the density extract shipped in the binary",
	run: func(ctx context.Context, args []string) error {
		fs := flag.NewFlagSet("usda-extract", flag.ContinueOnError)
		dir := fs.String("dir", "", "unpacked download directory holding food.csv, food_portion.csv and measure_unit.csv (required)")
		out := fs.String("out", "", "directory to write the extract to, such as internal/catalog/usda/extract (required)")
		release := fs.String("release", "", "release name, the download's directory name (required)")
		archive := fs.String("zip", "", "the downloaded archive, to record its SHA-256 in RELEASE")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *dir == "" || *out == "" || *release == "" {
			return errors.New("-dir, -out and -release are required")
		}
		return usdaExtract(ctx, *dir, *out, *release, *archive)
	},
}

func usdaExtract(ctx context.Context, dir, out, release, archive string) error {
	rel := usda.Release{Name: release}
	if archive != "" {
		sum, err := fileSHA256(archive)
		if err != nil {
			return err
		}
		rel.SHA256 = sum
	}
	files, err := usda.ExtractFiles(os.DirFS(dir), rel)
	if err != nil {
		return fmt.Errorf("extract FoodData Central release %s: %w", release, err)
	}
	if err := usda.WriteExtract(out, files); err != nil {
		return err
	}
	var size int
	for _, b := range files {
		size += len(b)
	}
	slog.InfoContext(ctx, "usda extract written", "release", release, "out", out, "bytes", size)
	return nil
}

func fileSHA256(path string) (sum string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open archive: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close archive: %w", cerr))
		}
	}()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash archive: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
