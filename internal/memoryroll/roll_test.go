package memoryroll

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

func solid(w, h int, c color.RGBA) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func testRoll(n int) Roll {
	colours := []color.RGBA{{0, 120, 255, 255}, {0, 200, 0, 255}, {255, 200, 0, 255}, {120, 0, 200, 255}}
	r := Roll{Edition: Editions[0], Name1: "TUSHAR", Name2: "suthar"}
	for i := 0; i < n; i++ {
		r.Photos = append(r.Photos, photoframe.Photo{Image: solid(1200, 900, colours[i%len(colours)]), Zoom: 1})
	}
	return r
}

func TestFindEditionReadsNamesAndSwatchNumbers(t *testing.T) {
	for in, want := range map[string]string{
		"Option 1": "red", "option 2": "pink", "Option 3": "golden",
		"Red": "red", " PINK ": "pink", "Golden": "golden", "gold": "golden",
	} {
		e, ok := FindEdition(in)
		if !ok || e.Key != want {
			t.Errorf("FindEdition(%q) = %q, %v; want %q", in, e.Key, ok, want)
		}
	}
	if _, ok := FindEdition("Option 4"); ok {
		t.Error("Option 4 must not match")
	}
}

func TestTitleWritesNamesTheMakersWay(t *testing.T) {
	for in, want := range map[string]string{"TUSHAR": "Tushar", "anne-marie  o'neil": "Anne-Marie O'Neil", "priya": "Priya"} {
		if got := Title(in); got != want {
			t.Errorf("Title(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStripLengthAndPiecesOnA3(t *testing.T) {
	for n, want := range map[int]struct {
		length float64
		pieces int
	}{4: {360, 1}, 5: {414, 2}, 6: {468, 2}, 8: {576, 2}} {
		r := testRoll(n)
		if r.StripLength() != want.length || r.Pieces() != want.pieces {
			t.Errorf("%d photos: %v mm in %d pieces, want %v in %d", n, r.StripLength(), r.Pieces(), want.length, want.pieces)
		}
		// Every piece fits the A3 page, and the pieces cover the strip.
		ps := r.pieces(a3H - 14)
		if ps[0].a != 0 || ps[len(ps)-1].b != r.StripLength() {
			t.Errorf("%d photos: pieces %v do not cover the strip", n, ps)
		}
		for _, p := range ps {
			if p.b-p.a > a3H-14 {
				t.Errorf("%d photos: piece %v is longer than the page", n, p)
			}
		}
	}
}

func TestCheckRefusesWhatCannotPrint(t *testing.T) {
	r := testRoll(3)
	if !strings.Contains(r.Check(), "4 to 8") {
		t.Errorf("3 photos: %q", r.Check())
	}
	r = testRoll(4)
	r.Name2 = " "
	if r.Check() != "Enter both names." {
		t.Errorf("one name: %q", r.Check())
	}
	r = testRoll(4)
	r.Edition = Edition{}
	if !strings.Contains(r.Check(), "colour") {
		t.Errorf("no colour: %q", r.Check())
	}
}

func TestStripPutsEachPhotoInItsFrame(t *testing.T) {
	r := testRoll(4)
	c, err := r.renderStrip(DPI)
	if err != nil {
		t.Fatal(err)
	}
	// The centre of frame 2 (photo index 1) is green; the end frame is cream.
	at := func(xmm, ymm float64) color.RGBA {
		return c.img.RGBAAt(int(xmm*c.k), int(ymm*c.k))
	}
	if got := at(stripLead+framePitch+2+25, frameY+5); got != (color.RGBA{0, 200, 0, 255}) {
		t.Errorf("frame 2 = %v, want green", got)
	}
	if got := at(stripLead+4*framePitch+2+3, frameY+3); got != cream {
		t.Errorf("end frame = %v, want cream", got)
	}
	if got := at(1, 27); got != hex("#1A1416") {
		t.Errorf("film = %v, want dark", got)
	}
}

func TestStickerUsesTheEditionsColours(t *testing.T) {
	for _, e := range Editions {
		r := testRoll(4)
		r.Edition = e
		c, err := r.renderSticker(DPI)
		if err != nil {
			t.Fatal(err)
		}
		// Left of the panel, in the "how to" column, between lines: the background.
		if got := c.img.RGBAAt(int(20*c.k), int(45*c.k)); got != hex(e.bg) {
			t.Errorf("%s sticker background = %v, want %v", e.Key, got, hex(e.bg))
		}
	}
}

func TestPDFIsTheStripOnA3AndTheStickerOnA4(t *testing.T) {
	pdf, err := testRoll(6).PDF()
	if err != nil {
		t.Fatal(err)
	}
	s := string(pdf)
	for _, want := range []string{"/Count 2 ", "/MediaBox [0 0 841.89 1190.551]", "/MediaBox [0 0 595.276 841.89]"} {
		if !strings.Contains(s, want) {
			t.Errorf("PDF lacks %q", want)
		}
	}
	if _, err := testRoll(2).PDF(); err == nil {
		t.Error("2 photos must be refused")
	}
}

// TestWritePreview writes the pages to MEMORYROLL_PREVIEW_DIR to look at.
func TestWritePreview(t *testing.T) {
	dir := os.Getenv("MEMORYROLL_PREVIEW_DIR")
	if dir == "" {
		t.Skip("set MEMORYROLL_PREVIEW_DIR to write previews")
	}
	r := testRoll(8)
	r.Edition = Editions[1]
	r.Captions = []string{"Goa 2024", "", "First date"}
	strip, err := r.StripPage()
	if err != nil {
		t.Fatal(err)
	}
	sticker, err := r.StickerPage()
	if err != nil {
		t.Fatal(err)
	}
	for name, img := range map[string]image.Image{"strip.png": strip.Image, "sticker.png": sticker.Image} {
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
