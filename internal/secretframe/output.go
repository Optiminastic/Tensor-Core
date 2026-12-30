package secretframe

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

// A4 landscape, in millimetres, and where the first cut box sits on it: two
// 144 mm sheets fit side by side, the photo sheet left, the secret words right.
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
)

// Sheet is one printed page: what it is, and the paper it goes on.
type Sheet struct {
	Name, Paper string
	Image       *image.RGBA
}

// Sheets are the pages one order prints: the photo sheet, and the secret
// words only for a lit frame.
func (f Frame) Sheets() ([]Sheet, error) {
	photo, err := f.PhotoSheet()
	if err != nil {
		return nil, err
	}
	out := []Sheet{{"PHOTO SHEET", "130 gsm glossy paper", photo}}
	if f.LightOn {
		secret, err := f.SecretSheet()
		if err != nil {
			return nil, err
		}
		out = append(out, Sheet{"SECRET WORDS", "plain white paper", secret})
	}
	return out, nil
}

// PNG is the preview of the finished frame, small enough to show on a page.
func (f Frame) PNG() ([]byte, error) {
	sheet, err := f.Preview()
	if err != nil {
		return nil, err
	}
	k := previewDPI / DPI
	small := image.NewRGBA(image.Rect(0, 0,
		int(math.Round(float64(sheet.Bounds().Dx())*k)), int(math.Round(float64(sheet.Bounds().Dy())*k))))
	b := sheet.Bounds()
	photoframe.Resample(small, small.Bounds(), sheet, 0, 0, float64(b.Dx()), float64(b.Dy()))
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, small); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// PDF is the print file: ONE A4 landscape page, the art at actual size
// inside corner cut marks - the photo sheet on the left half and, for a lit
// frame, the secret words on the right half, as in the designer's Canva file.
// Each half has a line saying what it is, which paper it goes on and where
// to cut. label names the order on those lines.
func (f Frame) PDF(label string) ([]byte, error) {
	sheets, err := f.Sheets()
	if err != nil {
		return nil, err
	}
	slots := make([]pdfSlot, 0, len(sheets))
	for i, s := range sheets {
		var jpg bytes.Buffer
		if err := jpeg.Encode(&jpg, s.Image, &jpeg.Options{Quality: jpegQuality}); err != nil {
			return nil, err
		}
		text := fmt.Sprintf("%s - %d. %s - %s, %s - cut %d x %d mm",
			label, f.Message.Number, f.Message.Off, s.Name, s.Paper, int(CutW), int(CutH))
		slots = append(slots, pdfSlot{
			jpg: jpg.Bytes(), w: s.Image.Bounds().Dx(), h: s.Image.Bounds().Dy(),
			x: cutX + float64(i)*CutW, label: text,
		})
	}
	return writePDF(slots), nil
}

// pdfSlot is one sheet on the page: its picture, the left edge of its cut box
// in millimetres, and its label.
type pdfSlot struct {
	jpg   []byte
	w, h  int
	x     float64
	label string
}

func num(v float64) string {
	s := strconv.FormatFloat(v, 'f', 3, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-" {
		return "0"
	}
	return s
}

func pt(mm float64) float64 { return mm / 25.4 * 72 }

// pdfText keeps the printable ASCII of s and escapes PDF string delimiters:
// the label is drawn in a standard font with no other characters.
func pdfText(s string) string {
	s = strings.NewReplacer("’", "'", "‘", "'", "–", "-", "—", "-", "×", "x").Replace(s)
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			continue
		}
		if r == '\\' || r == '(' || r == ')' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// content is the page's drawing: each sheet at actual size, its corner
// marks and its label.
func content(slots []pdfSlot) string {
	Y := func(mm float64) string { return num(pt(pageH - mm)) }
	var cs strings.Builder
	for i, sl := range slots {
		ax, ay := sl.x+(CutW-ArtW)/2, cutY+(CutH-ArtH)/2
		fmt.Fprintf(&cs, "q %s 0 0 %s %s %s cm /Im%d Do Q\n", num(pt(ArtW)), num(pt(ArtH)), num(pt(ax)), Y(ay+ArtH), i)
		fmt.Fprintf(&cs, "%s w 0 G\n", num(pt(hairlineWidthM)))
		for _, c := range [][4]float64{
			{sl.x, cutY, markLen, markLen}, {sl.x + CutW, cutY, -markLen, markLen},
			{sl.x, cutY + CutH, markLen, -markLen}, {sl.x + CutW, cutY + CutH, -markLen, -markLen},
		} {
			x, y, dx, dy := c[0], c[1], c[2], c[3]
			fmt.Fprintf(&cs, "%s %s m %s %s l %s %s l S\n", num(pt(x)), Y(y+dy), num(pt(x)), Y(y), num(pt(x+dx)), Y(y))
		}
		fmt.Fprintf(&cs, "BT 0.4 g /F1 %s Tf %s %s Td (%s) Tj ET\n",
			num(labelFontPt), num(pt(sl.x+labelInsetX)), Y(cutY+CutH-labelFromBase), pdfText(sl.label))
	}
	return cs.String()
}

// writePDF assembles the one page. Objects: 1 catalog, 2 pages, 3 font,
// 4 page, 5 content, then one image per sheet from 6.
func writePDF(slots []pdfSlot) []byte {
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

	var xobjects strings.Builder
	for i := range slots {
		fmt.Fprintf(&xobjects, "/Im%d %d 0 R ", i, 6+i)
	}
	obj(1, "<< /Type /Catalog /Pages 2 0 R /ViewerPreferences << /PrintScaling /None >> >>", nil)
	obj(2, "<< /Type /Pages /Count 1 /Kids [4 0 R] >>", nil)
	obj(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>", nil)
	obj(4, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] "+
		"/Resources << /Font << /F1 3 0 R >> /XObject << %s>> >> /Contents 5 0 R >>",
		num(pt(pageW)), num(pt(pageH)), xobjects.String()), nil)
	c := content(slots)
	obj(5, fmt.Sprintf("<< /Length %d >>", len(c)), []byte(c))
	for i, sl := range slots {
		obj(6+i, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d "+
			"/ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>", sl.w, sl.h, len(sl.jpg)), sl.jpg)
	}

	last := 5 + len(slots)
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", last+1)
	for id := 1; id <= last; id++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offs[id])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", last+1, xref)
	return out.Bytes()
}
