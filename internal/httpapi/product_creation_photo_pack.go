package httpapi

// The photo pack: every photo print of one or more orders in a single PDF,
// for the Assistant's /photo command.
//
// Nothing is laid out here. The shared A4 photo sheets (DuoSnap, fridge
// magnet, crossword, sticker and registry photo sizes, filled page after
// page across all the orders) come from the Custom Photo handler, and each
// product with its own print - Secret Message Frame, Love Couple Frame,
// Memory Roll, Initials Heart Vase card, Memory Name Stand and the DNP photo
// frame - from its own Product Creation handler, called in-process with the
// order as Product Creation would send it. So the pack is exactly what those
// pages give, one after the other, and cannot drift from them.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/pdfmerge"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// maxPackOrders bounds one pack: each order downloads its photos.
const maxPackOrders = 30

// packPrint is one product print an order needs, made by its own handler.
type packPrint struct {
	order   string
	product string
	handler gin.HandlerFunc
	body    map[string]any
}

// packPart is one print that went into the pack.
type packPart struct {
	Order   string `json:"order"`
	Product string `json:"product"`
	Pages   int    `json:"pages"`
}

// packSummary is what the pack holds, sent back in X-Photo-Pack.
type packSummary struct {
	Orders  []string   `json:"orders"`
	Pages   int        `json:"pages"`
	Parts   []packPart `json:"parts"`
	Skipped []string   `json:"skipped"`
}

// orderPrints is every product print of an order that has its own layout.
func (s *Server) orderPrints(order gen.Order) []packPrint {
	var lines []production.LineItem
	if err := jsonUnmarshalLines(order.LineItems, &lines); err != nil {
		return nil
	}
	n := order.OrderNumber
	one := func(product string, h gin.HandlerFunc) packPrint {
		return packPrint{order: n, product: product, handler: h,
			body: map[string]any{"order_number": n, "format": "pdf"}}
	}
	var out []packPrint
	seen := map[string]bool{}
	add := func(p packPrint) {
		if !seen[p.product] {
			seen[p.product] = true
			out = append(out, p)
		}
	}
	for _, li := range lines {
		sku := deref(li.SKU)
		switch {
		case isSMFSKU(sku):
			add(one("Secret Message Frame", s.secretMessageFrame))
		case isLCFSKU(sku):
			add(one("Love Couple Frame", s.loveCoupleFrame))
		case isMRSKU(sku):
			add(one("Memory Roll", s.memoryRoll))
		case isIHVSKU(sku):
			add(one("Initials Heart Vase card", s.heartVase))
		}
	}
	if stands, problem := mnsValues(order); problem == "" {
		for i := range stands {
			p := one(fmt.Sprintf("Memory Name Stand %d", i+1), s.nameStand)
			if len(stands) == 1 {
				p.product = "Memory Name Stand"
			}
			p.body["item"] = i + 1
			add(p)
		}
	}
	if _, _, problem := photoFrameURLs(order); problem == "" {
		add(one("DNP Photo Frame", s.dnpPhotoFrame))
	}
	return out
}

