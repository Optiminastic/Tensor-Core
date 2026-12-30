package secretframe

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

func TestFindMessageAcceptsEveryWayAnOrderSpellsIt(t *testing.T) {
	cases := map[string]int{
		"I Love You":                               1,
		"Every Day I Love You A Little More":       1,
		"forever with you":                         2,
		"Even Forever Is Too Short With You":       2,
		"Don't Go":                                 3,
		"Don’t Go":                                 3,
		"Dont Go":                                  3,
		"Don’t Ever Let Go Of My Hand":             3,
		"  my love ":                               4,
		"My Heart Learned To Love Because Of You":  4,
		"Love You":                                 5,
		"Ill Love You Today Tomorrow And Always":   5,
		"I’ll Love You Today, Tomorrow And Always": 5,
		"3": 3,
	}
	for text, want := range cases {
		m, ok := FindMessage(text)
		if !ok || m.Number != want {
			t.Errorf("FindMessage(%q) = %d, %v; want %d", text, m.Number, ok, want)
		}
	}
	for _, text := range []string{"", "Hello", "6", "Love"} {
		if _, ok := FindMessage(text); ok {
			t.Errorf("FindMessage(%q) matched; want no match", text)
		}
	}
}

func solid(c color.RGBA, w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

var (
	blue  = color.RGBA{0, 0, 255, 255}
	green = color.RGBA{0, 255, 0, 255}
)

func frame(lightOn bool) Frame {
	m, _ := FindMessage("Don't Go")
	return Frame{
		Top:     photoframe.Photo{Image: solid(blue, 800, 600)},
		Bottom:  photoframe.Photo{Image: solid(green, 600, 800)},
		Message: m, LightOn: lightOn,
	}
}

func TestPhotoSheetPutsEachPhotoInItsBoxUnderTheBand(t *testing.T) {
	sheet, err := frame(false).PhotoSheet()
	if err != nil {
		t.Fatal(err)
	}
	if got := sheet.Bounds().Size(); got != (image.Point{2063, 2927}) {
		t.Fatalf("sheet is %v px; want 2063x2927 (130.98 x 185.85 mm at 400 dpi)", got)
	}
	if c := sheet.RGBAAt(10, 10); c != blue {
		t.Errorf("top-left is %v; want the top photo", c)
	}
	if c := sheet.RGBAAt(10, 2900); c != green {
		t.Errorf("bottom-left is %v; want the bottom photo", c)
	}
	mid := sheet.RGBAAt(1031, px(bandY+bandH/2))
	if mid == blue || mid == green || mid == (color.RGBA{255, 255, 255, 255}) {
		t.Errorf("middle of the band is %v; want the band's artwork over it", mid)
	}
}

func TestSecretSheetIsWhiteWithBlackWordsOnly(t *testing.T) {
	sheet, err := frame(true).SecretSheet()
	if err != nil {
		t.Fatal(err)
	}
	white := color.RGBA{255, 255, 255, 255}
	if c := sheet.RGBAAt(10, 10); c != white {
		t.Errorf("above the band is %v; want white", c)
	}
	dark := 0
	r := box(bandY, bandH)
	for y := r.Min.Y; y < r.Max.Y; y += 3 {
		for x := r.Min.X; x < r.Max.X; x += 3 {
			c := sheet.RGBAAt(x, y)
			if c.R < 80 && c.G < 80 && c.B < 80 {
				dark++
			}
			if int(c.R) > int(c.G)+40 || int(c.B) > int(c.G)+40 {
				t.Fatalf("pixel %v at %d,%d is coloured; the secret sheet is black on white", c, x, y)
			}
		}
	}
	if dark < 100 {
		t.Errorf("only %d dark pixels in the band area; want the secret words", dark)
	}
}

func TestPDFIsOneA4PageWithTheSecretSheetBesideThePhotoWhenLit(t *testing.T) {
	for _, tc := range []struct {
		on     bool
		images string
	}{{false, "/Im0 6 0 R >>"}, {true, "/Im1 7 0 R >>"}} {
		pdf, err := frame(tc.on).PDF("T3DPS-118093")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(pdf, []byte("%PDF-1.4")) || !bytes.Contains(pdf, []byte("/Count 1 ")) ||
			!bytes.Contains(pdf, []byte("/MediaBox [0 0 841.89 595.276]")) {
			t.Errorf("light on=%v: want one A4 landscape page", tc.on)
		}
		if !bytes.Contains(pdf, []byte(tc.images)) {
			t.Errorf("light on=%v: want the page to end its images with %s", tc.on, tc.images)
		}
		if !bytes.Contains(pdf, []byte("T3DPS-118093 - 3. Don't Go - PHOTO SHEET, 130 gsm glossy paper - cut 144 x 206 mm")) {
			t.Errorf("light on=%v: the photo page label is missing", tc.on)
		}
		if got := strings.Contains(string(pdf), "SECRET WORDS"); got != tc.on {
			t.Errorf("light on=%v: secret words page present = %v", tc.on, got)
		}
	}
}

func TestPreviewShowsTheSecretWordsWhenLit(t *testing.T) {
	off, err := frame(false).PNG()
	if err != nil {
		t.Fatal(err)
	}
	on, err := frame(true).PNG()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(off, on) {
		t.Error("the lit preview is the same as the unlit one")
	}
}

func TestAMissingMessageIsRefused(t *testing.T) {
	if _, err := (Frame{}).PDF("X"); err == nil {
		t.Error("a frame with no message built a PDF")
	}
}
