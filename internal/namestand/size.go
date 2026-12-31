// Package namestand draws the Memory Name Stand's photo print: the polaroid
// that stands in the slit behind the name, sized to the name's length.
//
// Every number is the designer's (Valentine's 2027, "6. Memory Name Stand"):
// the stand's length comes from the per-letter widths and pair spacings in
// "Memory Name Stand preview.html" (widths.json is that table, unchanged),
// and the photo is framed as "Photo print maker.html" frames it.
//
// Pure: no I/O beyond the embedded table.
package namestand

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

//go:embed widths.json
var widthsJSON []byte

// table is the preview page's D: the characters, each one's width alone
// (W) and the step from one character to the next (STEP), in mm.
type table struct {
	Chars string      `json:"chars"`
	W     []float64   `json:"w"`
	Step  [][]float64 `json:"step"`
}

var widths = mustTable()

func mustTable() table {
	var t table
	if err := json.Unmarshal(widthsJSON, &t); err != nil {
		panic(err)
	}
	return t
}

// The stand, as the preview page sets it: a 3 mm border plus 0.7 mm emboss
// round the letters, and 220 mm at most (longer names are narrowed).
const (
	MaxLen   = 220.0
	MaxChars = 10
	pad      = 2 * (3 + 0.7)
)

// Size is one photo print size.
type Size struct {
	ID string
	// W and H are the print in mm, border included.
	W, H float64
	// Max is the longest name this size goes with, in mm.
	Max float64
}

// Sizes are the three prints: Small 6 x 9, Medium 9 x 9, Large 15 x 10 cm.
var Sizes = []Size{
	{ID: "Small", W: 60, H: 90, Max: 90},
	{ID: "Medium", W: 90, H: 90, Max: 150},
	{ID: "Large", W: 150, H: 100, Max: 220},
}

// CleanName is the name as the stand prints it: capitals, only A-Z, 0-9
// and &, at most 10 characters.
func CleanName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if strings.ContainsRune(widths.Chars, r) {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > MaxChars {
		out = out[:MaxChars]
	}
	return out
}

// Length is the stand's length in mm for a cleaned name - the preview page's
// layout(): letters overlap by W - STEP, and a name past 220 mm is narrowed.
func Length(name string) (float64, error) {
	if name == "" {
		return 0, fmt.Errorf("the name is empty")
	}
	ids := make([]int, 0, len(name))
	for _, r := range name {
		i := strings.IndexRune(widths.Chars, r)
		if i < 0 {
			return 0, fmt.Errorf("%q cannot be printed: only A-Z, 0-9 and &", r)
		}
		ids = append(ids, i)
	}
	ov := make([]float64, len(ids)-1)
	var so, sw float64
	for i := range ov {
		ov[i] = widths.W[ids[i]] - widths.Step[ids[i]][ids[i+1]]
		so += ov[i]
	}
	for _, i := range ids {
		sw += widths.W[i]
	}
	sx := math.Min(1, (MaxLen-pad+so)/sw)
	p := make([]float64, len(ids))
	for i := 1; i < len(ids); i++ {
		p[i] = p[i-1] + sx*widths.W[ids[i-1]] - ov[i-1]
	}
	x0, x1 := math.Inf(1), math.Inf(-1)
	for i, at := range p {
		x0 = math.Min(x0, at)
		x1 = math.Max(x1, at+sx*widths.W[ids[i]])
	}
	return x1 - x0 + pad, nil
}

// SizeFor is the print size for a stand of length mm.
func SizeFor(length float64) Size {
	for _, s := range Sizes {
		if length < s.Max+0.05 {
			return s
		}
	}
	return Sizes[len(Sizes)-1]
}

// SizeByID is a size by its name, any case.
func SizeByID(id string) (Size, bool) {
	for _, s := range Sizes {
		if strings.EqualFold(s.ID, strings.TrimSpace(id)) {
			return s, true
		}
	}
	return Size{}, false
}

// Box is the gift box for a stand of length mm: Medium up to 15 cm.
func Box(length float64) string {
	if length <= 150 {
		return "Medium 170 x 110 x 35 mm"
	}
	return "Large 240 x 120 x 35 mm"
}
