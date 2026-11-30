package icon

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestIcons(t *testing.T) {
	img, err := png.Decode(bytes.NewReader(AppPNG(180)))
	if err != nil || img.Bounds().Dx() != 180 {
		t.Fatalf("app icon: %v", err)
	}
	px := func(u float64) int { return int(u / 24 * 180) } // 24-unit box → pixels
	gold := func(x, y int) bool {
		r, g, _, _ := img.At(x, y).RGBA()
		return r>>8 == uint32(Foreground.R) && g>>8 == uint32(Foreground.G)
	}
	// The top corner is the tile's top colour; the door is gold; its knob
	// and the cut-off corner above the door are tile.
	if r, _, _, _ := img.At(2, 1).RGBA(); r>>8 != uint32(TileTop.R) {
		t.Fatalf("corner pixel %v", img.At(2, 1))
	}
	if !gold(px(10), px(15)) {
		t.Fatalf("door pixel %v", img.At(px(10), px(15)))
	}
	if gold(px(14.05), px(12.4)) || gold(px(8), px(5.3)) {
		t.Fatal("the knob or the rounded corner is gold")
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
