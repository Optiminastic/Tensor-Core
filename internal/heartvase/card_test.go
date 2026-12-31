package heartvase

import (
	"bytes"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestNames(t *testing.T) {
	cases := map[[2]string]string{
		{"PRIYA", "SAHIL"}:     "Priya & Sahil",
		{"priya", ""}:          "Priya",
		{" mary ann ", "JOHN"}: "Mary Ann & John",
		{"", ""}:               "",
	}
	for in, want := range cases {
		if got := Names(in[0], in[1]); got != want {
			t.Errorf("Names(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestCardSizeAndPhotoWindow(t *testing.T) {
	red := color.RGBA{200, 20, 20, 255}
	c := Card{Photo: photoframe.Photo{Image: solid(1300, 1600, red), Zoom: 1}, Line1: "Priya & Sahil", Line2: "14 . 02 . 2027"}
	img, err := c.Render(DPI)
	if err != nil {
		t.Fatal(err)
	}
	// 124 x 164 mm at 12 px/mm.
	if b := img.Bounds(); b.Dx() != 1488 || b.Dy() != 1968 {
		t.Fatalf("card is %dx%d px, want 1488x1968", b.Dx(), b.Dy())
	}
	k := DPI / 25.4
	at := func(xmm, ymm float64) color.RGBA { return img.RGBAAt(px(xmm, k), px(ymm, k)) }
	if got := at(60, 70); got != red {
		t.Errorf("inside the window = %v, want the photo", got)
	}
	if got := at(5, 70); got != white {
		t.Errorf("the left border = %v, want white", got)
	}
	// Somewhere in line 1's box there is ink, and it is the maker's colour.
	if !hasInk(img, k, 20, 138, 85, 150) {
		t.Error("line 1 drew nothing")
	}
	if !hasInk(img, k, 20, 151, 85, 156) {
		t.Error("line 2 drew nothing")
	}
	// Nothing is written in the band that goes into the letter.
	if hasInk(img, k, Bleed+TrimW-hidden+1, 134, Bleed+TrimW, 160) {
		t.Error("text runs into the hidden band")
	}
}

func hasInk(img *image.RGBA, k, x0, y0, x1, y1 float64) bool {
	for y := px(y0, k); y < px(y1, k); y++ {
		for x := px(x0, k); x < px(x1, k); x++ {
			if img.RGBAAt(x, y) != white {
				return true
			}
		}
	}
	return false
}

func TestLongNamesShrinkToFit(t *testing.T) {
	c := Card{Line1: "Alexandrina Wilhelmina & Bartholomew Maximilian"}
	img, err := c.Render(100)
	if err != nil {
		t.Fatal(err)
	}
	k := 100 / 25.4
	if hasInk(img, k, 0, 130, Bleed+5.5, 160) || hasInk(img, k, Bleed+TrimW-hidden-5.5, 130, CardW, 160) {
		t.Error("a long line 1 is wider than the visible part allows")
	}
}

func TestPhotoDPI(t *testing.T) {
	c := Card{Photo: photoframe.Photo{Image: solid(1040, 1220, white), Zoom: 1}}
	// 1040 px across 104 mm is 254 dpi.
	if got := c.PhotoDPI(); math.Abs(got-254) > 0.5 {
		t.Errorf("PhotoDPI = %.1f, want 254", got)
	}
}

func TestPDFIsA4(t *testing.T) {
	c := Card{Photo: photoframe.Photo{Image: solid(600, 800, white), Zoom: 1}, Line1: "A & B"}
	out, err := c.PDF()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("/MediaBox [0 0 595.276 841.89]")) {
		t.Error("the PDF page is not A4")
	}
	if !bytes.Contains(out, []byte("/PrintScaling /None")) {
		t.Error("print scaling is not turned off")
	}
}

// TestWritePreview writes the print for a look by eye when
// HEARTVASE_PREVIEW_DIR is set.
func TestWritePreview(t *testing.T) {
	dir := os.Getenv("HEARTVASE_PREVIEW_DIR")
	if dir == "" {
		t.Skip("HEARTVASE_PREVIEW_DIR not set")
	}
	src, err := os.ReadFile(filepath.Join(dir, "photo.jpg"))
	if err != nil {
		t.Skip("no photo.jpg in the preview dir")
	}
	photo, err := photoframe.DecodePhoto(src)
	if err != nil {
		t.Fatal(err)
	}
	c := Card{Photo: photoframe.Photo{Image: photo, Zoom: 1}, Line1: Names("PRIYA", "SAHIL"), Line2: "14 . 02 . 2027"}
	pdf, err := c.PDF()
	if err != nil {
		t.Fatal(err)
	}
	pngOut, err := c.PNG()
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "heart_vase.pdf"), pdf, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "heart_vase.png"), pngOut, 0o644)
}
