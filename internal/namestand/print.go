package namestand

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"strconv"
	"strings"

	xdraw "golang.org/x/image/draw"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

// The polaroid, as "Photo print maker.html" makes it: a 5 mm white border on
// the top and sides, 25 mm of white at the bottom, at 300 dpi, with a thin
// grey line on the edge to cut along.
const (
	border = 5.0
	bottom = 25.0
	DPI    = 300.0
	// LowDPI is the maker's "may print soft" warning: the photo enlarged
	// more than 1.6 times at 300 dpi.
	LowDPI = DPI / 1.6
	// defaultY is the maker's starting position: the photo a little above
	// centre, so faces stay clear of the letters in front.
	defaultY   = 0.28
	previewDPI = 150.0
	a4W, a4H   = 210.0, 297.0
	// The print's top left on the A4 page.
	pageLeft, pageTop = 20.0, 20.0
)

var (
	white   = color.RGBA{255, 255, 255, 255}
	cutGrey = color.RGBA{0xd4, 0xd4, 0xd4, 255}
)

// Print is one stand's photo: the size, and the photo in its window.
// Photo.Zoom 1 fills the window; PanX runs -1 (left) to 1 (right) from the
// centre, PanY -1 (top) to 1 (bottom) from the maker's 28% starting point.
type Print struct {
	Size  Size
	Photo photoframe.Photo
}

func (p Print) window() (x, y, w, h float64) {
	return border, border, p.Size.W - 2*border, p.Size.H - border - bottom
}

// cropRect is the part of the photo in the window: a cover fit (the maker's
// "Fill the frame"), zoomed, then positioned.
func (p Print) cropRect() (x, y, w, h float64) {
	b := p.Photo.Image.Bounds()
	iw, ih := float64(b.Dx()), float64(b.Dy())
	_, _, ww, wh := p.window()
	k := ww / wh
	w = math.Min(iw, ih*k) / math.Max(1, p.Photo.Zoom)
	h = w / k
	fx := (clamp(p.Photo.PanX) + 1) / 2
	fy := defaultY + clamp(p.Photo.PanY)*defaultY
	if p.Photo.PanY > 0 {
		fy = defaultY + clamp(p.Photo.PanY)*(1-defaultY)
	}
	return float64(b.Min.X) + (iw-w)*fx, float64(b.Min.Y) + (ih-h)*fy, w, h
}

func clamp(v float64) float64 { return math.Max(-1, math.Min(1, v)) }

// PhotoDPI is how sharp the photo prints in its window.
func (p Print) PhotoDPI() float64 {
	if p.Photo.Image == nil {
		return 0
	}
	_, _, w, _ := p.cropRect()
	_, _, ww, _ := p.window()
	return w / (ww / 25.4)
}

// Render draws the print at dpi, its cutting line included.
func (p Print) Render(dpi float64) *image.RGBA {
	k := dpi / 25.4
	img := image.NewRGBA(image.Rect(0, 0, px(p.Size.W, k), px(p.Size.H, k)))
	xdraw.Draw(img, img.Bounds(), image.NewUniform(white), image.Point{}, xdraw.Src)
	if p.Photo.Image != nil {
		src := photoframe.ToRGBA(p.Photo.Image)
		q := Print{Size: p.Size, Photo: photoframe.Photo{Image: src, Zoom: p.Photo.Zoom, PanX: p.Photo.PanX, PanY: p.Photo.PanY}}
		sx, sy, sw, sh := q.cropRect()
		x, y, w, h := p.window()
		photoframe.Resample(img, image.Rect(px(x, k), px(y, k), px(x+w, k), px(y+h, k)), src, sx, sy, sw, sh)
	}
	edge(img, int(math.Max(1, math.Round(2*dpi/DPI))))
	return img
}

// edge is the maker's 2 px grey cutting line, on the print's own edge.
func edge(img *image.RGBA, t int) {
	b := img.Bounds()
	for _, r := range []image.Rectangle{
		image.Rect(b.Min.X, b.Min.Y, b.Max.X, b.Min.Y+t),
		image.Rect(b.Min.X, b.Max.Y-t, b.Max.X, b.Max.Y),
		image.Rect(b.Min.X, b.Min.Y, b.Min.X+t, b.Max.Y),
		image.Rect(b.Max.X-t, b.Min.Y, b.Max.X, b.Max.Y),
	} {
		xdraw.Draw(img, r, image.NewUniform(cutGrey), image.Point{}, xdraw.Src)
	}
}

func px(mm, k float64) int { return int(math.Round(mm * k)) }

// Page is the A4 page holding the print at actual size, nothing else on it.
func (p Print) Page() *image.RGBA {
	k := DPI / 25.4
	page := image.NewRGBA(image.Rect(0, 0, px(a4W, k), px(a4H, k)))
	xdraw.Draw(page, page.Bounds(), image.NewUniform(white), image.Point{}, xdraw.Src)
	card := p.Render(DPI)
	at := image.Pt(px(pageLeft, k), px(pageTop, k))
	xdraw.Draw(page, card.Bounds().Add(at), card, image.Point{}, xdraw.Src)
	return page
}

// PNG is a preview of the print alone.
func (p Print) PNG() ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, p.Render(previewDPI)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// PDF is one A4 page per print, each at actual size.
func PDF(prints []Print) ([]byte, error) {
	pages := make([][]byte, 0, len(prints))
	for _, p := range prints {
		var jpg bytes.Buffer
		if err := jpeg.Encode(&jpg, p.Page(), &jpeg.Options{Quality: 92}); err != nil {
			return nil, err
		}
		pages = append(pages, jpg.Bytes())
	}
	return writePDF(pages, px(a4W, DPI/25.4), px(a4H, DPI/25.4)), nil
}

func num(v float64) string {
	s := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 3, 64), "0"), ".")
	if s == "" || s == "-" {
		return "0"
	}
	return s
}

// writePDF is one A4 page per JPEG, print scaling off so the photo comes out
// at its real size.
func writePDF(pages [][]byte, pw, ph int) []byte {
	var out bytes.Buffer
	offs := map[int]int{}
	obj := func(id int, body string, stream []byte) {
		offs[id] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s", id, body)
		if stream != nil {
			out.WriteString("\nstream\n")
			out.Write(stream)
			out.WriteString("\nendstream")
		}
		out.WriteString("\nendobj\n")
	}
	w, h := num(a4W*72/25.4), num(a4H*72/25.4)
	out.WriteString("%PDF-1.4\n")
	out.Write([]byte{0x25, 0xE2, 0xE3, 0xCF, 0xD3, 0x0A})
	obj(1, "<< /Type /Catalog /Pages 2 0 R /ViewerPreferences << /PrintScaling /None >> >>", nil)
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 3+3*i)
	}
	obj(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(pages), strings.Join(kids, " ")), nil)
	for i, jpg := range pages {
		page, content, image := 3+3*i, 4+3*i, 5+3*i
		obj(page, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] "+
			"/Resources << /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>", w, h, image, content), nil)
		c := fmt.Sprintf("q %s 0 0 %s 0 0 cm /Im0 Do Q\n", w, h)
		obj(content, fmt.Sprintf("<< /Length %d >>", len(c)), []byte(c))
		obj(image, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d "+
			"/ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>", pw, ph, len(jpg)), jpg)
	}
	n := 3 + 3*len(pages)
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", n)
	for id := 1; id < n; id++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offs[id])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", n, xref)
	return out.Bytes()
}
