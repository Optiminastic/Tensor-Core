// Package secretframe lays out the Secret Message Frame's paper: a photo
// sheet (two photos, the pink torn band and the red light-off words) and,
// when the customer chose the light, a secret words sheet (the black words
// that show through when the frame is lit).
//
// A port of the designer's offline maker ("Secret Message Frame Maker.html",
// tools/maker). Its geometry and its artwork - band.png, red1-5.png,
// blk1-5.png, cut from the Canva design at 400 dpi - are used unchanged: the
// words are placed to line up with the gaps in the band, and the sheet is
// cut to slide into a 0.5 mm slit, so a layout that drifted would hide a word
// behind the band or not fit the frame.
//
// PURE: images in, image or bytes out. No network, no storage.
package secretframe

import (
	"bytes"
	"embed"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"
	"sync"
	"unicode"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

// Geometry in millimetres (maker.template.html).
const (
	// ArtW x ArtH is the printed picture; it sits in the middle of the
	// CutW x CutH sheet the operator cuts out.
	ArtW, ArtH = 130.98, 185.85
	CutW, CutH = 144.0, 206.0

	// The torn band, and the words drawn on it, cover the middle of the art.
	bandY, bandH = 60.8965, 66.1035

	// DPI is the resolution the artwork was cut at; the sheet renders at it
	// so the overlays land pixel for pixel.
	DPI = 400.0
)

// photoBoxes are the two photo areas: the top photo above the band, the
// bottom one below it. Each runs under the band's torn edge.
var photoBoxes = [2]struct{ y, h float64 }{{0, 68}, {119, ArtH - 119}}

// Message is one of the five messages a customer can pick.
type Message struct {
	Number int
	// Off is the text the frame shows with the light off; On is the whole
	// sentence it shows once lit.
	Off, On string
}

// Messages are the five choices, in the product guide's order. The number
// picks the artwork: red<n>.png and blk<n>.png.
var Messages = []Message{
	{1, "I Love You", "Every Day I Love You A Little More"},
	{2, "Forever With You", "Even Forever Is Too Short With You"},
	{3, "Don't Go", "Don't Ever Let Go Of My Hand"},
	{4, "My Love", "My Heart Learned To Love Because Of You"},
	{5, "Love You", "I'll Love You Today Tomorrow And Always"},
}

// fold keeps only letters and digits, lower-cased: "Don’t Go", "Don't go"
// and "dont go" all read the same.
func fold(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FindMessage resolves what an order or an operator gave - a number 1-5, the
// light-off words or the light-on sentence - to one of the five messages.
func FindMessage(text string) (Message, bool) {
	t := fold(text)
	if t == "" {
		return Message{}, false
	}
	for _, m := range Messages {
		if t == fmt.Sprint(m.Number) || t == fold(m.Off) || t == fold(m.On) {
			return m, true
		}
	}
	return Message{}, false
}

// Frame is one order's paper.
type Frame struct {
	Top, Bottom photoframe.Photo
	Message     Message
	// LightOn is the customer's choice of the light. Only a lit frame needs
	// the secret words sheet; without the light it would never show.
	LightOn bool
}

//go:embed assets/*.png
var assets embed.FS

var (
	artMu    sync.Mutex
	artCache = map[string]*image.RGBA{}
)

// art decodes one of the embedded PNGs, once.
func art(name string) (*image.RGBA, error) {
	artMu.Lock()
	defer artMu.Unlock()
	if img, ok := artCache[name]; ok {
		return img, nil
	}
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		return nil, fmt.Errorf("missing artwork %s", name)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("artwork %s: %w", name, err)
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
	artCache[name] = out
	return out, nil
}

func px(mm float64) int { return int(math.Round(mm * DPI / 25.4)) }

// box is a millimetre area of the art, in pixels at DPI.
func box(y, h float64) image.Rectangle {
	return image.Rect(0, px(y), px(ArtW), px(y+h))
}

func newSheet() *image.RGBA {
	sheet := image.NewRGBA(image.Rect(0, 0, px(ArtW), px(ArtH)))
	draw.Draw(sheet, sheet.Bounds(), image.White, image.Point{}, draw.Src)
	return sheet
}

// overlay draws an artwork over the band area, keeping its transparency.
func overlay(sheet *image.RGBA, name string) error {
	img, err := art(name)
	if err != nil {
		return err
	}
	r := box(bandY, bandH)
	if img.Bounds().Dx() == r.Dx() && img.Bounds().Dy() == r.Dy() {
		draw.Draw(sheet, r, img, image.Point{}, draw.Over)
		return nil
	}
	// Artwork at another resolution: scale it first, then draw it over.
	scaled := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	scaleAlpha(scaled, img)
	draw.Draw(sheet, r, scaled, image.Point{}, draw.Over)
	return nil
}

// scaleAlpha is a nearest-neighbour scale that keeps alpha; only used if the
// artwork is ever replaced with a file at another resolution.
func scaleAlpha(dst, src *image.RGBA) {
	db, sb := dst.Bounds(), src.Bounds()
	for y := 0; y < db.Dy(); y++ {
		sy := sb.Min.Y + y*sb.Dy()/db.Dy()
		for x := 0; x < db.Dx(); x++ {
			dst.SetRGBA(x, y, src.RGBAAt(sb.Min.X+x*sb.Dx()/db.Dx(), sy))
		}
	}
}

// cropRect is the part of a photo that fills a box w x h: a cover fit, then
// zoom (1 = just covers) and pan (-1 .. 1 from one edge to the other).
func cropRect(p photoframe.Photo, w, h float64) (x, y, cw, ch float64) {
	b := p.Image.Bounds()
	iw, ih := float64(b.Dx()), float64(b.Dy())
	aspect := w / h
	cw, ch = iw, iw/aspect
	if iw/ih > aspect {
		ch, cw = ih, ih*aspect
	}
	z := math.Max(1, p.Zoom)
	cw, ch = cw/z, ch/z
	x = float64(b.Min.X) + (iw-cw)/2*(1+clamp(p.PanX))
	y = float64(b.Min.Y) + (ih-ch)/2*(1+clamp(p.PanY))
	return x, y, cw, ch
}

func clamp(v float64) float64 { return math.Max(-1, math.Min(1, v)) }

// PhotoSheet is the sheet printed on glossy paper: both photos, the band and
// the red light-off words of the chosen message.
func (f Frame) PhotoSheet() (*image.RGBA, error) {
	if f.Message.Number < 1 || f.Message.Number > len(Messages) {
		return nil, fmt.Errorf("no message chosen")
	}
	sheet := newSheet()
	for i, p := range []photoframe.Photo{f.Top, f.Bottom} {
		b := photoBoxes[i]
		r := box(b.y, b.h)
		if p.Image == nil {
			draw.Draw(sheet, r, image.NewUniform(color.RGBA{0xE3, 0xD7, 0xD4, 0xFF}), image.Point{}, draw.Src)
			continue
		}
		src := photoframe.ToRGBA(p.Image)
		x, y, w, h := cropRect(photoframe.Photo{Image: src, Zoom: p.Zoom, PanX: p.PanX, PanY: p.PanY}, ArtW, b.h)
		photoframe.Resample(sheet, r, src, x, y, w, h)
	}
	if err := overlay(sheet, "band.png"); err != nil {
		return nil, err
	}
	if err := overlay(sheet, fmt.Sprintf("red%d.png", f.Message.Number)); err != nil {
		return nil, err
	}
	return sheet, nil
}

// SecretSheet is the sheet printed on plain white paper, behind the photo
// sheet: only the black words, which the light shines through.
func (f Frame) SecretSheet() (*image.RGBA, error) {
	if f.Message.Number < 1 || f.Message.Number > len(Messages) {
		return nil, fmt.Errorf("no message chosen")
	}
	sheet := newSheet()
	if err := overlay(sheet, fmt.Sprintf("blk%d.png", f.Message.Number)); err != nil {
		return nil, err
	}
	return sheet, nil
}

// Preview is the photo sheet as the finished frame shows it: with the light
// on, the secret words appear in the gaps, as in the maker.
func (f Frame) Preview() (*image.RGBA, error) {
	sheet, err := f.PhotoSheet()
	if err != nil {
		return nil, err
	}
	if f.LightOn {
		if err := overlay(sheet, fmt.Sprintf("blk%d.png", f.Message.Number)); err != nil {
			return nil, err
		}
	}
	return sheet, nil
}
