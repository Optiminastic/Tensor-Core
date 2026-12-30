package memoryroll

import (
	"fmt"
	"image/color"
	"strings"
)

// Edition is one colour of the can, with the sticker's colours for it, as
// the designer's maker (tools/maker_src/maker.template.html) defines them.
type Edition struct {
	Key, Name, Lids, Tab string
	bg, pat, line        string
	p0, p1, ring, name   string
	top, heart, tag      string
	side                 string
}

// Editions are the three cans, in the store's swatch order: Option 1 is red,
// 2 pink, 3 golden.
var Editions = []Edition{
	{Key: "red", Name: "Red", Lids: "pink", Tab: "gold",
		bg: "#C4222E", pat: "#A81826", line: "#E0AE4A", p0: "#FAD2D9", p1: "#F2ABBB", ring: "#E0AE4A",
		name: "#A5152A", top: "#A5152A", heart: "#C4222E", tag: "#8E1226", side: "#FFF0E4"},
	{Key: "pink", Name: "Pink", Lids: "red", Tab: "gold",
		bg: "#ED8FA8", pat: "#F7B9C8", line: "#B8152F", p0: "#C4222E", p1: "#8E1026", ring: "#E0AE4A",
		name: "#FFF4E8", top: "#FFF4E8", heart: "#E0AE4A", tag: "#F6B5C2", side: "#7E1C2E"},
	{Key: "golden", Name: "Golden", Lids: "black", Tab: "black",
		bg: "#E0A83C", pat: "#C58C28", line: "#1A1315", p0: "#2A2022", p1: "#100E0E", ring: "#E0AE4A",
		name: "#F3C560", top: "#FBE6B4", heart: "#E0A83C", tag: "#E0AE4A", side: "#3B220A"},
}

// FindEdition reads the colour as the store or the operator gives it: "Red",
// "golden", "Gold", or the swatch "Option 1" to "Option 3".
func FindEdition(text string) (Edition, bool) {
	t := strings.ToLower(strings.TrimSpace(text))
	t = strings.TrimSpace(strings.TrimPrefix(t, "option"))
	switch t {
	case "1", "red":
		return Editions[0], true
	case "2", "pink":
		return Editions[1], true
	case "3", "golden", "gold":
		return Editions[2], true
	}
	return Edition{}, false
}

// The sticker, 126.5 x 74 mm (positions measured from the final Canva design).
const (
	StickerW, StickerH = 126.5, 74.0
)

// drawSticker draws the can's sticker with its top left at (0, 0) of c.
func (r Roll) drawSticker(c *canvas) error {
	a, b, n, e, X := r.name(0), r.name(1), len(r.Photos), r.Edition, 63.25
	c.box(0, 0, StickerW, StickerH, hex(e.bg))
	clear := func(x, y float64) bool { // no hearts behind the words
		return y > 6 && y < 67.4 && ((x > 1.8 && x < 32.4) || (x > 94 && x < 124.6))
	}
	for j := 0; j < 10; j++ {
		for i := 0; i < 17; i++ {
			x, y := 1.1+float64(i)*8.02, 2.4+float64(j)*8.02
			if !clear(x, y) {
				c.heart(x, y, 0.13, hex(e.pat), 0)
			}
			if !clear(x+3.95, y+4) {
				c.heart(x+3.95, y+4, 0.11, hex(e.pat), -0.24)
			}
		}
	}
	c.box(0, 1.9, StickerW, 0.6, hex(e.line))
	c.box(0, 71.55, StickerW, 0.6, hex(e.line))
	panel := newPath()
	panel.roundRect(35.2, 5.07, 91.3-35.2, 68.95-5.07, [4]float64{14, 14, 4, 4}, false)
	c.fill(panel, c.gradient(hex(e.p0), hex(e.p1), 5, 69))
	c.strokeRoundRect(36.8, 6.68, 89.7-36.8, 67.35-6.68, [4]float64{12.4, 12.4, 2.5, 2.5}, 0.4, hex(e.ring))

	steps := []func() error{
		func() error {
			return c.text("A love story of", X, 14.25, 3.02, serifItalic, hex(e.top), textOpts{align: "center", ls: 0.2})
		},
		func() error { return r.drawNames(c, a, b, X) },
		func() error { c.box(45.2, 54.2, 36.1, 0.5, hex(e.ring)); return nil },
		func() error {
			return c.text("You & me", X, 59.2, 2.65, serif, hex(e.tag), textOpts{align: "center", ls: 0.39})
		},
		func() error {
			return c.text("in every frame", X, 62.45, 2.65, serif, hex(e.tag), textOpts{align: "center", ls: 0.39})
		},
		func() error { return r.drawStickerLeft(c) },
		func() error { return r.drawStickerRight(c, a, b, n) },
	}
	for _, s := range steps {
		if err := s(); err != nil {
			return err
		}
	}
	return nil
}

