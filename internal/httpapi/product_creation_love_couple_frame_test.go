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

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db"
)

// The store's real option names, as order T3DPS-118093 carries them.
func TestLCFValuesReadsTheStoresOptionNames(t *testing.T) {
	lines, _ := json.Marshal([]map[string]any{
		{"sku": "SMF", "properties": []map[string]string{{"name": "Light", "value": "ON"}}},
		{"sku": "LCF", "product_name": "Love Couple Frame", "properties": []map[string]string{
			{"name": "_has_gpo", "value": "1"},
			{"name": "phrase", "value": "I love you"},
			{"name": "first-name", "value": "TUSHAR"},
			{"name": "second-name", "value": "SUTHAR"},
			{"name": "photo-1", "value": "https://example.com/1.png"},
			{"name": "photo-2", "value": "https://example.com/2.png"},
			{"name": "photo-3", "value": "https://example.com/3.png"},
			{"name": "photo-4", "value": "https://example.com/4.jpg"},
		}},
	})
	v, problem := lcfValues(orderWithLines(string(lines)))
	if problem != "" {
		t.Fatal(problem)
	}
	if v.phrase != "I love you" || v.name1 != "TUSHAR" || v.name2 != "SUTHAR" ||
		v.photos != [4]string{"https://example.com/1.png", "https://example.com/2.png",
			"https://example.com/3.png", "https://example.com/4.jpg"} {
		t.Fatalf("read %+v", v)
	}
	if _, problem := lcfValues(orderWithLines(`[{"sku":"SMF"}]`)); !strings.Contains(problem, "no Love Couple Frame") {
		t.Fatalf("an order without LCF: %q", problem)
	}
}

func TestLoveCoupleFrameChoicesPreferTheOperator(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	order := lcfOrderValues{phrase: "Forever us", name1: "TUSHAR", name2: "SUTHAR"}
	f, ok := loveCoupleFrameChoices(c, order, "", "", "")
	if !ok || f.Phrase.Number != 4 || f.NamesLine() != "Tushar & Suthar" {
		t.Fatalf("from the order = %+v %v", f, ok)
	}
	f, ok = loveCoupleFrameChoices(c, order, "2", "Riya", "")
	if !ok || f.Phrase.Number != 2 || f.NamesLine() != "Riya & Suthar" {
		t.Fatalf("override = %+v %v", f, ok)
	}
}

func lcfForm(t *testing.T, token string, fields map[string]string, photos []int, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for _, n := range photos {
		part, err := w.CreateFormFile(fmt.Sprintf("image_%d", n), fmt.Sprintf("%d.png", n))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/brands/gifting/product-creation/love-couple-frame", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func seedLCFOrder(t *testing.T, store *db.Store, number string, props []map[string]string) {
	t.Helper()
	lines, _ := json.Marshal([]map[string]any{{
		"sku": "LCF", "product_name": "Love Couple Frame", "quantity": 1, "unit": "pcs", "properties": props,
	}})
	if _, err := store.Pool.Exec(context.Background(), `
		INSERT INTO orders (id, brand_slug, shopify_order_id, order_number, source, line_items,
		                    placed_at, financial_status, total_price, currency, status)
		VALUES ($1, 'gifting', $2, $3, 'seed', $4, now(), 'paid', 0, 'INR', 'imported')`,
		uuid.New(), shopifyID.Add(1), number, lines); err != nil {
		t.Fatalf("seed order: %v", err)
	}
}

func lcfSummary(t *testing.T, rr *httptest.ResponseRecorder) loveCoupleFrameSummary {
	t.Helper()
	var s loveCoupleFrameSummary
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Love-Couple-Frame")), &s); err != nil {
		t.Fatalf("X-Love-Couple-Frame = %q", rr.Header().Get("X-Love-Couple-Frame"))
	}
	return s
}

func TestIntegrationLoveCoupleFrame(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	photo := smfPhoto(t)

	seedLCFOrder(t, store, "T3DPS-118094", []map[string]string{
		{"name": "phrase", "value": "Forever us"},
		{"name": "first-name", "value": "AARAV"},
		{"name": "second-name", "value": "MEERA"},
		{"name": "photo-1", "value": "https://example.invalid/1.jpg"},
	})

	// The order's phrase and names, with the operator's four photos.
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, lcfForm(t, token, map[string]string{
		"format": "pdf", "order_number": "118094", "from_order": "true",
	}, []int{1, 2, 3, 4}, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf = %d %s", rr.Code, rr.Body.String())
	}
	s := lcfSummary(t, rr)
	if s.Order != "T3DPS-118094" || s.Phrase != 4 || s.NamesLine != "Aarav & Meera" || len(s.PhotoQuality) != 4 {
		t.Fatalf("summary = %+v", s)
	}
	if s.PhotoQuality[0] != "blurry" {
		t.Errorf("an 80 x 60 photo is %q, want blurry", s.PhotoQuality[0])
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("4. Forever us - glossy photo paper")) ||
		!strings.Contains(rr.Header().Get("Content-Disposition"), "T3DPS-118094_LCF.pdf") {
		t.Fatal("the PDF is not labelled with the order and the phrase")
	}

	// Manual: everything given, no order read.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, lcfForm(t, token, map[string]string{
		"format": "png", "phrase": "Two souls", "name_1": "riya", "name_2": "kabir",
	}, []int{1, 2, 3, 4}, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("manual png = %d %s", rr.Code, rr.Body.String())
	}
	if s := lcfSummary(t, rr); s.Phrase != 5 || s.NamesLine != "Riya & Kabir" || s.Order != "CUSTOM" {
		t.Fatalf("manual summary = %+v", s)
	}

	// From the order alone: it has only photo 1, which is said, not guessed.
	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/love-couple-frame", token,
		map[string]string{"order_number": "T3DPS-118094", "format": "png"})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "There is no photo 2") {
		t.Fatalf("missing photo = %d %s", rr.Code, rr.Body.String())
	}

	// A phrase that is not one of the five, and a missing name.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, lcfForm(t, token, map[string]string{"phrase": "Hello", "name_1": "A", "name_2": "B"}, []int{1, 2, 3, 4}, photo))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "is not one of the 5") {
		t.Fatalf("bad phrase = %d %s", rr.Code, rr.Body.String())
	}
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, lcfForm(t, token, map[string]string{"phrase": "1", "name_1": "A"}, []int{1, 2, 3, 4}, photo))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "Enter both names") {
		t.Fatalf("one name = %d %s", rr.Code, rr.Body.String())
	}

	// An unknown order.
	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/love-couple-frame", token,
		map[string]string{"order_number": "999999"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown order = %d %s", rr.Code, rr.Body.String())
	}
}
