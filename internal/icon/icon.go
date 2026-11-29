// Package icon draws Sesame's icons (a gold seed on a graphite tile) at
// any size, so the repository carries no binary image assets.
package icon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// Brand colours: the tile is a vertical graphite gradient.
var (
	TileTop    = color.NRGBA{0x3b, 0x3b, 0x41, 0xff}
	TileBottom = color.NRGBA{0x17, 0x17, 0x1a, 0xff}
	Background = color.NRGBA{0x29, 0x29, 0x2d, 0xff} // the tile's middle, for flat uses
	Foreground = color.NRGBA{0xe4, 0xb6, 0x5a, 0xff} // the seed
)

// The seed, in the 24-unit box of the Sesame mark: a pointed top at
// (12, 5.4), sides along a cubic curve down to y = 13.9, and a round
// bottom of radius 4.1 centred at (12, 13.9).
var seedSide = [4][2]float64{{12, 5.4}, {14.9, 8}, {16.1, 11.5}, {16.1, 13.9}}

func bez(t float64, i int) float64 {
	u := 1 - t
	p := seedSide
	return u*u*u*p[0][i] + 3*u*u*t*p[1][i] + 3*u*t*t*p[2][i] + t*t*t*p[3][i]
}

// seed reports coverage of the unit-square point (x, y) by the seed glyph,
// scaled by s around the centre of the box.
func seed(x, y, s float64) bool {
	x = ((x-0.5)/s + 0.5) * 24
	y = ((y-0.5)/s + 0.5) * 24
	const cx, cy, r = 12, 13.9, 4.1
	switch {
	case y >= cy:
		return (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r
	case y < 5.4:
		return false
	}
	// The side's y grows with t: find t for this y, then the half width.
	lo, hi := 0.0, 1.0
	for i := 0; i < 24; i++ {
		mid := (lo + hi) / 2
		if bez(mid, 1) < y {
			lo = mid
		} else {
			hi = mid
		}
	}
	return math.Abs(x-cx) <= bez(lo, 0)-cx
}

// tileColour returns the gradient colour at height t (0 top, 1 bottom).
func tileColour(t float64) color.NRGBA {
	t = math.Max(0, math.Min(1, t))
	mix := func(a, b uint8) uint8 { return uint8(float64(a)*(1-t) + float64(b)*t + 0.5) }
	return color.NRGBA{mix(TileTop.R, TileBottom.R), mix(TileTop.G, TileBottom.G), mix(TileTop.B, TileBottom.B), 0xff}
}

// render draws size×size pixels with 4×4 supersampling. A zero bg is
// transparent; otherwise the background is the graphite gradient.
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
					if seed(x, y, scale) {
						hits++
					}
				}
			}
			a := float64(hits) / (ss * ss)
			b := bg
			if b.A != 0 {
				b = tileColour((float64(py) + 0.5) / float64(size))
			}
			img.SetNRGBA(px, py, blend(b, fg, a))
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

// AppPNG returns the full-bleed app icon (home screen, manifest). The seed
// stays inside the maskable-icon safe zone.
func AppPNG(size int) []byte { return encode(render(size, 1.0, Background, Foreground)) }

// TrayPNG returns a black-on-transparent template icon for the menu bar.
func TrayPNG(size int) []byte {
	return encode(render(size, 1.45, color.NRGBA{}, color.NRGBA{0, 0, 0, 0xff}))
}

// TrayICO wraps a tray PNG in an ICO container (Windows needs ICO).
func TrayICO(size int) []byte {
	p := encode(render(size, 1.45, color.NRGBA{}, color.NRGBA{0xff, 0xff, 0xff, 0xff}))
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

// MacPNG returns the macOS app icon: the seed on a rounded tile inside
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
			cover, glyph := 0, 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					if inTile(x, y) {
						cover++
						if seed(x, y, 0.8) {
							glyph++
						}
					}
				}
			}
			if cover == 0 {
				continue
			}
			bg := tileColour((float64(py)/float64(size) - inset) / (1 - 2*inset))
			c := blend(bg, Foreground, float64(glyph)/float64(cover))
			c.A = uint8(float64(cover) / (ss * ss) * 255)
			img.SetNRGBA(px, py, c)
		}
	}
	return encode(img)
}
