// Package icon draws Sesame's icons (a keyhole) at any size, so the
// repository carries no binary image assets.
package icon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// Brand colours.
var (
	Background = color.NRGBA{0x1d, 0x1b, 0x18, 0xff} // warm ink
	Foreground = color.NRGBA{0xee, 0xd9, 0xb0, 0xff} // sesame
)

// keyhole reports coverage of the unit-square point (x, y) by the keyhole
// glyph, scaled by s around the centre.
func keyhole(x, y, s float64) bool {
	x = (x-0.5)/s + 0.5
	y = (y-0.5)/s + 0.5
	const cx, cy, r = 0.5, 0.40, 0.17
	if (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r {
		return true
	}
	// Tapered slot below the circle.
	const top, bottom = 0.45, 0.78
	if y >= top && y <= bottom {
		t := (y - top) / (bottom - top)
		half := 0.065 + t*0.06
		return math.Abs(x-cx) <= half
	}
	return false
}

// render draws size×size pixels with 4×4 supersampling.
func render(size int, scale float64, bg, fg color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			hits := 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					if keyhole(x, y, scale) {
						hits++
					}
				}
			}
			a := float64(hits) / (ss * ss)
			img.SetNRGBA(px, py, blend(bg, fg, a))
		}
	}
	return img
}

func blend(bg, fg color.NRGBA, a float64) color.NRGBA {
	if bg.A == 0 {
		return color.NRGBA{fg.R, fg.G, fg.B, uint8(float64(fg.A) * a)}
	}
	mix := func(b, f uint8) uint8 { return uint8(float64(b)*(1-a) + float64(f)*a + 0.5) }
	return color.NRGBA{mix(bg.R, fg.R), mix(bg.G, fg.G), mix(bg.B, fg.B), 0xff}
}

func encode(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// AppPNG returns the full-bleed app icon (home screen, manifest). The glyph
// stays inside the maskable-icon safe zone.
func AppPNG(size int) []byte { return encode(render(size, 0.9, Background, Foreground)) }

// TrayPNG returns a black-on-transparent template icon for the menu bar.
func TrayPNG(size int) []byte {
	return encode(render(size, 1.15, color.NRGBA{}, color.NRGBA{0, 0, 0, 0xff}))
}

// TrayICO wraps a tray PNG in an ICO container (Windows needs ICO).
func TrayICO(size int) []byte {
	p := encode(render(size, 1.15, color.NRGBA{}, color.NRGBA{0xff, 0xff, 0xff, 0xff}))
	var b bytes.Buffer
	dim := byte(size)
	if size >= 256 {
		dim = 0
	}
	binary.Write(&b, binary.LittleEndian, struct{ Reserved, Type, Count uint16 }{0, 1, 1})
	binary.Write(&b, binary.LittleEndian, struct {
		W, H, Colors, Reserved byte
		Planes, BPP            uint16
		Size, Offset           uint32
	}{dim, dim, 0, 0, 1, 32, uint32(len(p)), 6 + 16})
	b.Write(p)
	return b.Bytes()
}

// MacPNG returns the macOS app icon: the keyhole on a rounded tile inside
// the standard transparent margin (824 of 1024 points, 22% corner radius).
func MacPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	const inset, radius = 100.0 / 1024, 185.0 / 1024
	inTile := func(x, y float64) bool {
		lo, hi := inset, 1-inset
		if x < lo || x > hi || y < lo || y > hi {
			return false
		}
		cx := math.Max(lo+radius, math.Min(x, hi-radius))
		cy := math.Max(lo+radius, math.Min(y, hi-radius))
		return (x-cx)*(x-cx)+(y-cy)*(y-cy) <= radius*radius
	}
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			tile, glyph := 0, 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					if inTile(x, y) {
						tile++
						if keyhole(x, y, 0.72) {
							glyph++
						}
					}
				}
			}
			if tile == 0 {
				continue
			}
			c := blend(Background, Foreground, float64(glyph)/float64(tile))
			c.A = uint8(float64(tile) / (ss * ss) * 255)
			img.SetNRGBA(px, py, c)
		}
	}
	return encode(img)
}
