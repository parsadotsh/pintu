//go:build windows

package screen

import (
	"bytes"
	"image/png"
	"testing"
)

func TestCaptureDisplay(t *testing.T) {
	data, _, err := Capture(Target{Cursor: true})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() < 200 {
		t.Fatalf("%v, %v", img.Bounds(), err)
	}
	if _, _, err := Capture(Target{Display: 99}); err == nil {
		t.Error("captured display 99")
	}
	wins, err := Windows()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d windows: %+v", len(wins), wins)
}
