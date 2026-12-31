package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

func TestMRValuesReadsTheStoresOptionNames(t *testing.T) {
	props := []map[string]string{
		{"name": "_has_gpo", "value": "1918133"},
		{"name": "color-swatch", "value": "Option 2"},
		{"name": "first-name", "value": "TUSHAR"},
		{"name": "second-name", "value": "SUTHAR"},
		{"name": "numbner-of-photos", "value": "8 Photo"},
		{"name": "photo-1", "value": "https://x/1.jpg"},
		{"name": "photo-8", "value": "https://x/8.jpg"},
	}
	lines, _ := json.Marshal([]map[string]any{
		{"sku": "DNP", "properties": []map[string]string{{"name": "photo-1", "value": "https://other"}}},
		{"sku": "MR", "properties": props},
	})
	v, problem := mrValues(gen.Order{OrderNumber: "T3DPS-1", LineItems: lines})
	if problem != "" {
		t.Fatal(problem)
	}
	if v.colour != "Option 2" || v.name1 != "TUSHAR" || v.name2 != "SUTHAR" || v.count != 8 ||
		v.photos[0] != "https://x/1.jpg" || v.photos[7] != "https://x/8.jpg" {
		t.Fatalf("values = %+v", v)
	}
	if _, problem := mrValues(gen.Order{OrderNumber: "T3DPS-2", LineItems: []byte(`[{"sku":"DNP"}]`)}); problem != "Order T3DPS-2 has no Memory Roll." {
		t.Fatalf("no roll: %q", problem)
	}
}

func TestLeadingNumber(t *testing.T) {
	for in, want := range map[string]int{"8 Photo": 8, "5": 5, "Photos": 0, "": 0} {
		if got := leadingNumber(in); got != want {
			t.Errorf("leadingNumber(%q) = %d, want %d", in, got, want)
		}
	}
}

func mrForm(t *testing.T, token string, fields map[string]string, photos int, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for n := 1; n <= photos; n++ {
		part, err := w.CreateFormFile(fmt.Sprintf("image_%d", n), fmt.Sprintf("%d.png", n))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/brands/gifting/product-creation/memory-roll", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func seedMROrder(t *testing.T, store *db.Store, number string, props []map[string]string) {
	t.Helper()
	lines, _ := json.Marshal([]map[string]any{{
		"sku": "MR", "product_name": "Memory Roll", "quantity": 1, "unit": "pcs", "properties": props,
	}})
	if _, err := store.Pool.Exec(context.Background(), `
		INSERT INTO orders (id, brand_slug, shopify_order_id, order_number, source, line_items,
		                    placed_at, financial_status, total_price, currency, status)
		VALUES ($1, 'gifting', $2, $3, 'seed', $4, now(), 'paid', 0, 'INR', 'imported')`,
		uuid.New(), shopifyID.Add(1), number, lines); err != nil {
		t.Fatalf("seed order: %v", err)
	}
}

func mrSummary(t *testing.T, rr *httptest.ResponseRecorder) memoryRollSummary {
	t.Helper()
	var s memoryRollSummary
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Memory-Roll")), &s); err != nil {
		t.Fatalf("X-Memory-Roll = %q", rr.Header().Get("X-Memory-Roll"))
	}
	return s
}

func TestIntegrationMemoryRoll(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	photo := smfPhoto(t)

	seedMROrder(t, store, "T3DPS-118095", []map[string]string{
		{"name": "color-swatch", "value": "Option 3"},
		{"name": "first-name", "value": "AARAV"},
		{"name": "second-name", "value": "MEERA"},
		{"name": "numbner-of-photos", "value": "6 Photo"},
		{"name": "photo-1", "value": "https://example.invalid/1.jpg"},
	})

	// The order's colour, names and count, with the operator's six photos.
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, mrForm(t, token, map[string]string{
		"format": "pdf", "order_number": "118095", "from_order": "true",
	}, 6, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf = %d %s", rr.Code, rr.Body.String())
	}
	s := mrSummary(t, rr)
	if s.Order != "T3DPS-118095" || s.Colour != "golden" || s.Photos != 6 || s.Pieces != 2 || s.StripMM != 468 ||
		s.Name1 != "AARAV" || len(s.PhotoQuality) != 6 || s.PhotoQuality[0] != "blurry" {
		t.Fatalf("summary = %+v", s)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("/Count 2 ")) ||
		!strings.Contains(rr.Header().Get("Content-Disposition"), "T3DPS-118095_MR.pdf") {
		t.Fatal("the PDF is not 2 pages labelled with the order")
	}

	// Manual: everything given, no order read; 4 photos fit one piece.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, mrForm(t, token, map[string]string{
		"format": "png", "colour": "Red", "name_1": "riya", "name_2": "kabir",
	}, 4, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("manual png = %d %s", rr.Code, rr.Body.String())
	}
	if s := mrSummary(t, rr); s.Colour != "red" || s.Photos != 4 || s.Pieces != 1 || s.Order != "CUSTOM" {
		t.Fatalf("manual summary = %+v", s)
	}

	// From the order alone: it links only photo 1 of 6, which is said, not guessed.
	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/memory-roll", token,
		map[string]string{"order_number": "T3DPS-118095", "format": "png"})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "There is no photo 2") {
		t.Fatalf("missing photo = %d %s", rr.Code, rr.Body.String())
	}

	// A colour that is not one of the three, too few photos, one name only.
	for _, c := range []struct {
		fields map[string]string
		photos int
		want   string
	}{
		{map[string]string{"colour": "Blue", "name_1": "A", "name_2": "B"}, 4, "is not Red, Pink or Golden"},
		{map[string]string{"colour": "Pink", "name_1": "A", "name_2": "B"}, 3, "4 to 8 photos, not 3"},
		{map[string]string{"colour": "Pink", "name_1": "A"}, 4, "Enter both names"},
	} {
		rr = httptest.NewRecorder()
		router.ServeHTTP(rr, mrForm(t, token, c.fields, c.photos, photo))
		if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), c.want) {
			t.Errorf("%v = %d %s, want %q", c.fields, rr.Code, rr.Body.String(), c.want)
		}
	}

	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/memory-roll", token,
		map[string]string{"order_number": "T3DPS-999999"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown order = %d %s", rr.Code, rr.Body.String())
	}
}

// The store's caption keys: photo 1 spelled out, the rest with digits, and
// the last frame's message.
func TestMRValuesReadsCaptionsAndTheLastMessage(t *testing.T) {
	props := []map[string]string{
		{"name": "photo-1", "value": "https://x/1.jpg"},
		{"name": "photo-one-bottom-text", "value": "MY SUITE"},
		{"name": "photo-2-bottom-text", "value": "MY PAINTING"},
		{"name": "photo-8-bottom-text", "value": "CATTY"},
		{"name": "last-message-on-roll", "value": "THIS IS MY JOUNREY TOWARDS 2027"},
	}
	lines, _ := json.Marshal([]map[string]any{{"sku": "MR", "properties": props}})
	v, problem := mrValues(gen.Order{OrderNumber: "T3DPS-1", LineItems: lines})
	if problem != "" {
		t.Fatal(problem)
	}
	if v.captions[0] != "MY SUITE" || v.captions[1] != "MY PAINTING" || v.captions[7] != "CATTY" ||
		v.end != "THIS IS MY JOUNREY TOWARDS 2027" || v.photos[0] != "https://x/1.jpg" {
		t.Fatalf("values = %+v", v)
	}
}
