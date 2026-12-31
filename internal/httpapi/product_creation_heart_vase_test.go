package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

func TestIHVValuesReadsTheStoresOptionNames(t *testing.T) {
	lines, _ := json.Marshal([]map[string]any{
		{"sku": "DNP", "properties": []map[string]string{{"name": "photo", "value": "https://other"}}},
		{"sku": "IHV", "properties": []map[string]string{
			{"name": "_has_gpo", "value": "1918146"},
			{"name": "first-initial", "value": "P"},
			{"name": "second-initial", "value": "S"},
			{"name": "photo", "value": "https://x/p.jpg"},
			{"name": "name-of-photo-1", "value": "PRIYA"},
			{"name": "name-of-photo-2", "value": "SAHIL"},
		}},
	})
	v, problem := ihvValues(gen.Order{OrderNumber: "T3DPS-1", LineItems: lines})
	if problem != "" {
		t.Fatal(problem)
	}
	if v.first != "P" || v.second != "S" || v.photo != "https://x/p.jpg" || v.name1 != "PRIYA" || v.name2 != "SAHIL" {
		t.Fatalf("values = %+v", v)
	}
	if _, problem := ihvValues(gen.Order{OrderNumber: "T3DPS-2", LineItems: []byte(`[{"sku":"DNP"}]`)}); problem != "Order T3DPS-2 has no Initials Heart Vase." {
		t.Fatalf("no vase: %q", problem)
	}
}

func ihvForm(t *testing.T, token string, fields map[string]string, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	if data != nil {
		part, err := w.CreateFormFile("image_1", "photo.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/brands/gifting/product-creation/heart-vase", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func seedIHVOrder(t *testing.T, store *db.Store, number string, props []map[string]string) {
	t.Helper()
	lines, _ := json.Marshal([]map[string]any{{
		"sku": "IHV", "product_name": "Initials Heart Vase", "quantity": 1, "unit": "pcs", "properties": props,
	}})
	if _, err := store.Pool.Exec(context.Background(), `
		INSERT INTO orders (id, brand_slug, shopify_order_id, order_number, source, line_items,
		                    placed_at, financial_status, total_price, currency, status)
		VALUES ($1, 'gifting', $2, $3, 'seed', $4, now(), 'paid', 0, 'INR', 'imported')`,
		uuid.New(), shopifyID.Add(1), number, lines); err != nil {
		t.Fatalf("seed order: %v", err)
	}
}

func ihvSummary(t *testing.T, rr *httptest.ResponseRecorder) heartVaseSummary {
	t.Helper()
	var s heartVaseSummary
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Heart-Vase")), &s); err != nil {
		t.Fatalf("X-Heart-Vase = %q", rr.Header().Get("X-Heart-Vase"))
	}
	return s
}

func TestIntegrationHeartVase(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	photo := smfPhoto(t)

	seedIHVOrder(t, store, "T3DPS-118096", []map[string]string{
		{"name": "first-initial", "value": "P"},
		{"name": "second-initial", "value": "S"},
		{"name": "photo", "value": "https://example.invalid/p.jpg"},
		{"name": "name-of-photo-1", "value": "PRIYA"},
		{"name": "name-of-photo-2", "value": "SAHIL"},
	})

	// The order's names, the operator's photo and date.
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, ihvForm(t, token, map[string]string{
		"format": "pdf", "order_number": "118096", "from_order": "true", "line_2": "14 . 02 . 2027",
	}, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf = %d %s", rr.Code, rr.Body.String())
	}
	s := ihvSummary(t, rr)
	if s.Order != "T3DPS-118096" || s.Initials != "PS" || s.Line1 != "Priya & Sahil" || s.Line2 != "14 . 02 . 2027" {
		t.Fatalf("summary = %+v", s)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("/MediaBox [0 0 595.276 841.89]")) ||
		!strings.Contains(rr.Header().Get("Content-Disposition"), "T3DPS-118096_IHV.pdf") {
		t.Fatal("the PDF is not one A4 page named for the order")
	}

	// Manual: text and photo given, no order read.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, ihvForm(t, token, map[string]string{"format": "png", "line_1": "Riya & Kabir"}, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("manual png = %d %s", rr.Code, rr.Body.String())
	}
	if s := ihvSummary(t, rr); s.Order != "CUSTOM" || s.Line1 != "Riya & Kabir" || s.Line2 != "" {
		t.Fatalf("manual summary = %+v", s)
	}

	// Manual with no names anywhere is refused, by name.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, ihvForm(t, token, map[string]string{"format": "png"}, photo))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "Enter line 1") {
		t.Fatalf("no names = %d %s", rr.Code, rr.Body.String())
	}

	// An order without a vase says so.
	seedMROrder(t, store, "T3DPS-118097", []map[string]string{{"name": "color-swatch", "value": "Option 1"}})
	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/heart-vase", token,
		map[string]string{"order_number": "T3DPS-118097", "format": "png"})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "has no Initials Heart Vase") {
		t.Fatalf("no vase = %d %s", rr.Code, rr.Body.String())
	}
}

// The store's current inputs: the two lines are given as text-line-one and
// text-line-two, as on order 1916371936891.
func TestIHVTakesBothLinesFromTheOrder(t *testing.T) {
	lines, _ := json.Marshal([]map[string]any{{"sku": "IHV", "properties": []map[string]string{
		{"name": "_has_gpo", "value": "1918146"},
		{"name": "first-initial", "value": "A"},
		{"name": "second-initial", "value": "P"},
		{"name": "photo", "value": "https://x/p.jpg"},
		{"name": "text-line-one", "value": "ARKIT & PRIYA"},
		{"name": "two-line-two", "value": "ignored: not the store's key"},
		{"name": "text-line-two", "value": "14 - 03 - 2011"},
	}}})
	v, problem := ihvValues(gen.Order{OrderNumber: "T3DPS-3", LineItems: lines})
	if problem != "" {
		t.Fatal(problem)
	}
	card, ok := heartVaseCard(nil, v, "", "")
	if !ok || card.Line1 != "Arkit & Priya" || card.Line2 != "14 - 03 - 2011" {
		t.Fatalf("card = %+v", card)
	}
	// The operator's text still wins.
	if card, _ := heartVaseCard(nil, v, "Riya & Kabir", "01 . 01 . 2027"); card.Line1 != "Riya & Kabir" || card.Line2 != "01 . 01 . 2027" {
		t.Fatalf("override = %+v", card)
	}
}
