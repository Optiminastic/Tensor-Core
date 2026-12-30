// Package lovecoupleframe draws the Love Couple Frame's photo page: the pink
// page behind the 3D printed hearts, with the customer's phrase, their two
// names and four photos.
//
// Everything here follows the designer's maker (tools/maker/maker.template.html
// in the product folder): the same artwork, cut from their Canva page, the same
// millimetre boxes, the same script face for the names.
package lovecoupleframe

import (
	"bytes"
	"embed"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

// The page, in millimetres: it is the whole 144 x 206 mm cut, printed at DPI.
const (
	CutW, CutH = 144.0, 206.0
	DPI        = 400.0
)

// Phrase is one of the five the customer picks from. Title is the big script
// words at the top; Subtitle the small line under it.
type Phrase struct {
	Number          int
	Title, Subtitle string
}

// Phrases are the five on the store and in the maker, in their order.
var Phrases = []Phrase{
	{1, "I love you", "More than yesterday"},
	{2, "Miss you", "Far away, close at heart"},
	{3, "My Valentine", "Today and every day"},
	{4, "Forever us", "Our story so far"},
	{5, "Two souls", "One beautiful journey"},
}

// fold keeps letters and digits, lower-cased, so "I Love You!", "i love you"
// and "ILOVEYOU" all match.
func fold(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FindPhrase reads a phrase as the order or the operator gives it: its number
// ("4"), its title ("Forever us"), its subtitle, or "4. Forever us".
func FindPhrase(text string) (Phrase, bool) {
	t := strings.TrimSpace(text)
	if t == "" {
		return Phrase{}, false
	}
	if n, err := strconv.Atoi(strings.TrimRight(t, ". ")); err == nil && n >= 1 && n <= len(Phrases) {
		return Phrases[n-1], true
	}
	f := fold(t)
	for _, p := range Phrases {
		title, sub := fold(p.Title), fold(p.Subtitle)
		if f == title || f == sub || f == strconv.Itoa(p.Number)+title ||
			f == title+sub || f == strconv.Itoa(p.Number)+title+sub {
			return p, true
		}
	}
	return Phrase{}, false
}

// Frame is one order's page.
type Frame struct {
	// Photos are the four in the store's order, photo 1 to photo 4. Photo 1
	// is the big one at the top right.
	Photos [4]photoframe.Photo
	Phrase Phrase
	// Name1 and Name2 are written as "Name1 & Name2".
	Name1, Name2 string
}

// mmBox is an area of the page in millimetres.
type mmBox struct{ x, y, w, h float64 }

// photoBoxes are where photos 1 to 4 go; drawOrder is the order they are
// drawn in, because photo 1 lies over photo 3.
var (
	photoBoxes = [4]mmBox{{64, 50, 50, 60.7}, {28, 59, 33.5, 35.5}, {28, 97, 45, 57}, {76, 113.3, 34, 40.7}}
	drawOrder  = [4]int{1, 2, 0, 3}
	topBox     = mmBox{50, 22, 46, 25}  // the phrase's script title and subtitle
	msgBox     = mmBox{50, 166, 46, 12} // the two lines under the names
	gapPatch   = mmBox{62.4, 95.5, 11.4, 16.7}
)

// Names: the largest letter size, the widest the line may be, its centre and
// baseline, and its colour - all from the maker.
const (
	nameSizeMM     = 7.6
	nameMaxWidthMM = 46.0
	nameCentreX    = 72.7
	nameBaselineY  = 162.4
	// SmallNamesMM is where the maker warns that long names print small.
	SmallNamesMM = nameSizeMM * 0.7
)

var (
	nameColour  = color.RGBA{0x7A, 0x1F, 0x1C, 0xFF}
	patchColour = color.RGBA{0xFD, 0xEA, 0xEC, 0xFF}
	heartColour = color.RGBA{0xFF, 0xFA, 0xF5, 0xFF}
	emptyPhoto  = color.RGBA{0xE3, 0xC3, 0xC7, 0xFF}
)

// The white heart between the photos: the maker's outline, 309.9 x 302.9
// units, drawn 9.4 x 9.8 mm with its corner at (69.8, 144).
const heartPath = "151.3 96 149.5 78.5 153.4 55.8 166 31 188.4 10.7 218.6 0.4 251.6 2.9 281.3 18 301.9 43.5 309.9 76 304.9 112.3 289.8 150.1 269.6 187.5 249.9 222.9 235.2 254.2 227.5 279.2 225.7 295.8 226.6 302.9 217.8 291.6 200.9 278.4 173.9 263.9 138.9 249.4 99.6 234.6 61.2 217.4 29.1 195.7 7.7 168.2 0 136.3 6.4 103.9 25.3 76.4 52.7 58.7 83.3 53.6 111.8 60.2 133.7 74 146.7 88.2"

const (
	heartX, heartY = 69.8, 144.0
	heartW, heartH = 9.4, 9.8
	heartUnitsW    = 309.9
	heartUnitsH    = 302.9
)

//go:embed assets/*.png assets/GreatVibes.ttf
var assets embed.FS

var (
	artMu    sync.Mutex
	artCache = map[string]*image.RGBA{}
	fontOnce sync.Once
	nameFont *sfnt.Font
	fontErr  error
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
	out := image.NewRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
	xdraw.Draw(out, out.Bounds(), img, img.Bounds().Min, xdraw.Src)
	artCache[name] = out
	return out, nil
}

func namesFont() (*sfnt.Font, error) {
	fontOnce.Do(func() {
		data, err := assets.ReadFile("assets/GreatVibes.ttf")
		if err != nil {
			fontErr = err
			return
		}
		nameFont, fontErr = opentype.Parse(data)
	})
	return nameFont, fontErr
}

func px(mm float64) int { return int(math.Round(mm * DPI / 25.4)) }

func (b mmBox) rect() image.Rectangle {
	return image.Rect(px(b.x), px(b.y), px(b.x+b.w), px(b.y+b.h))
}

// placeArt draws an artwork scaled into a box, keeping its transparency.
func placeArt(page *image.RGBA, name string, b image.Rectangle) error {
	img, err := art(name)
	if err != nil {
		return err
	}
	xdraw.CatmullRom.Scale(page, b, img, img.Bounds(), xdraw.Over, nil)
	return nil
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

// TitleCase writes a name the way the page shows it: "TUSHAR" and "tushar"
// both become "Tushar". The store's form sends names in capitals, and a
// script face in capitals cannot be read.
func TitleCase(name string) string {
	words := strings.Fields(name)
	for i, w := range words {
		r := []rune(strings.ToLower(w))
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

// NamesLine is the line printed under the photos.
func (f Frame) NamesLine() string {
	var parts []string
	for _, n := range []string{f.Name1, f.Name2} {
		if t := TitleCase(n); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " & ")
}

// NameSizeMM is the letter size the names are printed at: the maker's 7.6 mm,
// smaller when the line would be wider than 46 mm.
func (f Frame) NameSizeMM() (float64, error) {
	fnt, err := namesFont()
	if err != nil {
		return 0, err
	}
	const probe = 100.0
	face, err := opentype.NewFace(fnt, &opentype.FaceOptions{Size: probe, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return 0, err
	}
	defer face.Close()
	line := f.NamesLine()
	if line == "" {
		line = "x"
	}
	w := float64(font.MeasureString(face, line)) / 64 / probe // in em
	return math.Min(nameSizeMM, nameMaxWidthMM/w), nil
}

// Page is the photo page at DPI, the whole 144 x 206 mm cut.
func (f Frame) Page() (*image.RGBA, error) {
	if f.Phrase.Number < 1 || f.Phrase.Number > len(Phrases) {
		return nil, fmt.Errorf("no phrase chosen")
	}
	page := image.NewRGBA(image.Rect(0, 0, px(CutW), px(CutH)))
	xdraw.Draw(page, page.Bounds(), image.White, image.Point{}, xdraw.Src)
	if err := placeArt(page, "bg.png", page.Bounds()); err != nil {
		return nil, err
	}
	if err := placeArt(page, fmt.Sprintf("top%d.png", f.Phrase.Number), topBox.rect()); err != nil {
		return nil, err
	}
	if err := placeArt(page, fmt.Sprintf("msg%d.png", f.Phrase.Number), msgBox.rect()); err != nil {
		return nil, err
	}
	for _, i := range drawOrder {
		if i == 0 {
			// The pink patch the maker lays under the big photo's corner.
			xdraw.Draw(page, gapPatch.rect(), image.NewUniform(patchColour), image.Point{}, xdraw.Src)
		}
		b, p := photoBoxes[i], f.Photos[i]
		r := b.rect()
		if p.Image == nil {
			xdraw.Draw(page, r, image.NewUniform(emptyPhoto), image.Point{}, xdraw.Src)
			continue
		}
		src := photoframe.ToRGBA(p.Image)
		x, y, w, h := cropRect(photoframe.Photo{Image: src, Zoom: p.Zoom, PanX: p.PanX, PanY: p.PanY}, b.w, b.h)
		photoframe.Resample(page, r, src, x, y, w, h)
	}
	drawHeart(page)
	if err := f.drawNames(page); err != nil {
		return nil, err
	}
	return page, nil
}

// drawHeart fills the small white heart between the photos.
func drawHeart(page *image.RGBA) {
	nums := strings.Fields(heartPath)
	k := DPI / 25.4
	ox, oy := heartX*k, heartY*k
	sx, sy := heartW*k/heartUnitsW, heartH*k/heartUnitsH
	r := image.Rect(int(ox)-1, int(oy)-1, int(math.Ceil(ox+heartW*k))+1, int(math.Ceil(oy+heartH*k))+1)
	z := vector.NewRasterizer(r.Dx(), r.Dy())
	for i := 0; i+1 < len(nums); i += 2 {
		ux, _ := strconv.ParseFloat(nums[i], 64)
		uy, _ := strconv.ParseFloat(nums[i+1], 64)
		x, y := float32(ox+ux*sx-float64(r.Min.X)), float32(oy+uy*sy-float64(r.Min.Y))
		if i == 0 {
			z.MoveTo(x, y)
		} else {
			z.LineTo(x, y)
		}
	}
	z.ClosePath()
	z.Draw(page, r, image.NewUniform(heartColour), image.Point{})
}

// drawNames writes "Name1 & Name2" in the script face, centred.
func (f Frame) drawNames(page *image.RGBA) error {
	line := f.NamesLine()
	if line == "" {
		return nil
	}
	sizeMM, err := f.NameSizeMM()
	if err != nil {
		return err
	}
	fnt, err := namesFont()
	if err != nil {
		return err
	}
	k := DPI / 25.4
	face, err := opentype.NewFace(fnt, &opentype.FaceOptions{Size: sizeMM * k, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return err
	}
	defer face.Close()
	w := float64(font.MeasureString(face, line)) / 64
	d := font.Drawer{
		Dst: page, Src: image.NewUniform(nameColour), Face: face,
		Dot: fixed.Point26_6{X: fixed.Int26_6((nameCentreX*k - w/2) * 64), Y: fixed.Int26_6(nameBaselineY * k * 64)},
	}
	d.DrawString(line)
	return nil
}

// Quality is how well a photo will print in its box, by the maker's rule:
// pixels of the photo per millimetre of the box.
type Quality string

const (
	QualitySharp  Quality = "sharp"  // 10 px/mm or more
	QualitySoft   Quality = "soft"   // 6 to 10: may print a little soft
	QualityBlurry Quality = "blurry" // under 6: will print blurry
	QualityNone   Quality = "none"   // no photo
)

// PhotoQuality is Quality for each of the four photos, as they are cropped.
func (f Frame) PhotoQuality() [4]Quality {
	var out [4]Quality
	for i, p := range f.Photos {
		if p.Image == nil {
			out[i] = QualityNone
			continue
		}
		_, _, cw, _ := cropRect(p, photoBoxes[i].w, photoBoxes[i].h)
		switch q := cw / photoBoxes[i].w; {
		case q >= 10:
			out[i] = QualitySharp
		case q >= 6:
			out[i] = QualitySoft
		default:
			out[i] = QualityBlurry
		}
	}
	return out
}
