package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/Optiminastic/tensor-core/internal/production"
)

// An uploaded photo is named by its hash alone: nothing else in storage can
// be reached through a lamp line.
func TestUploadedPhotoReferenceIsOnlyAHash(t *testing.T) {
	s := &Server{}
	for _, ref := range []string{
		uploadedPhotoScheme + "../../secrets",
		uploadedPhotoScheme + "ABCDEF0123456789ABCDEF0123456789",
		uploadedPhotoScheme + "0123",
	} {
		if _, err := s.loadLampPhoto(context.Background(), ref); err == nil ||
			!strings.Contains(err.Error(), "not valid") {
			t.Errorf("%q: want a refusal, got %v", ref, err)
		}
	}
	if got := uploadedPhotoKey("0123456789abcdef0123456789abcdef"); got != "product-creation/uploads/0123456789abcdef0123456789abcdef.jpg" {
		t.Errorf("key = %q", got)
	}
}

// The stored line of a manual moon reads back as its photo and words.
func TestLampLineReadsAnUploadedPhoto(t *testing.T) {
	sku := "3DMS01-6P"
	ref := uploadedPhotoScheme + "0123456789abcdef0123456789abcdef"
	photo, text, _ := lampLine(production.LineItem{SKU: &sku, Properties: []production.LineProp{
		{Name: "file-1", Value: ref}, {Name: "text-moon", Value: "Priya & Sahil"},
	}})
	if photo != ref || text != "Priya & Sahil" {
		t.Errorf("got photo %q text %q", photo, text)
	}
}
