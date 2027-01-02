// Package pdfmerge joins the PDFs Tensor writes itself into one document.
//
// It is not a general PDF reader. Every print file Tensor makes (photo
// sheets, the Valentine prints, the DNP photo frame) is a small uncompressed
// PDF 1.4: object 1 the catalog, object 2 the page tree, then page, content,
// image and font objects, each written as "N 0 obj", a dictionary, an
// optional stream whose length the dictionary states, and "endobj". That is
// exactly what is read here; anything else is refused rather than guessed at.
package pdfmerge

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// object is one indirect object of a source PDF.
type object struct {
	num    int
	dict   string
	stream []byte // nil when the object has no stream
}

var (
	objHeader = regexp.MustCompile(`(?m)^(\d+) 0 obj\s*`)
	reference = regexp.MustCompile(`(\d+) 0 R\b`)
	lengthKey = regexp.MustCompile(`/Length (\d+)`)
	kidsKey   = regexp.MustCompile(`/Kids\s*\[([^\]]*)\]`)
	pageType  = regexp.MustCompile(`/Type\s*/Page(\s|/|>)`)
)

// parse reads a Tensor PDF's objects.
func parse(pdf []byte) ([]object, error) {
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		return nil, errors.New("not a PDF")
	}
	var objs []object
	pos := 0
	for {
		loc := objHeader.FindSubmatchIndex(pdf[pos:])
		if loc == nil {
			break
		}
		num, _ := strconv.Atoi(string(pdf[pos+loc[2] : pos+loc[3]]))
		start := pos + loc[1]
		o, next, err := readObject(pdf, start)
		if err != nil {
			return nil, fmt.Errorf("object %d: %w", num, err)
		}
		o.num = num
		objs = append(objs, o)
		pos = next
	}
	if len(objs) == 0 {
		return nil, errors.New("no objects")
	}
	return objs, nil
}

// readObject reads the body of an object from start, just after "N 0 obj".
func readObject(pdf []byte, start int) (object, int, error) {
	end := bytes.Index(pdf[start:], []byte("endobj"))
	if end < 0 {
		return object{}, 0, errors.New("no endobj")
	}
	streamAt := bytes.Index(pdf[start:], []byte("stream\n"))
	if streamAt < 0 || streamAt > end {
		return object{dict: strings.TrimSpace(string(pdf[start : start+end]))}, start + end + len("endobj"), nil
	}
	dict := strings.TrimSpace(string(pdf[start : start+streamAt]))
	m := lengthKey.FindStringSubmatch(dict)
	if m == nil {
		return object{}, 0, errors.New("a stream without /Length")
	}
	n, _ := strconv.Atoi(m[1])
	data := start + streamAt + len("stream\n")
	if data+n > len(pdf) {
		return object{}, 0, errors.New("a stream longer than the file")
	}
	stream := pdf[data : data+n]
	tail := bytes.Index(pdf[data+n:], []byte("endobj"))
	if tail < 0 || !bytes.Contains(pdf[data+n:data+n+tail], []byte("endstream")) {
		return object{}, 0, errors.New("a stream not closed by endstream")
	}
	return object{dict: dict, stream: stream}, data + n + tail + len("endobj"), nil
}

// Merge joins the pages of the given PDFs, in order, into one PDF. Every
// page keeps its own size, so an A3 page stays A3 beside A4 ones. The result
// asks the print dialog for actual size, as each source does.
func Merge(pdfs [][]byte) ([]byte, error) {
	if len(pdfs) == 0 {
		return nil, errors.New("nothing to merge")
	}
	var body []object
	var kids []int
	next := 3 // 1 is the new catalog, 2 the new page tree
	for i, pdf := range pdfs {
		objs, err := parse(pdf)
		if err != nil {
			return nil, fmt.Errorf("file %d: %w", i+1, err)
		}
		renumbered, pages, err := renumber(objs, next)
		if err != nil {
			return nil, fmt.Errorf("file %d: %w", i+1, err)
		}
		body = append(body, renumbered...)
		kids = append(kids, pages...)
		next += len(renumbered)
	}
	return write(body, kids), nil
}

// renumber gives a source's objects new numbers from first, dropping its
// catalog and page tree, and returns them with its page numbers in order.
func renumber(objs []object, first int) ([]object, []int, error) {
	var catalog, tree *object
	for i := range objs {
		switch {
		case strings.Contains(objs[i].dict, "/Type /Catalog"):
			catalog = &objs[i]
		case strings.Contains(objs[i].dict, "/Type /Pages"):
			tree = &objs[i]
		}
	}
	if catalog == nil || tree == nil {
		return nil, nil, errors.New("no catalog or page tree")
	}
	m := kidsKey.FindStringSubmatch(tree.dict)
	if m == nil {
		return nil, nil, errors.New("a page tree without /Kids")
	}
	newNum := map[int]int{}
	var kept []object
	for _, o := range objs {
		if o.num == catalog.num || o.num == tree.num {
			continue
		}
		newNum[o.num] = first + len(kept)
		kept = append(kept, o)
	}
	var pages []int
	for _, ref := range reference.FindAllStringSubmatch(m[1], -1) {
		old, _ := strconv.Atoi(ref[1])
		n, ok := newNum[old]
		if !ok {
			return nil, nil, fmt.Errorf("page %d is missing", old)
		}
		pages = append(pages, n)
	}
	var problem error
	for i := range kept {
		kept[i].num = newNum[kept[i].num]
		kept[i].dict = reference.ReplaceAllStringFunc(kept[i].dict, func(r string) string {
			old, _ := strconv.Atoi(reference.FindStringSubmatch(r)[1])
			if old == tree.num {
				return "2 0 R"
			}
			n, ok := newNum[old]
			if !ok {
				problem = fmt.Errorf("a reference to missing object %d", old)
				return r
			}
			return strconv.Itoa(n) + " 0 R"
		})
	}
	if problem != nil {
		return nil, nil, problem
	}
	return kept, pages, nil
}

// write lays the merged objects out with a fresh catalog, page tree and xref.
func write(body []object, kids []int) []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	out.Write([]byte{0x25, 0xE2, 0xE3, 0xCF, 0xD3, 0x0A})
	total := len(body) + 2
	offs := make([]int, total+1)
	put := func(num int, dict string, stream []byte) {
		offs[num] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s", num, dict)
		if stream != nil {
			out.WriteString("\nstream\n")
			out.Write(stream)
			out.WriteString("\nendstream")
		}
		out.WriteString("\nendobj\n")
	}
	refs := make([]string, len(kids))
	for i, k := range kids {
		refs[i] = strconv.Itoa(k) + " 0 R"
	}
	put(1, "<< /Type /Catalog /Pages 2 0 R /ViewerPreferences << /PrintScaling /None >> >>", nil)
	put(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(kids), strings.Join(refs, " ")), nil)
	for _, o := range body {
		put(o.num, o.dict, o.stream)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", total+1)
	for i := 1; i <= total; i++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", total+1, xref)
	return out.Bytes()
}

// PageCount is the number of pages in a Tensor PDF.
func PageCount(pdf []byte) (int, error) {
	objs, err := parse(pdf)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, o := range objs {
		if pageType.MatchString(o.dict) {
			n++
		}
	}
	return n, nil
}
