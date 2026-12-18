package photoframe

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// iPhones upload HEIC; the shop's orders carry them as photo links.
func TestDecodePhotoReadsHEIC(t *testing.T) {
	data, err := os.ReadFile("testdata/sample.heic")
	if err != nil {
		t.Fatal(err)
	}
	img, err := DecodePhoto(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if b := img.Bounds(); b.Dx() == 0 || b.Dy() == 0 {
		t.Fatalf("empty image %v", b)
	}
}

// A HEIC whose header names a brand the decoder does not register ("mif1")
// is still tried as HEIC.
func TestDecodePhotoReadsHEICWhateverItsBrand(t *testing.T) {
	data, err := os.ReadFile("testdata/sample.heic")
	if err != nil {
		t.Fatal(err)
	}
	renamed := bytes.Clone(data)
	copy(renamed[8:12], "mif1")
	if _, err := DecodePhoto(renamed); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

func TestDecodePhotoNamesEveryFormatWhenItCannotRead(t *testing.T) {
	_, err := DecodePhoto([]byte("not an image"))
	if err == nil || !strings.Contains(err.Error(), "JPEG, PNG, WebP or HEIC") {
		t.Fatalf("err = %v", err)
	}
}
