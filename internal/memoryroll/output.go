package memoryroll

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
)

// The papers: the strip goes on A3 portrait, the sticker on A4 portrait.
const (
	a3W, a3H    = 297.0, 420.0
	a4W, a4H    = 210.0, 297.0
	previewDPI  = 100.0
	jpegQuality = 92
)

var (
	white = color.RGBA{255, 255, 255, 255}
)

// Page is one printed page and its size in mm.
type Page struct {
	Image *image.RGBA
	W, H  float64
}

// Pieces is how many lengths the strip is printed in on A3.
func (r Roll) Pieces() int { return len(r.pieces(a3H - 14)) }

// renderStrip draws the whole strip lying down at dpi.
func (r Roll) renderStrip(dpi float64) (*canvas, error) {
	c := newCanvas(r.StripLength(), stripW, dpi, white)
	return c, r.drawStrip(c)
}

func (r Roll) renderSticker(dpi float64) (*canvas, error) {
	c := newCanvas(StickerW, StickerH, dpi, white)
	return c, r.drawSticker(c)
}

// StripPage is the A3 page: the strip in one or two pieces standing up, each
// in a dashed cut line. Nothing but the design is printed on it.
func (r Roll) StripPage() (Page, error) {
	strip, err := r.renderStrip(DPI)
	if err != nil {
		return Page{}, err
	}
	page := newCanvas(a3W, a3H, DPI, white)
	for i, p := range r.pieces(a3H - 14) {
		x, y := 12+float64(i)*60, 7.0
		page.place(rotateCW(cropMM(strip, p.a, p.b)), x, y)
		page.dashedRect(x, y, stripW, p.b-p.a, 1, 0.15, hex("#999999"))
	}
	return Page{Image: page.img, W: a3W, H: a3H}, nil
}

// StickerPage is the A4 page: the sticker in a dashed cut line, and nothing else.
func (r Roll) StickerPage() (Page, error) {
	sticker, err := r.renderSticker(DPI)
	if err != nil {
		return Page{}, err
	}
	page := newCanvas(a4W, a4H, DPI, white)
	page.place(sticker.img, 41, 30)
	page.dashedRect(41, 30, StickerW, StickerH, 1, 0.15, hex("#999999"))
	return Page{Image: page.img, W: a4W, H: a4H}, nil
}

// cropMM is the part of a lying-down strip from a to b mm along it.
func cropMM(c *canvas, a, b float64) *image.RGBA {
	r := image.Rect(int(math.Round(a*c.k)), 0, int(math.Round(b*c.k)), c.img.Bounds().Dy())
	return c.img.SubImage(r).(*image.RGBA)
}

// rotateCW turns an image a quarter right: the strip's PULL end goes to the
// top of the page and its top edge to the right, as the maker prints it.
func rotateCW(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dy(), b.Dx()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			out.SetRGBA(b.Dy()-1-y, x, src.RGBAAt(b.Min.X+x, b.Min.Y+y))
		}
	}
	return out
}

// PDF is the print file: page 1 the strip on A3 (glossy paper), page 2 the
// sticker on A4 (sticker paper). Only the design prints, no notes.
func (r Roll) PDF() ([]byte, error) {
	if problem := r.Check(); problem != "" {
		return nil, fmt.Errorf("%s", problem)
	}
	strip, err := r.StripPage()
	if err != nil {
		return nil, err
	}
	sticker, err := r.StickerPage()
	if err != nil {
		return nil, err
	}
	return writePDF([]Page{strip, sticker})
}

// PNG is a preview: the sticker above the whole strip, lying down.
func (r Roll) PNG() ([]byte, error) {
	if problem := r.Check(); problem != "" {
		return nil, fmt.Errorf("%s", problem)
	}
	sticker, err := r.renderSticker(previewDPI)
	if err != nil {
		return nil, err
	}
	strip, err := r.renderStrip(previewDPI)
	if err != nil {
		return nil, err
	}
	gap := 6.0
	out := newCanvas(math.Max(r.StripLength(), StickerW), StickerH+gap+stripW, previewDPI, white)
	out.place(sticker.img, 0, 0)
	out.place(strip.img, 0, StickerH+gap)
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, out.img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func num(v float64) string {
	s := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 3, 64), "0"), ".")
	if s == "" || s == "-" {
		return "0"
	}
	return s
}

// writePDF puts each page's picture on a page of its own size, at actual size.
// Objects: 1 catalog, 2 pages, then per page: page, content, image.
func writePDF(pages []Page) ([]byte, error) {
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
	out.WriteString("%PDF-1.4\n")
	out.Write([]byte{0x25, 0xE2, 0xE3, 0xCF, 0xD3, 0x0A})
	pt := func(mm float64) string { return num(mm * 72 / 25.4) }
	kids := make([]string, len(pages))
	for i, p := range pages {
		var jpg bytes.Buffer
		if err := jpeg.Encode(&jpg, p.Image, &jpeg.Options{Quality: jpegQuality}); err != nil {
			return nil, err
		}
		pageID, contentID, imageID := 3+3*i, 4+3*i, 5+3*i
		kids[i] = fmt.Sprintf("%d 0 R", pageID)
		obj(pageID, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] "+
			"/Resources << /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>", pt(p.W), pt(p.H), imageID, contentID), nil)
		c := fmt.Sprintf("q %s 0 0 %s 0 0 cm /Im0 Do Q\n", pt(p.W), pt(p.H))
		obj(contentID, fmt.Sprintf("<< /Length %d >>", len(c)), []byte(c))
		b := p.Image.Bounds()
		obj(imageID, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d "+
			"/ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>", b.Dx(), b.Dy(), jpg.Len()), jpg.Bytes())
	}
	obj(1, "<< /Type /Catalog /Pages 2 0 R /ViewerPreferences << /PrintScaling /None >> >>", nil)
	obj(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(pages), strings.Join(kids, " ")), nil)
	last := 2 + 3*len(pages)
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", last+1)
	for id := 1; id <= last; id++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offs[id])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", last+1, xref)
	return out.Bytes(), nil
}
