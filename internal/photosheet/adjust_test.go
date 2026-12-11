package photosheet

import (
	"bytes"
	"image"
	"image/color"
	_ "image/png"
	"testing"
)

// twoTone is a 2:1 photo, red on the left half and blue on the right.
func twoTone() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			c := color.RGBA{0xff, 0, 0, 0xff}
			if x >= 100 {
				c = color.RGBA{0, 0, 0xff, 0xff}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// A square box shows the middle of a wide photo; moving the picture right
// shows its left (red) half, moving it left its right (blue) half.
func TestAdjustMovesThePhotoInItsBox(t *testing.T) {
	it := Item{Image: twoTone(), WMM: 20, HMM: 20}
	centre := Tile(it, 100)
	w, h := centre.Bounds().Dx(), centre.Bounds().Dy()
	if l, r := centre.RGBAAt(1, h/2), centre.RGBAAt(w-2, h/2); l.R < 200 || r.B < 200 {
		t.Fatalf("centred: left %v right %v, want red then blue", l, r)
	}
	it.Adjust = Adjust{X: 1}
	if c := Tile(it, 100).RGBAAt(w-2, h/2); c.R < 200 || c.B > 50 {
		t.Fatalf("moved right: right edge %v, want red", c)
	}
	it.Adjust = Adjust{X: -1}
	if c := Tile(it, 100).RGBAAt(1, h/2); c.B < 200 || c.R > 50 {
		t.Fatalf("moved left: left edge %v, want blue", c)
	}
	it.Adjust = Adjust{X: 5, Zoom: 99} // clamped, never a panic or a blank
	if c := Tile(it, 100).RGBAAt(w/2, h/2); c == (color.RGBA{0xff, 0xff, 0xff, 0xff}) {
		t.Fatalf("an out-of-range edit drew nothing")
	}
}

func TestPreviewBoxesMatchThePreview(t *testing.T) {
	items := []Item{{WMM: 65, HMM: 105, Key: "0"}, {WMM: 41, HMM: 41, Circle: true, Key: "1"}}
	sheets, err := Layout(items)
	if err != nil {
		t.Fatal(err)
	}
	w, h, boxes := PreviewBoxes(sheets, PreviewDPI)
	png, _ := PreviewPNG(sheets, PreviewDPI)
	cfg, _, err := image.DecodeConfig(bytesReader(png))
	if err != nil || cfg.Width != w || cfg.Height != h {
		t.Fatalf("boxes say %dx%d, the preview is %dx%d (%v)", w, h, cfg.Width, cfg.Height, err)
	}
	if len(boxes) != 2 {
		t.Fatalf("boxes = %+v", boxes)
	}
	for _, b := range boxes {
		if b.Left < 0 || b.Top < 0 || b.Left+b.Width > w || b.Top+b.Height > h || b.Width < 10 {
			t.Fatalf("box outside the preview: %+v", b)
		}
	}
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
