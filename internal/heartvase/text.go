package heartvase

import (
	"embed"
	"fmt"
	"image"
	"image/color"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// Great Vibes and Poppins, both SIL OFL, the files from the maker's fonts.
//
//go:embed assets/*.ttf
var fontFiles embed.FS

var (
	fontsMu sync.Mutex
	fonts   = map[string]*sfnt.Font{}
)

func loadFont(name string) (*sfnt.Font, error) {
	fontsMu.Lock()
	defer fontsMu.Unlock()
	if f, ok := fonts[name]; ok {
		return f, nil
	}
	data, err := fontFiles.ReadFile("assets/" + name)
	if err != nil {
		return nil, fmt.Errorf("missing font %s", name)
	}
	f, err := opentype.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("font %s: %w", name, err)
	}
	fonts[name] = f
	return f, nil
}

// drawLine sets one line centred on the visible part of the card, shrunk to
// fit its width as the maker's fitText does.
func drawLine(img *image.RGBA, k float64, s string, l textLine) error {
	f, err := loadFont(l.file)
	if err != nil {
		return err
	}
	size, spacing := l.size, l.spacing
	width := measure(f, s, size*k, l) / k
	if width > textMaxW {
		scale := textMaxW / width
		size, spacing = size*scale, spacing*scale
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size * k, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return err
	}
	defer face.Close()
	l.spacing = spacing
	width = measure(f, s, size*k, l) / k
	// The maker sets textBaseline "middle": y is the middle of the em box.
	m := face.Metrics()
	baseline := l.y*k + float64(m.Ascent-m.Descent)/64/2
	d := font.Drawer{Dst: img, Src: image.NewUniform(l.colour), Face: face}
	x := (textCX - width/2) * k
	prev := rune(-1)
	for _, r := range s {
		if l.kern && prev >= 0 {
			x += float64(face.Kern(prev, r)) / 64
		}
		d.Dot = fixed.Point26_6{X: fixed.Int26_6(x * 64), Y: fixed.Int26_6(baseline * 64)}
		d.DrawString(string(r))
		a, _ := face.GlyphAdvance(r)
		x += float64(a)/64 + spacing*k
		prev = r
	}
	return nil
}

// measure is the line's width in pixels at sizePx, spacing included.
func measure(f *sfnt.Font, s string, sizePx float64, l textLine) float64 {
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: sizePx, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return 0
	}
	defer face.Close()
	k := sizePx / l.size
	w, n := 0.0, 0
	prev := rune(-1)
	for _, r := range s {
		if l.kern && prev >= 0 {
			w += float64(face.Kern(prev, r)) / 64
		}
		a, _ := face.GlyphAdvance(r)
		w += float64(a) / 64
		prev, n = r, n+1
	}
	if n > 1 {
		w += l.spacing * k * float64(n-1)
	}
	return w
}

// dot lays an anti-aliased round dot of radius r px centred on (cx, cy) px.
func dot(img *image.RGBA, cx, cy, r float64, c color.RGBA) {
	for y := int(cy - r - 1); y <= int(cy+r+1); y++ {
		for x := int(cx - r - 1); x <= int(cx+r+1); x++ {
			if !image.Pt(x, y).In(img.Bounds()) {
				continue
			}
			// Coverage from 4 x 4 samples in the pixel.
			hit := 0
			for sy := 0; sy < 4; sy++ {
				for sx := 0; sx < 4; sx++ {
					dx := float64(x) + (float64(sx)+0.5)/4 - cx
					dy := float64(y) + (float64(sy)+0.5)/4 - cy
					if dx*dx+dy*dy <= r*r {
						hit++
					}
				}
			}
			if hit == 0 {
				continue
			}
			a := uint32(hit) * 255 / 16
			d := img.RGBAAt(x, y)
			mix := func(s, t uint8) uint8 { return uint8((uint32(s)*a + uint32(t)*(255-a)) / 255) }
			img.SetRGBA(x, y, color.RGBA{mix(c.R, d.R), mix(c.G, d.G), mix(c.B, d.B), 255})
		}
	}
}