// callProductHandler runs a Product Creation handler in-process on a JSON
// body, as the same brand and user, and returns what it answered.
func callProductHandler(parent *gin.Context, h gin.HandlerFunc, body any) (int, []byte, http.Header) {
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req, _ := http.NewRequestWithContext(parent.Request.Context(), http.MethodPost, "/", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = parent.Params
	// A copy: prints run side by side, and a handler may set its own keys.
	c.Keys = make(map[any]any, len(parent.Keys))
	for k, v := range parent.Keys {
		c.Keys[k] = v
	}
	h(c)
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

// refusalText is a handler's {"detail"} refusal, or its status.
func refusalText(status int, body []byte) string {
	var d struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &d) == nil && d.Detail != "" {
		return d.Detail
	}
	return fmt.Sprintf("failed (%d)", status)
}

// photoPack answers POST .../product-creation/photo-pack with one PDF.
func (s *Server) photoPack(c *gin.Context) {
	var req struct {
		OrderNumbers string `json:"order_numbers"`
		OrderNumber  string `json:"order_number"`
	}
	_ = c.ShouldBindJSON(&req)
	numbers := parseOrderNumbers(req.OrderNumbers + "," + req.OrderNumber)
	if len(numbers) == 0 {
		detail(c, http.StatusUnprocessableEntity, "Enter the order numbers.")
		return
	}
	if len(numbers) > maxPackOrders {
		detail(c, http.StatusUnprocessableEntity, fmt.Sprintf("At most %d orders at a time.", maxPackOrders))
		return
	}
	slug, ok := brandSlugParam(c)
	if !ok || !s.brandMustExist(c, slug) {
		return
	}
	sum := packSummary{Skipped: []string{}, Parts: []packPart{}}
	var prints []packPrint
	for _, n := range numbers {
		order, err := s.store.Q.FindOrderByNumberForBrand(c.Request.Context(),
			gen.FindOrderByNumberForBrandParams{BrandSlug: &slug, Number: n})
		if err != nil {
			sum.Skipped = append(sum.Skipped, n+": no such order for this brand")
			continue
		}
		sum.Orders = append(sum.Orders, order.OrderNumber)
		prints = append(prints, s.orderPrints(order)...)
	}
	if len(sum.Orders) == 0 {
		detail(c, http.StatusNotFound, strings.Join(sum.Skipped, "; ")+".")
		return
	}
	var pdfs [][]byte
	sheet, parts, sheetSkipped := s.packSheets(c, sum.Orders)
	if sheet != nil {
		pdfs = append(pdfs, sheet)
		sum.Parts = append(sum.Parts, parts)
	}
	sum.Skipped = append(sum.Skipped, sheetSkipped...)
	files, made, failed := runPackPrints(c, prints)
	pdfs = append(pdfs, files...)
	sum.Parts = append(sum.Parts, made...)
	sum.Skipped = append(sum.Skipped, failed...)
	if len(pdfs) == 0 {
		msg := "No photo prints in these orders."
		if len(sum.Skipped) > 0 {
			msg += " " + strings.Join(sum.Skipped, "; ") + "."
		}
		detail(c, http.StatusUnprocessableEntity, msg)
		return
	}
	out, err := pdfmerge.Merge(pdfs)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not join the prints into one PDF: "+err.Error()+".")
		return
	}
	for _, p := range sum.Parts {
		sum.Pages += p.Pages
	}
	if b, err := json.Marshal(sum); err == nil {
		c.Header("X-Photo-Pack", asciiOnly(string(b)))
	}
	name := "photo_prints_" + shortOrder(sum.Orders[0])
	if len(sum.Orders) > 1 {
		name += fmt.Sprintf("_and_%d_more", len(sum.Orders)-1)
	}
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, name+".pdf"))
	c.Data(http.StatusOK, "application/pdf", out)
}

// packSheets is the shared A4 photo sheets of all the orders, from the
// Custom Photo handler; nil when none of them has such a photo.
func (s *Server) packSheets(c *gin.Context, orders []string) ([]byte, packPart, []string) {
	status, body, header := callProductHandler(c, s.customPhotoSheet,
		map[string]any{"order_numbers": strings.Join(orders, ","), "format": "pdf"})
	var sum sheetSummary
	if raw := header.Get("X-Photo-Sheet"); raw != "" {
		_ = json.Unmarshal([]byte(raw), &sum)
	}
	if status != http.StatusOK {
		// "No photos to print" is the usual answer for orders with none.
		text := refusalText(status, body)
		if strings.HasPrefix(text, "No photos to print") {
			return nil, packPart{}, nil
		}
		return nil, packPart{}, []string{"photo sheets: " + text}
	}
	pages, _ := pdfmerge.PageCount(body)
	return body, packPart{Order: strings.Join(orders, ", "), Product: "A4 photo sheets", Pages: pages}, sum.Skipped
}

// runPackPrints makes each product print, four at a time, keeping their order.
func runPackPrints(c *gin.Context, prints []packPrint) ([][]byte, []packPart, []string) {
	type result struct {
		pdf     []byte
		part    packPart
		problem string
	}
	results := make([]result, len(prints))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, p := range prints {
		wg.Add(1)
		go func(i int, p packPrint) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			status, body, _ := callProductHandler(c, p.handler, p.body)
			if status != http.StatusOK {
				results[i].problem = p.order + " " + p.product + ": " + refusalText(status, body)
				return
			}
			pages, err := pdfmerge.PageCount(body)
			if err != nil {
				results[i].problem = p.order + " " + p.product + ": its PDF could not be read"
				return
			}
			results[i] = result{pdf: body, part: packPart{Order: p.order, Product: p.product, Pages: pages}}
		}(i, p)
	}
	wg.Wait()
	var pdfs [][]byte
	var parts []packPart
	var failed []string
	for _, r := range results {
		if r.problem != "" {
			failed = append(failed, r.problem)
			continue
		}
		pdfs = append(pdfs, r.pdf)
		parts = append(parts, r.part)
	}
	return pdfs, parts, failed
}
