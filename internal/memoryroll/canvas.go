package memoryroll

import (
	"image"
	"image/color"
	"math"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/vector"
)

// canvas draws in millimetres onto an image at k pixels per millimetre, the
// way the designer's maker draws onto an HTML canvas scaled to mm.
type canvas struct {
	img *image.RGBA
	k   float64
}

func newCanvas(wMM, hMM, dpi float64, bg color.Color) *canvas {
	k := dpi / 25.4
	img := image.NewRGBA(image.Rect(0, 0, int(math.Round(wMM*k)), int(math.Round(hMM*k))))
	xdraw.Draw(img, img.Bounds(), image.NewUniform(bg), image.Point{}, xdraw.Src)
	return &canvas{img: img, k: k}
}

// path is a closed outline in millimetres, built like a canvas path.
type path struct {
	ops  []pathOp
	minX float64
	minY float64
	maxX float64
	maxY float64
}

type pathOp struct {
	kind byte // 'M', 'L', 'C', 'Z'
	pts  [3][2]float64
}

func newPath() *path {
	return &path{minX: math.Inf(1), minY: math.Inf(1), maxX: math.Inf(-1), maxY: math.Inf(-1)}
}

func (p *path) grow(x, y float64) {
	p.minX, p.minY = math.Min(p.minX, x), math.Min(p.minY, y)
	p.maxX, p.maxY = math.Max(p.maxX, x), math.Max(p.maxY, y)
}

func (p *path) moveTo(x, y float64) {
	p.ops = append(p.ops, pathOp{kind: 'M', pts: [3][2]float64{{x, y}}})
	p.grow(x, y)
}

func (p *path) lineTo(x, y float64) {
	p.ops = append(p.ops, pathOp{kind: 'L', pts: [3][2]float64{{x, y}}})
	p.grow(x, y)
}

func (p *path) cubeTo(x1, y1, x2, y2, x, y float64) {
	p.ops = append(p.ops, pathOp{kind: 'C', pts: [3][2]float64{{x1, y1}, {x2, y2}, {x, y}}})
	p.grow(x1, y1)
	p.grow(x2, y2)
	p.grow(x, y)
}

func (p *path) close() { p.ops = append(p.ops, pathOp{kind: 'Z'}) }

// rect adds a rectangle, clockwise.
func (p *path) rect(x, y, w, h float64) {
	p.moveTo(x, y)
	p.lineTo(x+w, y)
	p.lineTo(x+w, y+h)
	p.lineTo(x, y+h)
	p.close()
}

// kappa makes a cubic Bezier a quarter circle.
const kappa = 0.5522847498

// roundRect adds a rectangle with radii top-left, top-right, bottom-right,
// bottom-left, as canvas roundRect takes them. reverse runs it the other way
// round, which cuts a hole when it lies inside another outline.
func (p *path) roundRect(x, y, w, h float64, r [4]float64, reverse bool) {
	for i := range r {
		r[i] = math.Max(0, math.Min(r[i], math.Min(w, h)/2))
	}
	tl, tr, br, bl := r[0], r[1], r[2], r[3]
	if !reverse {
		p.moveTo(x+tl, y)
		p.lineTo(x+w-tr, y)
		p.cubeTo(x+w-tr+tr*kappa, y, x+w, y+tr-tr*kappa, x+w, y+tr)
		p.lineTo(x+w, y+h-br)
		p.cubeTo(x+w, y+h-br+br*kappa, x+w-br+br*kappa, y+h, x+w-br, y+h)
		p.lineTo(x+bl, y+h)
		p.cubeTo(x+bl-bl*kappa, y+h, x, y+h-bl+bl*kappa, x, y+h-bl)
		p.lineTo(x, y+tl)
		p.cubeTo(x, y+tl-tl*kappa, x+tl-tl*kappa, y, x+tl, y)
		p.close()
		return
	}
	p.moveTo(x+tl, y)
	p.cubeTo(x+tl-tl*kappa, y, x, y+tl-tl*kappa, x, y+tl)
	p.lineTo(x, y+h-bl)
	p.cubeTo(x, y+h-bl+bl*kappa, x+bl-bl*kappa, y+h, x+bl, y+h)
	p.lineTo(x+w-br, y+h)
	p.cubeTo(x+w-br+br*kappa, y+h, x+w, y+h-br+br*kappa, x+w, y+h-br)
	p.lineTo(x+w, y+tr)
	p.cubeTo(x+w, y+tr-tr*kappa, x+w-tr+tr*kappa, y, x+w-tr, y)
	p.lineTo(x+tl, y)
	p.close()
}

// heart adds the maker's heart: 10 units wide, centred on x, from y-5.6 to
// y+3.2 units, scaled by s and turned by a radians.
func (p *path) heart(x, y, s, a float64) {
	sin, cos := math.Sin(a), math.Cos(a)
	t := func(u, v float64) (float64, float64) {
		u, v = u*s, v*s
		return x + u*cos - v*sin, y + u*sin + v*cos
	}
	cube := func(a1, b1, a2, b2, a3, b3 float64) {
		x1, y1 := t(a1, b1)
		x2, y2 := t(a2, b2)
		x3, y3 := t(a3, b3)
		p.cubeTo(x1, y1, x2, y2, x3, y3)
	}
	p.moveTo(t(0, 3.2))
	cube(-1.2, 1.2, -5, 0.6, -5, -2.2)
	cube(-5, -4.4, -2.6, -5.6, 0, -3.4)
	cube(2.6, -5.6, 5, -4.4, 5, -2.2)
	cube(5, 0.6, 1.2, 1.2, 0, 3.2)
	p.close()
}

