package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	pngenc "image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/photosheet"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// Uploaded photos replace an order's own, at each photo line's size, once per
// copy - and fill a crossword line that has no photo link at all.
func TestUploadedPhotosReplaceTheOrdersOwn(t *testing.T) {
	lines := []production.LineItem{
		sheetLine("PFM-1", 2, "PHOTO - 1", "https://x/a.jpg"),
		sheetLine("FCF-RED", 1, "photo_frames", "6"),
		sheetLine("DNPF-GLD", 1, "LEFT PHOTO", "https://x/c.jpg"),
	}
	raw, _ := json.Marshal(lines)
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	uploads := []sheetUpload{{n: 1, img: img}, {n: 2, img: img}}
	photos, skipped := orderPhotos(gen.Order{OrderNumber: "T3DPS-116894", LineItems: raw}, builtinRulesForSKU, uploads)
	// PFM: 2 copies x 2 uploads; FCF: 1 copy x 2 uploads. The DNP frame is not a sheet product.
	if len(photos) != 6 || len(skipped) != 0 {
		t.Fatalf("photos = %d, skipped = %v", len(photos), skipped)
	}
	for _, p := range photos {
		if p.url != "" || p.img == nil {
			t.Fatalf("a customer link was used: %+v", p)
		}
	}
	if photos[0].label != "116894 PFM-1 upload 1" || photos[4].spec != (photoSpec{w: 71, h: 54}) {
		t.Fatalf("first = %q, crossword = %+v", photos[0].label, photos[4].spec)
	}
}

func TestAnUploadForAnOrderWithNoPhotoProductIsNamed(t *testing.T) {
	raw, _ := json.Marshal([]production.LineItem{sheetLine("DNPF-GLD", 1)})
	uploads := []sheetUpload{{n: 1, img: image.NewRGBA(image.Rect(0, 0, 1, 1))}}
	photos, skipped := orderPhotos(gen.Order{OrderNumber: "T3DPS-1", LineItems: raw}, builtinRulesForSKU, uploads)
	if len(photos) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0], "uploaded photo was not used") {
		t.Fatalf("photos = %d, skipped = %v", len(photos), skipped)
	}
}

// sheetForm is a multipart custom photo request: one PNG per entry of orders.
func sheetForm(t *testing.T, path, token, typed string, orders []string, data []byte) *http.Request {
	t.Helper()
	return sheetFormWith(t, path, token, map[string]string{"order_numbers": typed}, orders, data)
}

// sheetFormWith is sheetForm with any fields; format defaults to png.
func sheetFormWith(t *testing.T, path, token string, fields map[string]string, orders []string, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if fields["format"] == "" {
		fields["format"] = "png"
	}
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for i, o := range orders {
		part, err := w.CreateFormFile("image_"+strconv.Itoa(i), "upload.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
		_ = w.WriteField("orders_"+strconv.Itoa(i), o)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func TestIntegrationAnUploadedPhotoPrintsForTheOrdersItNames(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	ctx := context.Background()
	magnet := seedOrder(t, store, 9101, []map[string]any{{"sku": "PFM-1", "quantity": 1,
		"properties": []map[string]any{{"name": "PHOTO - 1", "value": "https://photos.invalid/never-fetched.jpg"}}}})
	crossword := seedOrder(t, store, 9102, []map[string]any{{"sku": "FCF-RED", "quantity": 1,
		"properties": []map[string]any{{"name": "photo_frames", "value": "3"}}}})
	if _, err := store.Pool.Exec(ctx, `UPDATE orders SET brand_slug = 'gifting' WHERE id = ANY($1)`,
		[]uuid.UUID{magnet, crossword}); err != nil {
		t.Fatalf("brand: %v", err)
	}
	var magnetNo, crosswordNo string
	_ = store.Pool.QueryRow(ctx, `SELECT order_number FROM orders WHERE id = $1`, magnet).Scan(&magnetNo)
	_ = store.Pool.QueryRow(ctx, `SELECT order_number FROM orders WHERE id = $1`, crossword).Scan(&crosswordNo)

	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	path := "/brands/gifting/product-creation/custom-photo"
	var png bytes.Buffer
	_ = pngenc.Encode(&png, image.NewRGBA(image.Rect(0, 0, 40, 30)))

	// No order typed: the one image names both orders, and they join the run.
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, sheetForm(t, path, token, "", []string{magnetNo + ", " + crosswordNo + ", 999999"}, png.Bytes()))
	if rr.Code != http.StatusOK {
		t.Fatalf("sheet = %d %s", rr.Code, rr.Body.String())
	}
	var sum sheetSummary
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Photo-Sheet")), &sum); err != nil {
		t.Fatalf("summary: %v", err)
	}
	if sum.Photos != 2 || len(sum.Skipped) != 1 || !strings.Contains(sum.Skipped[0], "no order 999999") {
		t.Fatalf("summary = %+v", sum)
	}

	// The editor: where each box is, then one photo alone, with an edit.
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, sheetFormWith(t, path, token, map[string]string{"format": "layout"}, []string{magnetNo + "," + crosswordNo}, png.Bytes()))
	var layout struct {
		Width, Height int
		Boxes         []photosheet.PreviewBox
	}
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &layout) != nil || len(layout.Boxes) != 2 || layout.Width == 0 {
		t.Fatalf("layout = %d %s", rr.Code, rr.Body.String())
	}
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, sheetFormWith(t, path, token, map[string]string{
		"format": "tile", "key": layout.Boxes[0].Key, "adjust": `{"` + layout.Boxes[0].Key + `":{"x":0.5,"zoom":2}}`,
	}, []string{magnetNo + "," + crosswordNo}, png.Bytes()))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("tile = %d %s", rr.Code, rr.Body.String())
	}
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, sheetFormWith(t, path, token, map[string]string{"format": "tile", "key": "99"}, []string{magnetNo}, png.Bytes()))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown tile = %d %s", rr.Code, rr.Body.String())
	}
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, sheetFormWith(t, path, token, map[string]string{"format": "pdf", "adjust": "{nope"}, []string{magnetNo}, png.Bytes()))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad adjust = %d %s", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, sheetForm(t, path, token, magnetNo, []string{magnetNo}, []byte("not an image")))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "Uploaded photo 1") {
		t.Fatalf("bad image = %d %s", rr.Code, rr.Body.String())
	}
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, sheetForm(t, path, token, magnetNo, []string{" "}, png.Bytes()))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "enter the order") {
		t.Fatalf("no order = %d %s", rr.Code, rr.Body.String())
	}
}
