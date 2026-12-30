package lovecoupleframe

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

func TestFindPhraseReadsTheStoreAndTheOperator(t *testing.T) {
	for text, want := range map[string]int{
		"I love you": 1, "i love you": 1, "I LOVE YOU!": 1, "Miss you": 2, "My Valentine": 3,
		"Forever us": 4, "4": 4, "4. Forever us": 4, "Our story so far": 4, "Two souls": 5,
		" two souls ": 5,
	} {
		p, ok := FindPhrase(text)
		if !ok || p.Number != want {
			t.Errorf("FindPhrase(%q) = %d, %v; want %d", text, p.Number, ok, want)
		}
	}
	for _, text := range []string{"", "Hello", "6", "0", "love"} {
		if _, ok := FindPhrase(text); ok {
			t.Errorf("FindPhrase(%q) matched; want no match", text)
		}
	}
}

func TestNamesAreTitleCasedAndJoined(t *testing.T) {
	f := Frame{Name1: "TUSHAR", Name2: "suthar"}
	if got := f.NamesLine(); got != "Tushar & Suthar" {
		t.Errorf("NamesLine = %q", got)
	}
	if got := (Frame{Name1: "  anna maria "}).NamesLine(); got != "Anna Maria" {
		t.Errorf("one name = %q", got)
	}
}

func TestLongNamesGetSmallerToFitTheLine(t *testing.T) {
	short, err := Frame{Name1: "Ana", Name2: "Raj"}.NameSizeMM()
	if err != nil {
		t.Fatal(err)
	}
	long, err := Frame{Name1: "Bhagyashree", Name2: "Venkataraman"}.NameSizeMM()
	if err != nil {
		t.Fatal(err)
	}
	if short != nameSizeMM {
		t.Errorf("short names at %.2f mm, want the full %.1f", short, nameSizeMM)
	}
	if long >= short {
		t.Errorf("long names at %.2f mm, want smaller than %.2f", long, short)
	}
}

func solid(c color.RGBA, w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, 255
	}
	return img
}

func TestPagePutsEachPhotoInItsBox(t *testing.T) {
	cols := [4]color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 0, 255}}
	var f Frame
	for i := range f.Photos {
		f.Photos[i] = photoframe.Photo{Image: solid(cols[i], 400, 500), Zoom: 1}
	}
	f.Phrase = Phrases[3]
	f.Name1, f.Name2 = "Aarav", "Meera"
	page, err := f.Page()
	if err != nil {
		t.Fatal(err)
	}
	if b := page.Bounds(); b.Dx() != px(CutW) || b.Dy() != px(CutH) {
		t.Fatalf("page is %v, want %dx%d", b, px(CutW), px(CutH))
	}
	for i, b := range photoBoxes {
		// A point in the box that no other photo covers.
		at := map[int][2]float64{0: {b.x + b.w - 3, b.y + 3}, 1: {b.x + 3, b.y + 3},
			2: {b.x + 3, b.y + b.h - 3}, 3: {b.x + b.w - 3, b.y + b.h - 3}}[i]
		got := page.RGBAAt(px(at[0]), px(at[1]))
		if got != cols[i] {
			t.Errorf("photo %d: pixel at %.0f,%.0f mm is %v, want %v", i+1, at[0], at[1], got, cols[i])
		}
	}
	// Photo 1 lies over photo 3 where they overlap (x 64..73, y 97..110.7).
	if got := page.RGBAAt(px(70), px(105)); got != cols[0] {
		t.Errorf("overlap is %v, want photo 1 on top", got)
	}
	// The page outside the photos is the designer's pink.
	if c := page.RGBAAt(px(5), px(5)); !(c.R > 230 && c.G > 200 && c.B > 200 && c.R > c.G) {
		t.Errorf("background at 5,5 mm is %v, want pink", c)
	}
	// The names are written in the dark red, under the photos.
	if !hasColourNear(page, nameColour, mmBox{40, 154, 66, 10}) {
		t.Error("no name lettering under the photos")
	}
}

func hasColourNear(page *image.RGBA, want color.RGBA, b mmBox) bool {
	r := b.rect()
	for y := r.Min.Y; y < r.Max.Y; y += 2 {
		for x := r.Min.X; x < r.Max.X; x += 2 {
			c := page.RGBAAt(x, y)
			if absDiff(c.R, want.R) < 20 && absDiff(c.G, want.G) < 20 && absDiff(c.B, want.B) < 20 {
				return true
			}
		}
	}
	return false
}

func absDiff(a, b uint8) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}

func TestPageNeedsAPhrase(t *testing.T) {
	if _, err := (Frame{}).Page(); err == nil {
		t.Error("a page with no phrase was drawn")
	}
}

func TestPDFIsOneA4PageWithTheLabel(t *testing.T) {
	f := Frame{Phrase: Phrases[0], Name1: "A", Name2: "B"}
	pdf, err := f.PDF("T3DPS-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"%PDF-1.4", "/Count 1 ", "/MediaBox [0 0 841.89 595.276]",
		"T3DPS-1 - 1. I love you - glossy photo paper - cut 144 x 206 mm", "%%EOF"} {
		if !bytes.Contains(pdf, []byte(want)) {
			t.Errorf("PDF has no %q", want)
		}
	}
}

func TestPhotoQualityFollowsTheMakersRule(t *testing.T) {
	f := Frame{Photos: [4]photoframe.Photo{
		{Image: solid(color.RGBA{}, 230, 240), Zoom: 1},   // the size of a small upload
		{Image: solid(color.RGBA{}, 300, 320), Zoom: 1},   // 33.5 mm box: ~9 px/mm
		{Image: solid(color.RGBA{}, 3000, 4000), Zoom: 1}, // a phone photo
	}}
	got := f.PhotoQuality()
	want := [4]Quality{QualityBlurry, QualitySoft, QualitySharp, QualityNone}
	if got != want {
		t.Errorf("PhotoQuality = %v, want %v", got, want)
	}
}
