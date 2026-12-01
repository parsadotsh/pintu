package icon

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestIcons(t *testing.T) {
	decode := func(b []byte, size int) image.Image {
		t.Helper()
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil || img.Bounds().Dx() != size || img.Bounds().Dy() != size {
			t.Fatalf("icon at %d: %v %v", size, err, img.Bounds())
		}
		return img
	}
	// Full-bleed: opaque cream to the corners, with the dark doorway and
	// the orange door in it.
	app := decode(AppPNG(180), 180)
	for _, c := range [][2]int{{0, 0}, {179, 0}, {0, 179}, {179, 179}} {
		r, g, b, a := app.At(c[0], c[1]).RGBA()
		if a>>8 != 255 || r>>8 < 225 || g>>8 < 225 || b>>8 < 220 {
			t.Fatalf("corner %v is %v, want opaque cream", c, app.At(c[0], c[1]))
		}
	}
	var dark, orange int
	for y := 0; y < 180; y++ {
		for x := 0; x < 180; x++ {
			r, g, b, _ := app.At(x, y).RGBA()
			r, g, b = r>>8, g>>8, b>>8
			if r < 70 && g < 45 && b < 30 {
				dark++
			}
			if r > 220 && g > 100 && g < 190 && b < 90 {
				orange++
			}
		}
	}
	if dark < 180*180/20 || orange < 180*180/40 {
		t.Fatalf("doorway %d px, door %d px", dark, orange)
	}
	if !bytes.Equal(AppPNG(1024), appSrc) {
		t.Fatal("the 1024 px icon is re-encoded")
	}
	// macOS: transparent margin, opaque tile.
	mac := decode(MacPNG(64), 64)
	if _, _, _, a := mac.At(1, 1).RGBA(); a != 0 {
		t.Fatalf("mac icon corner %v, want transparent", mac.At(1, 1))
	}
	if _, _, _, a := mac.At(32, 12).RGBA(); a>>8 != 255 {
		t.Fatalf("mac icon tile %v, want opaque", mac.At(32, 12))
	}

	// Menu bar: transparent around; the open door's doorway is empty, its
	// frame and the swung door are solid.
	at := func(img image.Image, u, v float64) uint32 {
		s := float64(img.Bounds().Dx())
		_, _, _, a := img.At(int(((u/24-0.5)*1.45+0.5)*s), int(((v/24-0.5)*1.45+0.5)*s)).RGBA()
		return a >> 8
	}
	closed, _ := png.Decode(bytes.NewReader(TrayPNG(88, false)))
	open, err := png.Decode(bytes.NewReader(TrayPNG(88, true)))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := closed.At(0, 0).RGBA(); a != 0 {
		t.Fatal("tray icon corner not transparent")
	}
	if at(closed, 10, 15) != 255 || at(closed, 14.05, 12.4) != 0 {
		t.Fatal("closed door: body or knob wrong")
	}
	if at(open, 13.6, 12) != 0 || at(open, 17.2, 12) != 255 || at(open, 7.4, 16) != 255 {
		t.Fatalf("open door: doorway %d, frame %d, swung door %d", at(open, 13.6, 12), at(open, 17.2, 12), at(open, 7.4, 16))
	}
	ico := TrayICO(32, false)
	if !bytes.Equal(ico[:4], []byte{0, 0, 1, 0}) || !bytes.Equal(ico[22:26], []byte("\x89PNG")) {
		t.Fatalf("bad ICO header % x", ico[:26])
	}
}
