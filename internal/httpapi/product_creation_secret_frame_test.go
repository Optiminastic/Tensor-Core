package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	pngenc "image/png"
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

func TestSMFValuesReadsTheStoresOptionNames(t *testing.T) {
	lines, _ := json.Marshal([]map[string]any{
		{"sku": "DNP-RED", "product_name": "Plank", "properties": []map[string]string{{"name": "Light", "value": "OFF"}}},
		{"sku": "SMF", "product_name": "Secret Message Frame", "properties": []map[string]string{
			{"name": "_has_gpo", "value": "1"},
			{"name": "Light", "value": "ON"},
			{"name": "message2", "value": "Even Forever Is Too Short With You"},
			{"name": "top-photo", "value": "https://example.com/t.jpg"},
			{"name": "bottom-photo", "value": "https://example.com/b.jpg"},
		}},
	})
	v, problem := smfValues(orderWithLines(string(lines)))
	if problem != "" {
		t.Fatal(problem)
	}
	if v.light != "ON" || v.message2 != "Even Forever Is Too Short With You" ||
		v.top != "https://example.com/t.jpg" || v.bottom != "https://example.com/b.jpg" {
		t.Fatalf("read %+v", v)
	}
	if _, problem := smfValues(orderWithLines(`[{"sku":"DNP-RED"}]`)); !strings.Contains(problem, "no Secret Message Frame") {
		t.Fatalf("an order without SMF: %q", problem)
	}
}

func TestSecretFrameChoicesFollowTheLight(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	lit, ok := secretFrameChoices(c, smfOrderValues{light: "ON", message2: "Don’t Ever Let Go Of My Hand"}, "", "")
	if !ok || !lit.LightOn || lit.Message.Number != 3 {
		t.Fatalf("light on = %+v %v", lit, ok)
	}
	unlit, ok := secretFrameChoices(c, smfOrderValues{light: "OFF", message: "My Love"}, "", "")
	if !ok || unlit.LightOn || unlit.Message.Number != 4 {
		t.Fatalf("light off = %+v %v", unlit, ok)
	}
	// The operator's choice wins over the order's.
	changed, ok := secretFrameChoices(c, smfOrderValues{light: "ON", message2: "Don't Ever Let Go Of My Hand"}, "off", "1")
	if !ok || changed.LightOn || changed.Message.Number != 1 {
		t.Fatalf("override = %+v %v", changed, ok)
	}
	// No Light option at all: a light-on message says the light was chosen.
	inferred, ok := secretFrameChoices(c, smfOrderValues{message2: "Every Day I Love You A Little More"}, "", "")
	if !ok || !inferred.LightOn {
		t.Fatalf("inferred = %+v %v", inferred, ok)
	}
}

func smfPhoto(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 80, 60))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{0, 0, 200, 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	_ = pngenc.Encode(&buf, img)
	return buf.Bytes()
}

func smfForm(t *testing.T, token string, fields map[string]string, sides []string, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for _, side := range sides {
		part, err := w.CreateFormFile("image_"+side, side+".png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/brands/gifting/product-creation/secret-message-frame", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func seedSMFOrder(t *testing.T, store *db.Store, number string, props []map[string]string) {
	t.Helper()
	lines, _ := json.Marshal([]map[string]any{{
		"sku": "SMF", "product_name": "Secret Message Frame", "quantity": 1, "unit": "pcs", "properties": props,
	}})
	if _, err := store.Pool.Exec(context.Background(), `
		INSERT INTO orders (id, brand_slug, shopify_order_id, order_number, source, line_items,
		                    placed_at, financial_status, total_price, currency, status)
		VALUES ($1, 'gifting', $2, $3, 'seed', $4, now(), 'paid', 0, 'INR', 'imported')`,
		uuid.New(), shopifyID.Add(1), number, lines); err != nil {
		t.Fatalf("seed order: %v", err)
	}
}

func secretSummary(t *testing.T, rr *httptest.ResponseRecorder) secretFrameSummary {
	t.Helper()
	var s secretFrameSummary
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Secret-Frame")), &s); err != nil {
		t.Fatalf("X-Secret-Frame = %q", rr.Header().Get("X-Secret-Frame"))
	}
	return s
}

// The light decides the paper: a lit frame's one A4 page holds the photo
// sheet and the secret words, an unlit one's the photo sheet only.
func TestIntegrationSecretMessageFrame(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	photo := smfPhoto(t)

	seedSMFOrder(t, store, "T3DPS-118093", []map[string]string{
		{"name": "Light", "value": "ON"},
		{"name": "message2", "value": "Even Forever Is Too Short With You"},
		{"name": "top-photo", "value": "https://example.invalid/top.jpg"},
	})

	// The order's Light and message, with the operator's photos.
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, smfForm(t, token, map[string]string{
		"format": "pdf", "order_number": "118093", "from_order": "true",
	}, []string{"top", "bottom"}, photo))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("lit pdf = %d %s", rr.Code, rr.Body.String())
	}
	if s := secretSummary(t, rr); s.Light != "ON" || s.Message != 2 || s.Sheets != 2 || s.Order != "T3DPS-118093" {
		t.Fatalf("summary = %+v", s)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("/Count 1 ")) || !bytes.Contains(rr.Body.Bytes(), []byte("SECRET WORDS")) {
		t.Fatal("a lit frame's PDF is not one page holding the photo sheet and the secret words")
	}

	// Manual: light off, one page, no order read.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, smfForm(t, token, map[string]string{
		"format": "pdf", "light": "OFF", "message": "Don’t Go", "order_number": "CUSTOM-1",
	}, []string{"top", "bottom"}, photo))
	if rr.Code != http.StatusOK {
		t.Fatalf("manual pdf = %d %s", rr.Code, rr.Body.String())
	}
	if s := secretSummary(t, rr); s.Light != "OFF" || s.Message != 3 || s.Sheets != 1 {
		t.Fatalf("manual summary = %+v", s)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("/Count 1")) ||
		!strings.Contains(rr.Header().Get("Content-Disposition"), "CUSTOM-1_SMF.pdf") {
		t.Fatalf("manual: want one page named CUSTOM-1_SMF.pdf, got %q", rr.Header().Get("Content-Disposition"))
	}

	// From the order alone: it has no bottom photo, which is said, not guessed.
	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/secret-message-frame", token,
		map[string]string{"order_number": "T3DPS-118093", "format": "png"})
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "There is no bottom photo") {
		t.Fatalf("missing photo = %d %s", rr.Code, rr.Body.String())
	}

	// A message that is not one of the five.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, smfForm(t, token, map[string]string{"light": "ON", "message": "Hello"}, []string{"top", "bottom"}, photo))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "is not one of the 5") {
		t.Fatalf("bad message = %d %s", rr.Code, rr.Body.String())
	}

	// An order with no Secret Message Frame.
	rr = doJSON(router, http.MethodPost, "/brands/gifting/product-creation/secret-message-frame", token,
		map[string]string{"order_number": "999999"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown order = %d %s", rr.Code, rr.Body.String())
	}
}
