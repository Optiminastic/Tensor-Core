package pdfmerge

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// tinyPDF writes a PDF the way Tensor's writers do: catalog, page tree, then
// per page a page, its content and an image whose bytes include "endobj",
// which must be skipped by its /Length, never read as the object's end.
func tinyPDF(pages int, w, h string) []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	obj := func(id int, dict string, stream []byte) {
		fmt.Fprintf(&out, "%d 0 obj\n%s", id, dict)
		if stream != nil {
			out.WriteString("\nstream\n")
			out.Write(stream)
			out.WriteString("\nendstream")
		}
		out.WriteString("\nendobj\n")
	}
	var kids []string
	for i := 0; i < pages; i++ {
		kids = append(kids, fmt.Sprintf("%d 0 R", 4+3*i))
	}
	obj(1, "<< /Type /Catalog /Pages 2 0 R >>", nil)
	obj(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", pages, strings.Join(kids, " ")), nil)
	obj(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>", nil)
	for i := 0; i < pages; i++ {
		pg, ct, im := 4+3*i, 5+3*i, 6+3*i
		obj(pg, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] "+
			"/Resources << /Font << /F1 3 0 R >> /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>", w, h, im, ct), nil)
		c := []byte("q 10 0 0 10 0 0 cm /Im0 Do Q")
		obj(ct, fmt.Sprintf("<< /Length %d >>", len(c)), c)
		img := []byte("\xff\xd8 endobj 9 0 obj junk \xff\xd9")
		obj(im, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Length %d >>", len(img)), img)
	}
	out.WriteString("xref\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n")
	return out.Bytes()
}

func TestMergeKeepsEveryPageInOrderWithItsOwnSize(t *testing.T) {
	a4, a3 := tinyPDF(2, "595.28", "841.89"), tinyPDF(1, "841.89", "1190.55")
	merged, err := Merge([][]byte{a4, a3, a4})
	if err != nil {
		t.Fatal(err)
	}
	n, err := PageCount(merged)
	if err != nil || n != 5 {
		t.Fatalf("pages = %d, %v; want 5", n, err)
	}
	objs, err := parse(merged)
	if err != nil {
		t.Fatal(err)
	}
	byNum := map[int]object{}
	for _, o := range objs {
		byNum[o.num] = o
	}
	m := kidsKey.FindStringSubmatch(byNum[2].dict)
	refs := reference.FindAllStringSubmatch(m[1], -1)
	var sizes []string
	for _, r := range refs {
		var num int
		fmt.Sscan(r[1], &num)
		page := byNum[num]
		if !strings.Contains(page.dict, "/Parent 2 0 R") {
			t.Errorf("page %d does not point at the new page tree: %s", num, page.dict)
		}
		for _, ref := range reference.FindAllStringSubmatch(page.dict, -1) {
			var to int
			fmt.Sscan(ref[1], &to)
			if _, ok := byNum[to]; !ok {
				t.Errorf("page %d refers to missing object %d", num, to)
			}
		}
		sizes = append(sizes, strings.Fields(page.dict[strings.Index(page.dict, "[0 0 ")+5:])[0])
	}
	if got := strings.Join(sizes, ","); got != "595.28,595.28,841.89,595.28,595.28" {
		t.Errorf("page widths = %s", got)
	}
	if !bytes.Contains(merged, []byte("/PrintScaling /None")) {
		t.Error("the merged PDF does not ask for actual size")
	}
	if c := bytes.Count(merged, []byte("junk")); c != 5 {
		t.Errorf("image streams = %d, want 5 copied whole", c)
	}
}

func TestMergeRefusesWhatIsNotATensorPDF(t *testing.T) {
	if _, err := Merge([][]byte{[]byte("hello")}); err == nil {
		t.Error("want a refusal")
	}
	if _, err := Merge(nil); err == nil {
		t.Error("want a refusal for nothing")
	}
}
