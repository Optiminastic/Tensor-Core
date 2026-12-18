package httpapi

import (
	"bytes"
	"image"
	pngenc "image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/auth"
)

// dnpfForm is a multipart DNPF request with the given sides uploaded.
func dnpfForm(t *testing.T, token string, fields map[string]string, sides []string, data []byte) *http.Request {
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
	req := httptest.NewRequest(http.MethodPost, "/brands/gifting/product-creation/dnp-photo-frame", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

// Two uploaded photos make the frame with no order at all; the order number,
// when typed, only names the file.
func TestIntegrationDNPFrameFromUploadedPhotos(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	var png bytes.Buffer
	_ = pngenc.Encode(&png, image.NewRGBA(image.Rect(0, 0, 60, 90)))

	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, dnpfForm(t, token, map[string]string{"format": "png"}, []string{"left", "right"}, png.Bytes()))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("preview = %d %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Header().Get("Content-Disposition"), "CUSTOM_DNP.png") {
		t.Fatalf("file name = %q", rr.Header().Get("Content-Disposition"))
	}

	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, dnpfForm(t, token, map[string]string{"format": "pdf", "order_number": `T3DPS-117"/1`}, []string{"left", "right"}, png.Bytes()))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf = %d %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Header().Get("Content-Disposition"), `"T3DPS-1171_DNP.pdf"`) {
		t.Fatalf("file name = %q", rr.Header().Get("Content-Disposition"))
	}

	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, dnpfForm(t, token, map[string]string{"format": "png"}, []string{"left"}, png.Bytes()))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "Upload the right photo.") {
		t.Fatalf("one side = %d %s", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, dnpfForm(t, token, map[string]string{"format": "png"}, []string{"left", "right"}, []byte("not an image")))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "not a JPEG, PNG, WebP or HEIC") {
		t.Fatalf("bad image = %d %s", rr.Code, rr.Body.String())
	}
}
