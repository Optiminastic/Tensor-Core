// Package memoryroll draws the Memory Roll's two prints: the film strip with
// the couple's photos, which pulls out of the can, and the sticker round the
// can. It follows the designer's maker (tools/maker_src/maker.template.html in
// the product folder) measure for measure.
package memoryroll

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"unicode"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

// A roll holds 4 photos, and up to 4 more.
const (
	MinPhotos = 4
	MaxPhotos = 8
	// DPI is the print resolution, the maker's.
	DPI = 300.0
)

// DefaultEnd is the words on the last frame when the order gives none.
const DefaultEnd = "To be continued…"

// Roll is one order's Memory Roll.
type Roll struct {
	Edition      Edition
	Name1, Name2 string
	// Capitals prints the names in bold capitals instead of the script.
	Capitals bool
	// Photos are 4 to 8, in order along the strip.
	Photos []photoframe.Photo
	// Captions are optional words under each photo; End the last frame's.
	Captions []string
	End      string
}

// Title writes a name the maker's way: "TUSHAR" and "tushar" become
// "Tushar", "anne-marie" becomes "Anne-Marie".
func Title(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	out := []rune(s)
	for i, ch := range out {
		if i == 0 || strings.ContainsRune(" -'’.", out[i-1]) {
			out[i] = unicode.ToUpper(ch)
		}
	}
	return string(out)
}

func (r Roll) name(i int) string {
	n := []string{r.Name1, r.Name2}[i]
	n = strings.Join(strings.Fields(n), " ")
	if n == "" {
		return "Name"
	}
	if r.Capitals {
		return strings.ToUpper(n)
	}
	return Title(n)
}

// Check says what is wrong with the roll, or "" when it can be printed.
func (r Roll) Check() string {
	switch {
	case r.Edition.Key == "":
		return "Choose the colour of the can: Red, Pink or Golden."
	case strings.TrimSpace(r.Name1) == "" || strings.TrimSpace(r.Name2) == "":
		return "Enter both names."
	case len(r.Photos) < MinPhotos || len(r.Photos) > MaxPhotos:
		return fmt.Sprintf("A Memory Roll has %d to %d photos, not %d.", MinPhotos, MaxPhotos, len(r.Photos))
	}
	for i, p := range r.Photos {
		if p.Image == nil {
			return fmt.Sprintf("There is no photo %d.", i+1)
		}
	}
	return ""
}

// The strip, in mm: 54 wide; frames 50 x 38 every 54 mm, after a 60 mm lead
// (the PULL end) and before a 30 mm tail (tucked into the spool).
const (
	stripW     = 54.0
	frameW     = 50.0
	frameH     = 38.0
	framePitch = 54.0
	stripLead  = 60.0
	stripTail  = 30.0
	frameY     = 7.0
)

// StripLength is the strip's length in mm: one frame per photo and the end frame.
func (r Roll) StripLength() float64 {
	return stripLead + float64(len(r.Photos)+1)*framePitch + stripTail
}

// cropRect is the maker's crop: the 50 x 38 frame's shape out of the photo,
// zoomed, and placed by pan (-1 .. 1, centre 0).
func cropRect(p photoframe.Photo) (x, y, w, h float64) {
	b := p.Image.Bounds()
	iw, ih := float64(b.Dx()), float64(b.Dy())
	k := frameW / frameH
	w = math.Min(iw, ih*k) / math.Max(1, p.Zoom)
	h = w / k
	px := (math.Max(-1, math.Min(1, p.PanX)) + 1) / 2
	py := (math.Max(-1, math.Min(1, p.PanY)) + 1) / 2
	return float64(b.Min.X) + (iw-w)*px, float64(b.Min.Y) + (ih-h)*py, w, h
}

// SharpEnough is the maker's test: under 150 dpi in its frame, a photo may
// print blurry.
func SharpEnough(p photoframe.Photo) bool {
	if p.Image == nil {
		return false
	}
	_, _, w, _ := cropRect(p)
	return w/(frameW/25.4) >= 150
}

// drawStrip draws the whole strip, lying down, PULL end on the left.
func (r Roll) drawStrip(c *canvas) error {
	n, L := len(r.Photos), r.StripLength()
	who := r.name(0) + " ♥ " + r.name(1)
	c.box(0, 0, L, stripW, hex("#1A1416"))
	holes := newPath()
	for x := 3.0; x < L-2; x += 7.1 {
		for _, y := range []float64{1.6, 49.6} {
			holes.roundRect(x, y, 4.2, 2.8, [4]float64{0.7, 0.7, 0.7, 0.7}, false)
		}
	}
	c.fillColour(holes, hex("#F4EEE2"))
	if err := c.text("PULL", 46, 38.9, 5.2, sansBold, hex("#E2B04F"), textOpts{align: "center"}); err != nil {
		return err
	}
	if err := c.text("our story →", 46, 43.9, 2.6, sansBold, hex("#F4EEE2"), textOpts{align: "center"}); err != nil {
		return err
	}
	for i := 0; i <= n; i++ {
		x := stripLead + float64(i)*framePitch + 2
		if err := r.drawFrame(c, i, x, who); err != nil {
			return err
		}
	}
	c.dashedRect(L-30, 7, 28, 40, 1, 0.3, hex("#777777"))
	return c.text("tuck into spool", L-16, 28, 2.2, sans, hex("#AAAAAA"), textOpts{align: "center"})
}

