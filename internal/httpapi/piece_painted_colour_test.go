package httpapi

import (
	"os"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/meshio"
	"github.com/Optiminastic/tensor-core/internal/personalise"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// The Family Crossword Frame's back plates, rendered by OpenSCAD 2026.09.12
// with PART="plates" and color_scheme="Red & White". The file's literal says
// PLATES_COLOR = "#1F4FA8" (blue); what it paints is the scheme's red.
func TestPaintedColourIsTheSchemeNotTheLiteral(t *testing.T) {
	data, err := os.ReadFile("testdata/fcf_plates_red_and_white.3mf")
	if err != nil {
		t.Fatal(err)
	}
	objects, err := meshio.Read3MF(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := paintedPieceColour(objects); got != "#C12E1F" {
		t.Fatalf("painted = %q, want the scheme's red #C12E1F", got)
	}
}

func TestPaintedColourOnlyWhenOneRealColour(t *testing.T) {
	cases := []struct {
		name    string
		colours []string
		want    string
	}{
		{"one colour", []string{"#ffffff"}, "#FFFFFF"},
		{"same colour twice", []string{"#C12E1F", "#c12e1f"}, "#C12E1F"},
		{"default yellow is not a choice", []string{openSCADDefaultColour}, ""},
		{"default beside a real colour", []string{openSCADDefaultColour, "#C12E1F"}, "#C12E1F"},
		{"two colours cannot be one filament", []string{"#C12E1F", "#FFFFFF"}, ""},
		{"no colour", []string{""}, ""},
	}
	for _, c := range cases {
		objects := make([]meshio.Part, len(c.colours))
		for i, col := range c.colours {
			objects[i] = meshio.Part{Colour: col}
		}
		if got := paintedPieceColour(objects); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// The Family Crossword Frame maps "swap colors" (a true/false flag) and its
// orders never send it. Filled with the variant title "3 names, 2 frames" it
// became a non-empty string - TRUE to OpenSCAD - and the frame printed with its
// body and letters swapped.
func TestAVariantTitleNeverFillsAFlag(t *testing.T) {
	source := []byte("color_scheme = \"Red & White\";\nswap_colors = false;\nnames_count = 4;\ntext_color = \"Auto\";\n")
	nonText := nonTextParams(personalise.DeclaredParams(source))
	maps := []personalise.FieldMap{
		{PropertyKey: "color scheme", ScadVariable: "color_scheme"},
		{PropertyKey: "swap colors", ScadVariable: "swap_colors"},
		{PropertyKey: "text colour", ScadVariable: "text_color"},
	}
	variant := "3 names, 2 frames / Stand"
	job := gen.ProductionJob{VariantTitle: &variant}
	sent := []production.LineProp{{Name: "color_scheme", Value: "Red & White"}}

	got := withVariantColour(sent, maps, job, nonText)
	for _, p := range got {
		if personalise.NormaliseKey(p.Name) == "swap colors" {
			t.Fatalf("swap colors was filled with %q", p.Value)
		}
	}
	filledText := false
	for _, p := range got {
		if personalise.NormaliseKey(p.Name) == "text colour" {
			filledText = true
		}
	}
	if !filledText {
		t.Error("a real colour field (a string in the file) stopped taking the variant colour")
	}
}
