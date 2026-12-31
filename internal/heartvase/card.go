// Package heartvase draws the Initials Heart Vase's photo print: the polaroid
// card that slides into the slit in the first letter.
//
// Every measurement is the designer's maker (Valentine's 2027, maker.html):
// a white 120 x 160 mm card with 2 mm bleed, the photo in a window with an
// 8 mm border on three sides and 30 mm at the bottom, and two lines of text in
// that bottom border - the names in Great Vibes, the date in Poppins capitals.
// The right 19.89 mm of the card goes into the letter, so the text is centred
// on the part that stays visible.
//
// Pure: no I/O beyond the embedded fonts.
package heartvase

import (
	"image"
	"image/color"
	"math"
	"strings"

	xdraw "golang.org/x/image/draw"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

// The card in mm, as the maker draws it.
const (
	Bleed  = 2.0
	TrimW  = 120.0
	TrimH  = 160.0
	CardW  = TrimW + 2*Bleed
	CardH  = TrimH + 2*Bleed
	border = 8.0
	bottom = 30.0
	// hidden is the band on the right that slides into letter 1.
	hidden = 19.89
	// DPI is the maker's export, 12 px per mm.
	DPI = 12 * 25.4
	// LowDPI is where the maker warns that a photo may look soft.
	LowDPI = 120.0
)

// The photo window: 104 x 122 mm.
const (
	winX = Bleed + border
	winY = Bleed + border
	winW = TrimW - 2*border
	winH = TrimH - border - bottom
)

// textLine is one line of the bottom border, as the maker sets it.
type textLine struct {
	file    string
	size    float64 // mm, the font's em
	y       float64 // mm, the middle of the em box
	colour  color.RGBA
	spacing float64 // mm between letters
	kern    bool
}

var (
	textCX   = Bleed + (TrimW-hidden)/2
	textMaxW = TrimW - hidden - 12
	line1    = textLine{file: "GreatVibes.ttf", size: 10.5, y: Bleed + TrimH - bottom + 12,
		colour: color.RGBA{0x3a, 0x2a, 0x2f, 255}, kern: true}
	line2 = textLine{file: "Poppins-Regular.ttf", size: 3.3, y: Bleed + TrimH - bottom + 21.5,
		colour: color.RGBA{0x7a, 0x69, 0x70, 255}, spacing: 0.9}
	white = color.RGBA{255, 255, 255, 255}
)

// Card is one order's print: the photo and its two lines.
type Card struct {
	Photo photoframe.Photo
	// Line1 is the names, set in the script as typed.
	Line1 string
	// Line2 is a date or a few words, set in capitals.
	Line2 string
}

// cropRect is the part of the photo that fills the window: as much as fits
// at Zoom 1, panned by PanX/PanY from -1 (left/top) to 1 (right/bottom).
func cropRect(p photoframe.Photo) (x, y, w, h float64) {
	b := p.Image.Bounds()
	iw, ih := float64(b.Dx()), float64(b.Dy())
	k := winW / winH
	w = math.Min(iw, ih*k) / math.Max(1, p.Zoom)
	h = w / k
	px := (math.Max(-1, math.Min(1, p.PanX)) + 1) / 2
	py := (math.Max(-1, math.Min(1, p.PanY)) + 1) / 2
	return float64(b.Min.X) + (iw-w)*px, float64(b.Min.Y) + (ih-h)*py, w, h
}

// PhotoDPI is how sharp the photo prints in its window.
func (c Card) PhotoDPI() float64 {
	if c.Photo.Image == nil {
		return 0
	}
	_, _, w, _ := cropRect(c.Photo)
	return w / (winW / 25.4)
}

// Render draws the card, bleed included, at dpi.
func (c Card) Render(dpi float64) (*image.RGBA, error) {
	k := dpi / 25.4
	img := image.NewRGBA(image.Rect(0, 0, px(CardW, k), px(CardH, k)))
	xdraw.Draw(img, img.Bounds(), image.NewUniform(white), image.Point{}, xdraw.Src)
	if c.Photo.Image != nil {
		src := photoframe.ToRGBA(c.Photo.Image)
		sx, sy, sw, sh := cropRect(photoframe.Photo{Image: src, Zoom: c.Photo.Zoom, PanX: c.Photo.PanX, PanY: c.Photo.PanY})
		r := image.Rect(px(winX, k), px(winY, k), px(winX+winW, k), px(winY+winH, k))
		photoframe.Resample(img, r, src, sx, sy, sw, sh)
	}
	if t := strings.TrimSpace(c.Line1); t != "" {
		if err := drawLine(img, k, t, line1); err != nil {
			return nil, err
		}
	}
	if t := strings.TrimSpace(c.Line2); t != "" {
		if err := drawLine(img, k, strings.ToUpper(t), line2); err != nil {
			return nil, err
		}
	}
	return img, nil
}

func px(mm, k float64) int { return int(math.Round(mm * k)) }

// Names is line 1 from the order's two names: "PRIYA", "sahil" becomes
// "Priya & Sahil", the way the maker's example writes it.
func Names(a, b string) string {
	var parts []string
	for _, n := range []string{a, b} {
		if n = titleCase(n); n != "" {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, " & ")
}

func titleCase(s string) string {
	words := strings.Fields(strings.TrimSpace(s))
	for i, w := range words {
		r := []rune(strings.ToLower(w))
		r[0] = []rune(strings.ToUpper(string(r[0])))[0]
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}
