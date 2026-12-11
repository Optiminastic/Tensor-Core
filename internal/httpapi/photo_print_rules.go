package httpapi

// What size a product's customer photo prints at, as rules.
//
// A product's sizes come from the registry (registry_photo_print.go) when it
// has any, and otherwise from the sizes Tensor shipped with, written below as
// the same rules: one matcher serves both, and the registry page shows the
// built-in rules for a product that has not been given its own.
//
// A rule with a when_field applies when the order line's field of that name
// has that value (case-insensitive). A rule without one is the default.

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// photoRule is one size a product's photo can print at.
type photoRule struct {
	WidthMM   float64 `json:"width_mm"`
	HeightMM  float64 `json:"height_mm"`
	Shape     string  `json:"shape"`
	WhenField string  `json:"when_field"`
	WhenValue string  `json:"when_value"`
}

const (
	shapeRect   = "rect"
	shapeCircle = "circle"
)

// builtinPhotoRules are the sizes measured off the shop's sample sheet
// (3d printing store image size.pdf), by SKU prefix; the first prefix that
// matches wins, so the longer ones come first.
//
// THE FAMILY CROSSWORD'S PHOTO FOLLOWS ITS LETTER BLOCK. The sheet's three
// sizes (page 3) are the frame's window at the crossword file's three block
// sizes: 30 mm -> 106 x 80, 25 mm -> 89 x 67, 20 mm -> 71 x 54. The file picks
// the biggest block whose layout fits the bed, and measured over every option
// (fcf .scad, 2026.09.12, short and long names) that is decided by the number
// of names: 2 -> 30 mm, 3 -> 25 mm, 4 to 6 -> 20 mm. The one exception is
// 2 names with 2 frames, where some pairs of long names (8+9 letters, say)
// only fit at 25 mm - which depends on how the letters cross, so only the
// file can tell, in about 40 s per order: too slow for a sheet. Those print at
// 106 x 80, the usual answer, and the sheet's notes say to check them.
//
// The SKU carries the names (FCF-3N2F-ST); a SKU without them falls back on
// the line's names_count field.
var builtinPhotoRules = []struct {
	prefix string
	rules  []photoRule
}{
	{"T3DPS-DUO", []photoRule{{WidthMM: 65, HeightMM: 105, Shape: shapeRect}}},
	{"PFM", []photoRule{{WidthMM: 56.6, HeightMM: 59.7, Shape: shapeRect}}},
	{"FCF-2N", []photoRule{crossword30}},
	{"FCF-3N", []photoRule{crossword25}},
	{"FCF-4N", []photoRule{crossword20}},
	{"FCF-5N", []photoRule{crossword20}},
	{"FCF-6N", []photoRule{crossword20}},
	{"FCF", []photoRule{
		crosswordWhen(crossword30, "2"),
		crosswordWhen(crossword25, "3"),
		crosswordWhen(crossword20, "4"),
		crosswordWhen(crossword20, "5"),
		crosswordWhen(crossword20, "6"),
	}},
	{"TSM", []photoRule{
		{WidthMM: 51, HeightMM: 51, Shape: shapeCircle, WhenField: "batch_size", WhenValue: "Large"},
		{WidthMM: 41, HeightMM: 41, Shape: shapeCircle},
	}},
}

// The Family Crossword's photo at each letter block size (see above).
var (
	crossword30 = photoRule{WidthMM: 106, HeightMM: 80, Shape: shapeRect}
	crossword25 = photoRule{WidthMM: 89, HeightMM: 67, Shape: shapeRect}
	crossword20 = photoRule{WidthMM: 71, HeightMM: 54, Shape: shapeRect}
)

// crosswordWhen is a crossword size for a names_count.
func crosswordWhen(r photoRule, names string) photoRule {
	r.WhenField, r.WhenValue = "names_count", names
	return r
}

// crosswordToCheck is the one crossword option whose photo size can differ
// from the rule: 2 names with 2 frames (see builtinPhotoRules).
func crosswordToCheck(sku string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sku)), "FCF-2N2F")
}

// builtinRulesForSKU are the shipped sizes for a SKU, if it has any.
func builtinRulesForSKU(sku string) []photoRule {
	sku = strings.ToUpper(strings.TrimSpace(sku))
	for _, b := range builtinPhotoRules {
		if sku != "" && strings.HasPrefix(sku, b.prefix) {
			return b.rules
		}
	}
	return nil
}

// rulesFromRows turns registry rows into rules.
func rulesFromRows(rows []gen.ProductPhotoSize) []photoRule {
	out := make([]photoRule, len(rows))
	for i, r := range rows {
		out[i] = photoRule{WidthMM: r.WidthMm, HeightMM: r.HeightMm, Shape: r.Shape,
			WhenField: r.WhenField, WhenValue: r.WhenValue}
	}
	return out
}

// matchPhotoRule picks the size for one order line: the first rule whose
// field matches, else the default. problem names the field values when
// neither applies, so the operator knows which size the registry is missing.
func matchPhotoRule(rules []photoRule, li production.LineItem) (photoSpec, string) {
	var fallback *photoRule
	asked := map[string]string{}
	for i := range rules {
		r := rules[i]
		field := strings.TrimSpace(r.WhenField)
		if field == "" {
			if fallback == nil {
				fallback = &rules[i]
			}
			continue
		}
		got := lineProp(li, normalisePropKey(field))
		asked[field] = got
		if strings.EqualFold(got, strings.TrimSpace(r.WhenValue)) {
			return specOf(r), ""
		}
	}
	if fallback != nil {
		return specOf(*fallback), ""
	}
	parts := make([]string, 0, len(asked))
	for f, v := range asked {
		parts = append(parts, fmt.Sprintf("%s %q", f, v))
	}
	sort.Strings(parts)
	return photoSpec{}, "has " + strings.Join(parts, ", ") + "; no photo size is set for that"
}

func specOf(r photoRule) photoSpec {
	if r.Shape == shapeCircle {
		return photoSpec{w: r.WidthMM, h: r.WidthMM, circle: true}
	}
	return photoSpec{w: r.WidthMM, h: r.HeightMM}
}