// fill paints the path with src, which is read in page pixels.
func (c *canvas) fill(p *path, src image.Image) {
	if len(p.ops) == 0 {
		return
	}
	r := image.Rect(int(math.Floor(p.minX*c.k))-1, int(math.Floor(p.minY*c.k))-1,
		int(math.Ceil(p.maxX*c.k))+1, int(math.Ceil(p.maxY*c.k))+1).Intersect(c.img.Bounds())
	if r.Empty() {
		return
	}
	z := vector.NewRasterizer(r.Dx(), r.Dy())
	ox, oy := float64(r.Min.X), float64(r.Min.Y)
	pt := func(q [2]float64) (float32, float32) {
		return float32(q[0]*c.k - ox), float32(q[1]*c.k - oy)
	}
	for _, op := range p.ops {
		switch op.kind {
		case 'M':
			z.MoveTo(pt(op.pts[0]))
		case 'L':
			z.LineTo(pt(op.pts[0]))
		case 'C':
			x1, y1 := pt(op.pts[0])
			x2, y2 := pt(op.pts[1])
			x3, y3 := pt(op.pts[2])
			z.CubeTo(x1, y1, x2, y2, x3, y3)
		case 'Z':
			z.ClosePath()
		}
	}
	z.Draw(c.img, r, src, r.Min)
}

func (c *canvas) fillColour(p *path, col color.Color) { c.fill(p, image.NewUniform(col)) }

// box is the maker's filled rectangle.
func (c *canvas) box(x, y, w, h float64, col color.Color) {
	p := newPath()
	p.rect(x, y, w, h)
	c.fillColour(p, col)
}

func (c *canvas) heart(x, y, s float64, col color.Color, a float64) {
	p := newPath()
	p.heart(x, y, s, a)
	c.fillColour(p, col)
}

// strokeRoundRect draws the outline of a rounded rectangle, w wide.
func (c *canvas) strokeRoundRect(x, y, wd, h float64, r [4]float64, w float64, col color.Color) {
	p := newPath()
	o := w / 2
	p.roundRect(x-o, y-o, wd+w, h+w, [4]float64{r[0] + o, r[1] + o, r[2] + o, r[3] + o}, false)
	p.roundRect(x+o, y+o, wd-w, h-w, [4]float64{r[0] - o, r[1] - o, r[2] - o, r[3] - o}, true)
	c.fillColour(p, col)
}

// dashedRect draws a rectangle outline in dashes of dash mm, w wide.
func (c *canvas) dashedRect(x, y, wd, h, dash, w float64, col color.Color) {
	p := newPath()
	seg := func(x0, y0, dx, dy, length float64) {
		for s := 0.0; s < length; s += 2 * dash {
			l := math.Min(dash, length-s)
			if dx != 0 {
				p.rect(x0+s, y0-w/2, l, w)
			} else {
				p.rect(x0-w/2, y0+s, w, l)
			}
		}
	}
	seg(x, y, 1, 0, wd)
	seg(x, y+h, 1, 0, wd)
	seg(x, y, 0, 1, h)
	seg(x+wd, y, 0, 1, h)
	c.fillColour(p, col)
}

// line draws a straight line w wide.
func (c *canvas) line(x0, y0, x1, y1, w float64, col color.Color) {
	dx, dy := x1-x0, y1-y0
	l := math.Hypot(dx, dy)
	if l == 0 {
		return
	}
	nx, ny := -dy/l*w/2, dx/l*w/2
	p := newPath()
	p.moveTo(x0+nx, y0+ny)
	p.lineTo(x1+nx, y1+ny)
	p.lineTo(x1-nx, y1-ny)
	p.lineTo(x0-nx, y0-ny)
	p.close()
	c.fillColour(p, col)
}

// verticalGradient is a fill that runs from c0 at y0 mm to c1 at y1 mm.
type verticalGradient struct {
	c0, c1 color.RGBA
	y0, y1 float64 // in pixels
}

func (g verticalGradient) ColorModel() color.Model { return color.RGBAModel }
func (g verticalGradient) Bounds() image.Rectangle {
	return image.Rect(-1e6, -1e6, 1e6, 1e6)
}

func (g verticalGradient) At(_, y int) color.Color {
	t := (float64(y) + 0.5 - g.y0) / (g.y1 - g.y0)
	t = math.Max(0, math.Min(1, t))
	mix := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + (float64(b)-float64(a))*t)) }
	return color.RGBA{mix(g.c0.R, g.c1.R), mix(g.c0.G, g.c1.G), mix(g.c0.B, g.c1.B), 255}
}

func (c *canvas) gradient(c0, c1 color.RGBA, y0, y1 float64) verticalGradient {
	return verticalGradient{c0: c0, c1: c1, y0: y0 * c.k, y1: y1 * c.k}
}

// hex reads "#RRGGBB".
func hex(s string) color.RGBA {
	v := func(i int) uint8 {
		var n uint8
		for _, ch := range s[i : i+2] {
			n <<= 4
			switch {
			case ch >= '0' && ch <= '9':
				n |= uint8(ch - '0')
			case ch >= 'a' && ch <= 'f':
				n |= uint8(ch-'a') + 10
			case ch >= 'A' && ch <= 'F':
				n |= uint8(ch-'A') + 10
			}
		}
		return n
	}
	return color.RGBA{v(1), v(3), v(5), 255}
}
