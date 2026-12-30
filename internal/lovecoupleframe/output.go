package lovecoupleframe

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"strconv"
	"strings"

	"github.com/Optiminastic/tensor-core/internal/photoframe"
)

// A4 landscape, in millimetres, and where the cut box sits on it: the left
// half, as in the maker (which fits a second order on the right).
const (
	pageW, pageH   = 297.0, 210.0
	cutX, cutY     = 4.5, 2.0
	markLen        = 8.0
	previewDPI     = 150.0
	jpegQuality    = 95
	labelFontPt    = 6.5
	labelInsetX    = 11.0
	labelFromBase  = 4.5
	hairlineWidthM = 0.2
	// Paper is what the page is printed on.
	Paper = "glossy photo paper"
)

// PNG is a preview of the page, small enough to show on a screen.
func (f Frame) PNG() ([]byte, error) {
	page, err := f.Page()
	if err != nil {
		return nil, err
	}
	k := previewDPI / DPI
	b := page.Bounds()
	small := image.NewRGBA(image.Rect(0, 0,
		int(math.Round(float64(b.Dx())*k)), int(math.Round(float64(b.Dy())*k))))
	photoframe.Resample(small, small.Bounds(), page, 0, 0, float64(b.Dx()), float64(b.Dy()))
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, small); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// PDF is the print file: one A4 landscape page with the photo page at actual
// size inside corner cut marks, and a line saying which order and phrase it
// is, the paper and where to cut. label names the order on that line.
func (f Frame) PDF(label string) ([]byte, error) {
	page, err := f.Page()
	if err != nil {
		return nil, err
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, page, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, err
	}
	text := fmt.Sprintf("%s - %d. %s - %s - cut %d x %d mm",
		label, f.Phrase.Number, f.Phrase.Title, Paper, int(CutW), int(CutH))
	return writePDF(jpg.Bytes(), page.Bounds().Dx(), page.Bounds().Dy(), text), nil
}

func num(v float64) string {
	s := strconv.FormatFloat(v, 'f', 3, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-" {
		return "0"
	}
	return s
}

func pt(mm float64) float64 { return mm * 72 / 25.4 }

// pdfText keeps a label to printable ASCII, escaped for a PDF string.
func pdfText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\' || r == '(' || r == ')':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '’' || r == '‘':
			b.WriteByte('\'')
		case r >= 0x20 && r < 0x7F:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// content draws the page: the photo page, its corner marks and its label.
func content(label string) string {
	Y := func(mm float64) string { return num(pt(pageH - mm)) }
	var cs strings.Builder
	fmt.Fprintf(&cs, "q %s 0 0 %s %s %s cm /Im0 Do Q\n", num(pt(CutW)), num(pt(CutH)), num(pt(cutX)), Y(cutY+CutH))
	fmt.Fprintf(&cs, "%s w 0 G\n", num(pt(hairlineWidthM)))
	marks(&cs, Y)
	fmt.Fprintf(&cs, "BT 0.4 g /F1 %s Tf %s %s Td (%s) Tj ET\n",
		num(labelFontPt), num(pt(cutX+labelInsetX)), Y(cutY+CutH-labelFromBase), pdfText(label))
	return cs.String()
}

// marks draws the four corner marks as the maker does: two short lines
// meeting at each corner of the cut box.
func marks(cs *strings.Builder, Y func(float64) string) {
	for _, c := range [][4]float64{
		{cutX, cutY, markLen, markLen}, {cutX + CutW, cutY, -markLen, markLen},
		{cutX, cutY + CutH, markLen, -markLen}, {cutX + CutW, cutY + CutH, -markLen, -markLen},
	} {
		x, y, dx, dy := c[0], c[1], c[2], c[3]
		fmt.Fprintf(cs, "%s %s m %s %s l %s %s l S\n", num(pt(x)), Y(y+dy), num(pt(x)), Y(y), num(pt(x+dx)), Y(y))
	}
}

// writePDF assembles the one page. Objects: 1 catalog, 2 pages, 3 font,
// 4 page, 5 content, 6 image.
func writePDF(jpg []byte, w, h int, label string) []byte {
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
	obj(1, "<< /Type /Catalog /Pages 2 0 R /ViewerPreferences << /PrintScaling /None >> >>", nil)
	obj(2, "<< /Type /Pages /Count 1 /Kids [4 0 R] >>", nil)
	obj(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>", nil)
	obj(4, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] "+
		"/Resources << /Font << /F1 3 0 R >> /XObject << /Im0 6 0 R >> >> /Contents 5 0 R >>",
		num(pt(pageW)), num(pt(pageH))), nil)
	c := content(label)
	obj(5, fmt.Sprintf("<< /Length %d >>", len(c)), []byte(c))
	obj(6, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d "+
		"/ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>", w, h, len(jpg)), jpg)
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 7\n0000000000 65535 f \n")
	for id := 1; id <= 6; id++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offs[id])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size 7 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return out.Bytes()
}
