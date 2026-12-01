package imagex

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func pngOf(t *testing.T, w, h int, alpha bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if alpha && x < w/2 {
				a = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), uint8(x + y), a})
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func TestPrepare(t *testing.T) {
	// A 2880×1800 screenshot: down to 1568 on the long side, as JPEG.
	r, err := Prepare(pngOf(t, 2880, 1800, false), Options{})
	if err != nil || r.W != 1568 || r.H != 980 || r.MIMEType != "image/jpeg" || r.OrigW != 2880 || r.Format != "png" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(r.Data)); err != nil {
		t.Fatal(err)
	}
	if s := r.Scale(); s < 0.54 || s > 0.55 {
		t.Fatalf("scale %v", s)
	}
	// A crop comes at full resolution when it fits.
	r, err = Prepare(pngOf(t, 2880, 1800, false), Options{Crop: &Crop{X: 100, Y: 200, Width: 600, Height: 300}})
	if err != nil || r.W != 600 || r.H != 300 || r.Scale() != 1 || r.Crop.X != 100 {
		t.Fatalf("crop: %+v %v", r, err)
	}
	// …clipped to the image.
	r, _ = Prepare(pngOf(t, 400, 300, false), Options{Crop: &Crop{X: 300, Y: 200, Width: 500, Height: 500}})
	if r.W != 100 || r.H != 100 {
		t.Fatalf("clipped crop: %dx%d", r.W, r.H)
	}
	if _, err := Prepare(pngOf(t, 400, 300, false), Options{Crop: &Crop{X: 500, Y: 0, Width: 10, Height: 10}}); err == nil {
		t.Fatal("crop outside the image")
	}
	// max_size asks for more detail, never upscales.
	r, _ = Prepare(pngOf(t, 2880, 1800, false), Options{MaxSize: 2400})
	if r.W != 2400 {
		t.Fatalf("max_size: %d", r.W)
	}
	r, _ = Prepare(pngOf(t, 300, 200, false), Options{MaxSize: 4000})
	if r.W != 300 {
		t.Fatalf("upscaled: %d", r.W)
	}
	// Transparency stays (PNG).
	r, _ = Prepare(pngOf(t, 300, 200, true), Options{})
	if r.MIMEType != "image/png" {
		t.Fatalf("transparent: %s", r.MIMEType)
	}
	// Not an image.
	if _, err := Prepare([]byte("hello"), Options{}); err == nil {
		t.Fatal("text decoded as an image")
	}
}

// Noise can't compress: the result still fits a tool result.
func TestStaysSmall(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 3000, 3000))
	for i := range img.Pix {
		img.Pix[i] = uint8(i*2654435761>>13) | 0
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	r, err := Prepare(b.Bytes(), Options{MaxSize: 8000})
	if err != nil || len(r.Data) > maxBytes {
		t.Fatalf("%d bytes %v", len(r.Data), err)
	}
}

func TestSniff(t *testing.T) {
	for want, b := range map[string]string{"png": "\x89PNG\r\n\x1a\nxxxx", "jpeg": "\xff\xd8\xff\xe0", "gif": "GIF89a..", "webp": "RIFF\x00\x00\x00\x00WEBPVP8 ", "heic": "\x00\x00\x00\x18ftypheic", "": "hello world"} {
		if got := Sniff([]byte(b)); got != want {
			t.Errorf("%q: %q, want %q", b, got, want)
		}
	}
}