// drawFrame draws frame i (a photo, or the end frame after the last photo)
// with its number and the strip's edge print.
func (r Roll) drawFrame(c *canvas, i int, x float64, who string) error {
	n := len(r.Photos)
	clip := newPath()
	clip.roundRect(x, frameY, frameW, frameH, [4]float64{1.2, 1.2, 1.2, 1.2}, false)
	if i < n {
		c.photo(clip, r.Photos[i], x, frameY)
	} else if err := r.drawEndFrame(c, clip, x, who); err != nil {
		return err
	}
	mark := "▶♥"
	if i < n {
		mark = fmt.Sprintf("▶%d", i+1)
	}
	if err := c.text(mark, x+0.5, 47.9, 2.4, monoBold, hex("#F28C28"), textOpts{}); err != nil {
		return err
	}
	if i < n && i < len(r.Captions) && strings.TrimSpace(r.Captions[i]) != "" {
		if err := c.text(strings.TrimSpace(r.Captions[i]), x+6, 47.9, 2.3, sansBold, hex("#F4EEE2"), textOpts{max: 43}); err != nil {
			return err
		}
	}
	return c.text("LOVE 143 · "+strings.ToUpper(who), x+50, 6.35, 1.7, mono, hex("#F28C28"), textOpts{align: "right", max: 48})
}

// drawEndFrame is the last frame: a heart, the end words and the names.
func (r Roll) drawEndFrame(c *canvas, clip *path, x float64, who string) error {
	c.fillColour(clip, cream)
	c.heart(x+25, 16, 0.7, hex("#B3202B"), 0)
	end := strings.TrimSpace(r.End)
	if end == "" {
		end = DefaultEnd
	}
	ink := hex("#3A1D22")
	if err := c.endWords(end, x+25, ink); err != nil {
		return err
	}
	if err := c.text("Still choosing you, every day.", x+25, 36.5, 2.8, sans, ink, textOpts{align: "center"}); err != nil {
		return err
	}
	return c.text(who, x+25, 41.5, 2.3, sans, hex("#8A6A5A"), textOpts{align: "center", max: 44})
}

// photo fills a frame with the photo's crop, clipped to the frame's corners.
func (c *canvas) photo(clip *path, p photoframe.Photo, x, y float64) {
	src := photoframe.ToRGBA(p.Image)
	sx, sy, sw, sh := cropRect(photoframe.Photo{Image: src, Zoom: p.Zoom, PanX: p.PanX, PanY: p.PanY})
	r := image.Rect(int(math.Round(x*c.k)), int(math.Round(y*c.k)),
		int(math.Round((x+frameW)*c.k)), int(math.Round((y+frameH)*c.k)))
	scaled := image.NewRGBA(r)
	photoframe.Resample(scaled, r, src, sx, sy, sw, sh)
	c.fill(clip, scaled)
}

// piece is one length of the strip as printed: from a to b mm along it.
type piece struct{ a, b float64 }

// pieces cuts the strip to fit a page room mm long: cuts fall between frames,
// each piece but the last keeps a 5 mm glue flap, and the last is never only
// the tuck-in end.
func (r Roll) pieces(room float64) []piece {
	L := r.StripLength()
	var out []piece
	a := 0.0
	for L-a > room {
		b := stripLead + math.Floor((a+room-5-stripLead)/framePitch)*framePitch
		if L-b < stripTail+framePitch {
			b -= framePitch
		}
		out = append(out, piece{a, b + 5})
		a = b
	}
	return append(out, piece{a, L})
}

// endWords writes the last frame's words, 5 mm high in the 44 mm the frame
// allows. A long message from the customer ("THIS IS MY JOURNEY TOWARDS
// 2027") would shrink to an unreadable size on one line, so when it would
// fall below 3.6 mm it goes on two lines, split at the space nearest the
// middle.
func (c *canvas) endWords(end string, x float64, ink color.Color) error {
	const size, room, least, two = 5.0, 44.0, 3.6, 4.2
	if err := loadFonts(); err != nil {
		return err
	}
	words := strings.Fields(end)
	if c.width(end, size) <= room*size/least || len(words) < 2 {
		return c.text(end, x, 29.5, size, serifItalic, ink, textOpts{align: "center", max: room})
	}
	best, bestGap, half, at := 1, math.MaxFloat64, float64(len([]rune(end)))/2, 0
	for i := 1; i < len(words); i++ {
		at += len([]rune(words[i-1])) + 1
		if gap := math.Abs(float64(at) - half); gap < bestGap {
			best, bestGap = i, gap
		}
	}
	first, second := strings.Join(words[:best], " "), strings.Join(words[best:], " ")
	sz := two
	if w := math.Max(c.width(first, two), c.width(second, two)); w > room {
		sz *= room / w
	}
	if err := c.text(first, x, 27.2, sz, serifItalic, ink, textOpts{align: "center"}); err != nil {
		return err
	}
	return c.text(second, x, 27.2+sz*1.15, sz, serifItalic, ink, textOpts{align: "center"})
}

// width is how wide s sets in the end frame's face, in mm.
func (c *canvas) width(s string, size float64) float64 {
	_, w, closeAll := c.layout(s, size, serifItalic, 0)
	closeAll()
	return w
}
