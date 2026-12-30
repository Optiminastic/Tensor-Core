package memoryroll

import (
	"embed"
	"fmt"
	"image"
	"image/color"
	"math"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// The maker's faces and the free fonts that stand in for them on the server:
// Georgia is Gelasio, Arial (and Arial Black) is Arimo, Consolas is Cousine.
// Great Vibes is the designer's own script.
type face int

const (
	serif face = iota
	serifItalic
	serifBold
	script
	sans
	sansBold
	mono
	monoBold
)

var faceFiles = map[face]string{
	serif:       "gelasio-400-normal.ttf",
	serifItalic: "gelasio-400-italic.ttf",
	serifBold:   "gelasio-700-normal.ttf",
	script:      "GreatVibes.ttf",
	sans:        "arimo-400-normal.ttf",
	sansBold:    "arimo-700-normal.ttf",
	mono:        "cousine-400-normal.ttf",
	monoBold:    "cousine-700-normal.ttf",
}

//go:embed assets/*.ttf
var fontFiles embed.FS

var (
	fontsOnce sync.Once
	fonts     map[face]*sfnt.Font
	fallback  *sfnt.Font
	fontsErr  error
)

func loadFonts() error {
	fontsOnce.Do(func() {
		fonts = map[face]*sfnt.Font{}
		for f, name := range faceFiles {
			data, err := fontFiles.ReadFile("assets/" + name)
			if err != nil {
				fontsErr = fmt.Errorf("missing font %s", name)
				return
			}
			if fonts[f], err = opentype.Parse(data); err != nil {
				fontsErr = fmt.Errorf("font %s: %w", name, err)
				return
			}
		}
		// Arrows and other signs the Latin-only files leave out.
		fallback, fontsErr = opentype.Parse(goregular.TTF)
	})
	return fontsErr
}

// textOpts are the maker's text() options: alignment, letter spacing (mm),
// the widest the text may be (mm, it shrinks to fit) and a turn of -90 deg.
type textOpts struct {
	align  string // "", "left", "center", "right"
	ls     float64
	max    float64
	rotate bool // reads bottom to top, as the maker's rot: -PI/2
}

// glyphRun is one character as it will be drawn.
type glyphRun struct {
	r     rune
	face  font.Face // nil for a sign drawn as a shape
	adv   float64   // mm
	shape rune
}

// text draws s with its baseline at y mm, like the maker's text().
func (c *canvas) text(s string, x, y, size float64, f face, col color.Color, o textOpts) error {
	if err := loadFonts(); err != nil {
		return err
	}
	runs, width, closeAll := c.layout(s, size, f, o.ls)
	if o.max > 0 && width > o.max {
		closeAll()
		k := o.max / width
		size, o.ls = size*k, o.ls*k
		runs, width, closeAll = c.layout(s, size, f, o.ls)
	}
	defer closeAll()
	start := 0.0
	switch o.align {
	case "center":
		start = -width / 2
	case "right":
		start = -width
	}
	if !o.rotate {
		c.drawRuns(runs, x+start, y, size, col, o.ls)
		return nil
	}
	// Draw it level on a scrap canvas, then turn it a quarter left.
	pad := size
	tmp := &canvas{img: image.NewRGBA(image.Rect(0, 0,
		int(math.Ceil((width+2*pad)*c.k)), int(math.Ceil(3*size*c.k)))), k: c.k}
	tx, ty := pad-start, 2*size // the anchor; the text itself starts at pad
	tmp.drawRuns(runs, tx+start, ty, size, col, o.ls)
	ax, ay := tx*c.k, ty*c.k
	b := tmp.img.Bounds()
	for py := 0; py < b.Dy(); py++ {
		for px := 0; px < b.Dx(); px++ {
			src := tmp.img.RGBAAt(px, py)
			if src.A == 0 {
				continue
			}
			u, v := float64(px)-ax, float64(py)-ay
			X, Y := int(math.Round(x*c.k+v)), int(math.Round(y*c.k-u))
			if !(image.Pt(X, Y).In(c.img.Bounds())) {
				continue
			}
			blend(c.img, X, Y, src)
		}
	}
	return nil
}

// layout picks a face for every character and measures the line in mm.
func (c *canvas) layout(s string, size float64, f face, ls float64) ([]glyphRun, float64, func()) {
	px := size * c.k
	main, _ := opentype.NewFace(fonts[f], &opentype.FaceOptions{Size: px, DPI: 72, Hinting: font.HintingNone})
	back, _ := opentype.NewFace(fallback, &opentype.FaceOptions{Size: px, DPI: 72, Hinting: font.HintingNone})
	closeAll := func() { main.Close(); back.Close() }
	var runs []glyphRun
	width := 0.0
	for _, r := range s {
		g := glyphRun{r: r}
		switch r {
		case '♥', '▶':
			g.shape, g.adv = r, size*0.8
		default:
			fc := main
			if idx, err := fonts[f].GlyphIndex(nil, r); err != nil || idx == 0 {
				fc = back
			}
			a, _ := fc.GlyphAdvance(r)
			g.face, g.adv = fc, float64(a)/64/c.k
		}
		runs = append(runs, g)
		width += g.adv + ls
	}
	return runs, width, closeAll
}

func (c *canvas) drawRuns(runs []glyphRun, x, y, size float64, col color.Color, ls float64) {
	src := image.NewUniform(col)
	for _, g := range runs {
		switch {
		case g.shape == '♥':
			c.heart(x+g.adv/2, y-size*0.3, size*0.075, col, 0)
		case g.shape == '▶':
			p := newPath()
			p.moveTo(x+size*0.08, y-size*0.68)
			p.lineTo(x+size*0.72, y-size*0.35)
			p.lineTo(x+size*0.08, y-size*0.02)
			p.close()
			c.fillColour(p, col)
		default:
			d := font.Drawer{Dst: c.img, Src: src, Face: g.face,
				Dot: fixed.Point26_6{X: fixed.Int26_6(x * c.k * 64), Y: fixed.Int26_6(y * c.k * 64)}}
			d.DrawString(string(g.r))
		}
		x += g.adv + ls
	}
}

// blend lays a pixel over the page.
func blend(dst *image.RGBA, x, y int, s color.RGBA) {
	d := dst.RGBAAt(x, y)
	a := uint32(s.A)
	mix := func(sc, dc uint8) uint8 { return uint8((uint32(sc)*255 + uint32(dc)*(255-a)) / 255) }
	// s is premultiplied: its channels already carry its alpha.
	dst.SetRGBA(x, y, color.RGBA{mix(s.R, d.R), mix(s.G, d.G), mix(s.B, d.B), 255})
}

// place lays an image over the page with its top left at (x, y) mm.
func (c *canvas) place(img image.Image, x, y float64) {
	at := image.Pt(int(math.Round(x*c.k)), int(math.Round(y*c.k)))
	xdraw.Draw(c.img, img.Bounds().Sub(img.Bounds().Min).Add(at), img, img.Bounds().Min, xdraw.Over)
}
