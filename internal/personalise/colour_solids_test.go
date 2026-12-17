package personalise

import (
	"reflect"
	"testing"
)

func TestColourHexReadsEverySpellingOpenSCADWrites(t *testing.T) {
	cases := map[string]string{
		"#E8B04A":          "#E8B04A",
		"#e8b04a":          "#E8B04A",
		"#E8B04AFF":        "#E8B04A",
		"#fff":             "#FFFFFF",
		"#f00a":            "#FF0000",
		"white":            "#FFFFFF",
		"SteelBlue":        "#4682B4",
		"[1, 0, 0]":        "#FF0000",
		"[0, 0.5, 1, 0.5]": "#0080FF",
	}
	for in, want := range cases {
		got, ok := ColourHex(in)
		if !ok || got != want {
			t.Errorf("ColourHex(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "undef", "#12", "#GGGGGG", "notacolour", "[2, 0, 0]", "[1, 0]"} {
		if got, ok := ColourHex(bad); ok {
			t.Errorf("ColourHex(%q) = %q; want refused", bad, got)
		}
	}
}

func TestColourValuesFromEchoKeepsFirstAppearanceOnce(t *testing.T) {
	echo := []byte(`ECHO: "TENSOR_COLOUR|#FFFFFF"
ECHO: "SIZE|88|100"
ECHO: "TENSOR_COLOUR|#E8B04A"
ECHO: "TENSOR_COLOUR|#FFFFFF"
ECHO: "TENSOR_COLOUR|[1, 0, 0]"
`)
	got := colourValuesFromEcho(echo)
	want := []string{"#FFFFFF", "#E8B04A", "[1, 0, 0]"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
