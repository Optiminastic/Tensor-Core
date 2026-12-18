package httpapi

import (
	"bytes"
	"image"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/auth"
)

func convertForm(t *testing.T, token string, data []byte, longEdge string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("image", "photo.heic")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	if longEdge != "" {
		_ = w.WriteField("long_edge", longEdge)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/product-creation/convert-photo", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

// A HEIC the browser cannot open comes back as a JPEG no longer than asked.
func TestIntegrationConvertPhotoTurnsHEICIntoJPEG(t *testing.T) {
	store := setupStore(t)
	seedAll(t, store)
	minter := newTokenMinter(t)
	router := testServer(t, store, auth.NewGuards(minter.verifier, ""))
	token := minter.mint(t, []string{auth.ProductionRead.Key()})
	heic, err := os.ReadFile("../photoframe/testdata/sample.heic")
	if err != nil {
		t.Fatal(err)
	}

	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, convertForm(t, token, heic, "40"))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("convert = %d %s", rr.Code, rr.Body.String())
	}
	img, err := jpeg.Decode(bytes.NewReader(rr.Body.Bytes()))
	if err != nil {
		t.Fatalf("not a JPEG: %v", err)
	}
	if b := img.Bounds(); max(b.Dx(), b.Dy()) != 40 {
		t.Fatalf("long edge = %v", b)
	}

	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, convertForm(t, token, []byte("not an image"), ""))
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "HEIC") {
		t.Fatalf("bad image = %d %s", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, convertForm(t, minter.mint(t, nil), heic, ""))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("without permission = %d", rr.Code)
	}
}

func TestFitLongEdgeKeepsTheShape(t *testing.T) {
	out := fitLongEdge(image.NewRGBA(image.Rect(0, 0, 3000, 4000)), 2400)
	if b := out.Bounds(); b.Dx() != 1800 || b.Dy() != 2400 {
		t.Fatalf("bounds = %v", b)
	}
	small := image.NewRGBA(image.Rect(0, 0, 100, 50))
	if fitLongEdge(small, 2400) != image.Image(small) {
		t.Fatal("a small image was resized")
	}
}
