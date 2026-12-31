package namestand

import (
	"bytes"
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

// The designer's "Letter check/Names - length, photo, box, holes.csv".
func TestLengthAndSizeMatchTheDesignersTable(t *testing.T) {
	cases := []struct {
		name   string
		length float64
		size   string
		box    string
	}{
		{"JAY", 67.3, "Small", "Medium"},
		{"NEHA", 97.0, "Medium", "Medium"},
		{"ARYAN", 119.6, "Medium", "Medium"},
		{"RIYA", 81.6, "Small", "Medium"},
		{"DEEPTI", 132.9, "Medium", "Medium"},
		{"PRIYANKA", 172.1, "Large", "Large"},
		{"CHRISTOPHE", 220.0, "Large", "Large"},
		{"OM", 55.1, "Small", "Medium"},
		{"A&B", 77.2, "Small", "Medium"},
		{"IIIIIIIIII", 87.9, "Small", "Medium"},
		{"WWWWWWWWWW", 220.0, "Large", "Large"},
	}
	for _, c := range cases {
		l, err := Length(c.name)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if math.Abs(l-c.length) > 0.06 {
			t.Errorf("%s: length %.2f, want %.1f", c.name, l, c.length)
		}
		if s := SizeFor(l); s.ID != c.size {
			t.Errorf("%s: size %s, want %s", c.name, s.ID, c.size)
		}
		if b := Box(l); b[:len(c.box)] != c.box {
			t.Errorf("%s: box %s, want %s", c.name, b, c.box)
		}
	}
}

func TestCleanName(t *testing.T) {
	if got := CleanName("  aryan-k. & co longname"); got != "ARYANK&COL" {
		t.Fatalf("got %q", got)
	}
	if _, err := Length(""); err == nil {
		t.Fatal("an empty name has no length")
	}
}

func TestPrintSizesAndBorders(t *testing.T) {
	red := image.NewRGBA(image.Rect(0, 0, 400, 300))
	for i := range red.Pix {
		red.Pix[i] = []uint8{200, 0, 0, 255}[i%4]
	}
	for _, s := range Sizes {
		p := Print{Size: s, Photo: photoframe.Photo{Image: red, Zoom: 1}}
		img := p.Render(DPI)
		wantW, wantH := px(s.W, DPI/25.4), px(s.H, DPI/25.4)
		if img.Bounds().Dx() != wantW || img.Bounds().Dy() != wantH {
			t.Fatalf("%s: %v, want %dx%d", s.ID, img.Bounds(), wantW, wantH)
		}
		k := DPI / 25.4
		if c := img.RGBAAt(px(2.5, k), px(30, k)); c != white {
			t.Errorf("%s: side border %v, want white", s.ID, c)
		}
		if c := img.RGBAAt(wantW/2, wantH-px(12, k)); c != white {
			t.Errorf("%s: bottom border %v, want white", s.ID, c)
		}
		if c := img.RGBAAt(wantW/2, px(20, k)); c.R < 190 || c.G > 10 {
			t.Errorf("%s: window %v, want the photo", s.ID, c)
		}
		if c := img.RGBAAt(0, wantH/2); c != (color.RGBA{0xd4, 0xd4, 0xd4, 255}) {
			t.Errorf("%s: edge %v, want the grey cutting line", s.ID, c)
		}
	}
}

func TestPDFHasOnePagePerPrint(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 50, 50))
	p := Print{Size: Sizes[0], Photo: photoframe.Photo{Image: img, Zoom: 1}}
	out, err := PDF([]Print{p, p})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("/Count 2")) || bytes.Count(out, []byte("/Type /Page ")) != 2 {
		t.Fatal("want two A4 pages")
	}
}
