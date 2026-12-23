package usda

import (
	"io/fs"
	"strconv"
	"sync"
)

// Food is one food of an extract, with the density its volume portions give.
type Food struct {
	ID            int64
	Description   string
	DensityGPerML float64
}

// Foods returns the foods of fsys that have a density, in file order. Branded
// foods are left out, as Import leaves them.
func Foods(fsys fs.FS) ([]Food, error) {
	units, err := readMeasureUnits(fsys)
	if err != nil {
		return nil, err
	}
	densities, err := readDensities(fsys, units)
	if err != nil {
		return nil, err
	}
	var out []Food
	err = readCSV(fsys, foodFile, foodColumns, func(r row) error {
		if r.get("data_type") == brandedDataType {
			return nil
		}
		id, err := strconv.ParseInt(r.get("fdc_id"), 10, 64)
		if err != nil || id <= 0 {
			return r.errAt("fdc_id %q is not a positive integer", r.get("fdc_id"))
		}
		if d := densities[id]; d != nil {
			out = append(out, Food{ID: id, Description: r.get("description"), DensityGPerML: *d})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ShippedFoods is Foods of the extract embedded in the binary, read once.
var ShippedFoods = sync.OnceValues(func() ([]Food, error) { return Foods(Shipped()) })
