package heartvase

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
)

// The A4 page, as the maker prints it: the card (bleed included) with its
// top left at 43 x 50 mm, and a dotted cutting line on the 120 x 160 edge.
const (
	a4W, a4H   = 210.0, 297.0
	cardLeft   = 43.0
	cardTop    = 50.0
	previewDPI = 150.0
)

// cutDot is the maker's dotted border: 0.4 mm round dots every 1.6 mm.
var (
	cutColour = color.RGBA{0x44, 0x44, 0x44, 255}
	cutPitch  = 1.6
	cutDotR   = 0.2
)

// Page is the A4 print: the card and its cutting line, nothing else.
func (c Card) Page() (*image.RGBA, error) {
	card, err := c.Render(DPI)
	if err != nil {
		return nil, err
	}
	k := DPI / 25.4
	page := image.NewRGBA(image.Rect(0, 0, px(a4W, k), px(a4H, k)))
	xdraw.Draw(page, page.Bounds(), image.NewUniform(white), image.Point{}, xdraw.Src)
	at := image.Pt(px(cardLeft, k), px(cardTop, k))
	xdraw.Draw(page, card.Bounds().Add(at), card, image.Point{}, xdraw.Src)
	x0, y0 := (cardLeft+Bleed)*k, (cardTop+Bleed)*k
	dottedRect(page, x0, y0, TrimW*k, TrimH*k, k)
	return page, nil
}

// dottedRect walks the rectangle's edge, a dot every cutPitch mm.
func dottedRect(img *image.RGBA, x, y, w, h, k float64) {
	side := func(ax, ay, bx, by float64) {
		n := int(math.Round(math.Hypot(bx-ax, by-ay) / (cutPitch * k)))
		for i := 0; i < n; i++ {
			t := float64(i) / float64(n)
			dot(img, ax+(bx-ax)*t, ay+(by-ay)*t, cutDotR*k, cutColour)
		}
	}
	side(x, y, x+w, y)
	side(x+w, y, x+w, y+h)
	side(x+w, y+h, x, y+h)
	side(x, y+h, x, y)
}

// PDF is the A4 page at actual size.
func (c Card) PDF() ([]byte, error) {
	page, err := c.Page()
	if err != nil {
		return nil, err
	}
	return writePDF(page, a4W, a4H)
}

// PNG is a preview of the card alone.
func (c Card) PNG() ([]byte, error) {
	card, err := c.Render(previewDPI)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, card); err != nil {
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

// writePDF is one page of wMM x hMM holding img at actual size, with print
// scaling turned off so the card comes out 120 x 160 mm.
func writePDF(img *image.RGBA, wMM, hMM float64) ([]byte, error) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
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
	pt := func(mm float64) string { return num(mm * 72 / 25.4) }
	out.WriteString("%PDF-1.4\n")
	out.Write([]byte{0x25, 0xE2, 0xE3, 0xCF, 0xD3, 0x0A})
	obj(1, "<< /Type /Catalog /Pages 2 0 R /ViewerPreferences << /PrintScaling /None >> >>", nil)
	obj(2, "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", nil)
	obj(3, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] "+
		"/Resources << /XObject << /Im0 5 0 R >> >> /Contents 4 0 R >>", pt(wMM), pt(hMM)), nil)
	content := fmt.Sprintf("q %s 0 0 %s 0 0 cm /Im0 Do Q\n", pt(wMM), pt(hMM))
	obj(4, fmt.Sprintf("<< /Length %d >>", len(content)), []byte(content))
	b := img.Bounds()
	obj(5, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d "+
		"/ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>", b.Dx(), b.Dy(), jpg.Len()), jpg.Bytes())
	xref := out.Len()
	out.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for id := 1; id <= 5; id++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offs[id])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return out.Bytes(), nil
}