// drawNames writes the two names with the heart between them: in the script
// face, or in bold serif capitals when the names are in capitals.
func (r Roll) drawNames(c *canvas, a, b string, X float64) error {
	e := r.Edition
	f, size, ls, y1, y2 := script, 13.2, 0.0, 27.1, 46.4
	if r.Capitals {
		f, size, ls, y1, y2 = serifBold, 8.6, 0.5, 25.6, 44.4
	}
	o := textOpts{align: "center", ls: ls, max: 46}
	if err := c.text(a, X, y1, size, f, hex(e.name), o); err != nil {
		return err
	}
	c.heart(X, 32.75, 0.5, hex(e.heart), 0)
	return c.text(b, X, y2, size, f, hex(e.name), o)
}

// drawStickerLeft is the "how to" column.
func (r Roll) drawStickerLeft(c *canvas) error {
	side := hex(r.Edition.side)
	if err := c.text("PULL TO RELIVE US", 3.77, 13.55, 2.22, serifBold, side, textOpts{max: 29}); err != nil {
		return err
	}
	c.box(3.6, 16.1, 12, 0.4, side)
	for _, l := range []struct {
		s    string
		x, y float64
	}{
		{"1 · Pull the little tab", 3.77, 22.6}, {"2 · Watch our moments unroll", 3.77, 28.7},
		{"3 · Turn the top to roll us home", 3.77, 34.6}, {"just like we always do", 7.2, 37.75},
	} {
		if err := c.text(l.s, l.x, l.y, 2.17, serif, side, textOpts{max: 30.4}); err != nil {
			return err
		}
	}
	if err := c.text("Handle with love", 3.77, 52.5, 5.55, script, side, textOpts{max: 28}); err != nil {
		return err
	}
	return c.text("Fragile · full of you and me", 3.77, 59.25, 2.25, serifItalic, side, textOpts{max: 27})
}

// drawStickerRight is the "edition" column: the number of moments, 143 and
// the two names in small capitals.
func (r Roll) drawStickerRight(c *canvas, a, b string, n int) error {
	side := hex(r.Edition.side)
	lines := []struct {
		s          string
		x, y, size float64
		f          face
		o          textOpts
	}{
		{"VALENTINE’S EDITION", 95.8, 13.95, 2.3, serifBold, textOpts{max: 27.4}},
		{fmt.Sprintf("%d moments of us", n), 95.8, 22.5, 2.17, serif, textOpts{}},
		{"Expires: never", 95.8, 28.3, 2.17, serif, textOpts{}},
		{"Developed in love", 95.8, 34.1, 2.17, serif, textOpts{}},
		{"143", 95, 45.25, 9.8, serifBold, textOpts{max: 16.8}},
		{"I love you,", 114.35, 42.55, 2, serifItalic, textOpts{max: 9.9}},
		{"in numbers", 114.35, 45.3, 2, serifItalic, textOpts{max: 9.9}},
		{strings.ToUpper(a + " ♥ " + b), 109, 52.7, 1.95, serif, textOpts{align: "center", max: 27}},
	}
	for _, l := range lines {
		if l.s == "VALENTINE’S EDITION" {
			c.box(95.8, 16.1, 12, 0.4, side)
		}
		if err := c.text(l.s, l.x, l.y, l.size, l.f, side, l.o); err != nil {
			return err
		}
	}
	for i := 0; i < 8; i++ {
		s := 0.32
		if i%2 == 1 {
			s = 0.24
		}
		c.heart(97.35+float64(i)*3.41, 57.85, s, side, 0)
	}
	return nil
}

var cream = color.RGBA{0xFF, 0xF4, 0xE8, 0xFF}
