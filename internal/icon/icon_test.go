package icon

import (
	"bytes"
	"image/png"
	"testing"
)

func TestIcons(t *testing.T) {
	img, err := png.Decode(bytes.NewReader(AppPNG(180)))
	if err != nil || img.Bounds().Dx() != 180 {
		t.Fatalf("app icon: %v", err)
	}
	// The top corner is the tile's top colour; the seed's round bottom is
	// the seed colour.
	if r, _, _, _ := img.At(2, 1).RGBA(); r>>8 != uint32(TileTop.R) {
		t.Fatalf("corner pixel %v", img.At(2, 1))
	}
	if r, g, _, _ := img.At(90, 104).RGBA(); r>>8 != uint32(Foreground.R) || g>>8 != uint32(Foreground.G) {
		t.Fatalf("seed pixel %v", img.At(90, 104))
	}
	// Outside the seed, beside its tip, is still tile.
	if r, _, _, _ := img.At(60, 45).RGBA(); r>>8 == uint32(Foreground.R) {
		t.Fatalf("pixel beside the tip is seed-coloured: %v", img.At(60, 45))
	}
	tray, err := png.Decode(bytes.NewReader(TrayPNG(44)))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, a := tray.At(0, 0).RGBA(); a != 0 {
		t.Fatal("tray icon corner not transparent")
	}
	ico := TrayICO(32)
	if !bytes.Equal(ico[:4], []byte{0, 0, 1, 0}) || !bytes.Equal(ico[22:26], []byte("\x89PNG")) {
		t.Fatalf("bad ICO header % x", ico[:26])
	}
}
