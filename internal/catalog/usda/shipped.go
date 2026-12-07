package usda

import (
	"embed"
	"fmt"
	"io/fs"
)

// TaskName is the maintenance task that fills missing densities from the
// shipped extract (ADR-00061). It keys the task's runs and its Uptime Kuma
// push URL.
const TaskName = "catalog-densities"

// ExtractDir is where the shipped extract lives, relative to this package: the
// directory the generator writes to.
const ExtractDir = "extract"

//go:embed extract/food.csv extract/food_portion.csv extract/measure_unit.csv extract/RELEASE
var shipped embed.FS

// Shipped is the FoodData Central extract embedded in the binary: the files
// Import reads, reduced to the foods with a usable volume portion, and the
// RELEASE file naming the release it came from (ADR-00061).
func Shipped() fs.FS {
	sub, err := fs.Sub(shipped, ExtractDir)
	if err != nil {
		// fs.Sub fails only on an invalid path, and ExtractDir is a constant.
		panic(fmt.Sprintf("usda: shipped extract: %v", err))
	}
	return sub
}
