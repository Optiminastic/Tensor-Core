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

func TestMNSValuesReadsTheStoresOptionNames(t *testing.T) {
	lines, _ := json.Marshal([]map[string]any{
		{"sku": "DNP", "properties": []map[string]string{{"name": "name", "value": "OTHER"}}},
		{"sku": "MNS", "properties": []map[string]string{
			{"name": "_has_gpo", "value": "1918162"},
			{"name": "border-colour", "value": "Red"},
			{"name": "name", "value": "ARKIT"},
			{"name": "photo", "value": "https://x/p.jpg"},
		}},
		{"sku": "MNS", "properties": []map[string]string{{"name": "name", "value": "Riya"}}},
	})
	v, problem := mnsValues(gen.Order{OrderNumber: "T3DPS-1", LineItems: lines})
	if problem != "" {
		t.Fatal(problem)
	}
	if len(v) != 2 || v[0].name != "ARKIT" || v[0].photo != "https://x/p.jpg" || v[0].border != "Red" || v[1].name != "Riya" {
		t.Fatalf("values = %+v", v)
	}
	if _, problem := mnsValues(gen.Order{OrderNumber: "T3DPS-2", LineItems: []byte(`[{"sku":"DNP"}]`)}); problem != "Order T3DPS-2 has no Memory Name Stand." {
		t.Fatalf("no stand: %q", problem)
	}
}

func mnsForm(t *testing.T, token string, fields map[string]string, data []byte) *http.Request {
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
	req := httptest.NewRequest(http.MethodPost, "/brands/gifting/product-creation/name-stand", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func seedMNSOrder(t *testing.T, store *db.Store, number string, props []map[string]string) {
	t.Helper()
	lines, _ := json.Marshal([]map[string]any{{
		"sku": "MNS", "product_name": "Memory Name Stand", "quantity": 1, "unit": "pcs", "properties": props,
	}})
	if _, err := store.Pool.Exec(context.Background(), `
		INSERT INTO orders (id, brand_slug, shopify_order_id, order_number, source, line_items,
		                    placed_at, financial_status, total_price, currency, status)
		VALUES ($1, 'gifting', $2, $3, 'seed', $4, now(), 'paid', 0, 'INR', 'imported')`,
		uuid.New(), shopifyID.Add(1), number, lines); err != nil {
		t.Fatalf("seed order: %v", err)
	}
}

func mnsSummary(t *testing.T, rr *httptest.ResponseRecorder) nameStandSummary {
	t.Helper()
	var s nameStandSummary
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Name-Stand")), &s); err != nil {
		t.Fatalf("X-Name-Stand = %q", rr.Header().Get("X-Name-Stand"))
	}
	return s
}

func TestIntegrationNameStand(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	photo := smfPhoto(t)

	seedMNSOrder(t, store, "T3DPS-118098", []map[string]string{
		{"name": "border-colour", "value": "Red"},
		{"name": "name", "value": "Priyanka"},
		{"name": "photo", "value": "https://example.invalid/p.jpg"},
	})

	// The order's name sets the size: PRIYANKA is 172 mm, a Large print.
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, mnsForm(t, token, map[string]string{
		"format": "pdf", "order_number": "118098", "from_order": "true",
	}, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf = %d %s", rr.Code, rr.Body.String())
	}
	s := mnsSummary(t, rr)
	if s.Order != "T3DPS-118098" || s.Name != "PRIYANKA" || s.Size != "Large" || s.LengthMM != 172.1 || s.Border != "Red" {
		t.Fatalf("summary = %+v", s)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("/MediaBox [0 0 595.276 841.89]")) ||
		!strings.Contains(rr.Header().Get("Content-Disposition"), "T3DPS-118098_MNS_PRIYANKA_Large.pdf") {
		t.Fatal("the PDF is not one A4 page named for the order")
	}

	// Manual: a short name is Small; a chosen size wins.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, mnsForm(t, token, map[string]string{"format": "png", "name": "jay"}, photo))
	if s := mnsSummary(t, rr); rr.Code != http.StatusOK || s.Order != "CUSTOM" || s.Name != "JAY" || s.Size != "Small" {
		t.Fatalf("manual = %d %+v", rr.Code, s)
	}
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, mnsForm(t, token, map[string]string{"format": "png", "name": "jay", "size": "medium"}, photo))
	if s := mnsSummary(t, rr); rr.Code != http.StatusOK || s.Size != "Medium" || !s.SizeChosen {
		t.Fatalf("chosen size = %d %+v", rr.Code, s)
	}

	// No name anywhere is refused, by name.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, mnsForm(t, token, map[string]string{"format": "png"}, photo))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "Enter the name") {
		t.Fatalf("no name = %d %s", rr.Code, rr.Body.String())
	}

	// A stand number past the order's stands says how many there are.
	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/name-stand", token,
		map[string]any{"order_number": "118098", "format": "png", "item": 3})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "has 1 Memory Name Stand") {
		t.Fatalf("item 3 = %d %s", rr.Code, rr.Body.String())
	}
}
