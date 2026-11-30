// Package icon draws Pintu's icons (a gold door on a graphite tile; in the
// menu bar, the door closed or open) at any size, so the repository carries
// no binary image assets.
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
	Foreground = color.NRGBA{0xe4, 0xb6, 0x5a, 0xff} // the door
)

// The door, in the 24-unit box of the Pintu mark (the same numbers as the
// web mark in ui.js): x 7.8–16.2, y 5.2–18.8, top corners rounded, and a
// round knob cut out near the right edge (it is hinged on the left).
const (
	doorX0, doorX1, doorY0, doorY1, doorR = 7.8, 16.2, 5.2, 18.8, 1.8
	knobX, knobY, knobR                   = 14.05, 12.4, 0.95
)

// The open door (menu bar, unlocked): the doorway as an outline, shifted
// right to keep the icon centred, and the door swung out towards you past
// its hinge, drawn in perspective: its near edge is further left and taller.
const (
	openShift = 1.6  // the doorway moves right by this much
	openFrame = 1.35 // the doorway outline's width
	openSwing = 3.6  // how far left of the hinge the door's near edge is
	openRise  = 1.4  // how much taller the near edge is, at each end
)

// glyph reports coverage of a point in the 24-unit box.
type glyph func(x, y float64) bool

// doorShape: a door with rounded top corners from (x0, y0) to (x1, y1).
func doorShape(x, y, x0, y0, x1, y1, r float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	if y >= y0+r {
		return true
	}
	cx := math.Max(x0+r, math.Min(x, x1-r))
	return (x-cx)*(x-cx)+(y-y0-r)*(y-y0-r) <= r*r
}

func knob(x, y float64) bool {
	return (x-knobX)*(x-knobX)+(y-knobY)*(y-knobY) <= knobR*knobR
}

// closedDoor is the mark: the door, with its knob cut out.
func closedDoor(x, y float64) bool {
	return doorShape(x, y, doorX0, doorY0, doorX1, doorY1, doorR) && !knob(x, y)
}

// swing maps the swung door's projection back onto the door: the inverse
// of the perspective map from the door (u from hinge to near edge, v from
// top to bottom) to the quadrilateral it appears as.
var swing = func() func(x, y float64) (u, v float64, ok bool) {
	hx := doorX0 + openShift
	q := [4][2]float64{{hx, doorY0}, {hx - openSwing, doorY0 - openRise}, {hx - openSwing, doorY1 + openRise}, {hx, doorY1}}
	// Square to quadrilateral (Heckbert), then its inverse.
	dx1, dx2, dx3 := q[1][0]-q[2][0], q[3][0]-q[2][0], q[0][0]-q[1][0]+q[2][0]-q[3][0]
	dy1, dy2, dy3 := q[1][1]-q[2][1], q[3][1]-q[2][1], q[0][1]-q[1][1]+q[2][1]-q[3][1]
	den := dx1*dy2 - dx2*dy1
	g, h := (dx3*dy2-dx2*dy3)/den, (dx1*dy3-dx3*dy1)/den
	a, b, c := q[1][0]-q[0][0]+g*q[1][0], q[3][0]-q[0][0]+h*q[3][0], q[0][0]
	d, e, f := q[1][1]-q[0][1]+g*q[1][1], q[3][1]-q[0][1]+h*q[3][1], q[0][1]
	// Adjugate of [[a b c] [d e f] [g h 1]].
	A, B, C := e-f*h, c*h-b, b*f-c*e
	D, E, F := f*g-d, a-c*g, c*d-a*f
	G, H, I := d*h-e*g, b*g-a*h, a*e-b*d
	return func(x, y float64) (float64, float64, bool) {
		w := G*x + H*y + I
		if w == 0 {
			return 0, 0, false
		}
		return (A*x + B*y + C) / w, (D*x + E*y + F) / w, true
	}
}()

// openDoor is the unlocked menu-bar icon.
func openDoor(x, y float64) bool {
	x0, x1 := doorX0+openShift, doorX1+openShift
	if doorShape(x, y, x0, doorY0, x1, doorY1, doorR) &&
		!doorShape(x, y, x0+openFrame, doorY0+openFrame, x1-openFrame, doorY1+1, math.Max(doorR-openFrame, 0.45)) {
		return true
	}
	u, v, ok := swing(x, y)
	if !ok || u < 0 || u > 1 || v < 0 || v > 1 {
		return false
	}
	// The door's own coordinates: u = 0 is the hinge (its left edge when
	// closed), so the knob side is the near edge.
	return closedDoor(doorX0+u*(doorX1-doorX0), doorY0+v*(doorY1-doorY0))
}

// at scales a glyph by s around the box's centre, in unit-square terms.
func at(g glyph, x, y, s float64) bool {
	return g(((x-0.5)/s+0.5)*24, ((y-0.5)/s+0.5)*24)
}

// tileColour returns the gradient colour at height t (0 top, 1 bottom).
func tileColour(t float64) color.NRGBA {
	t = math.Max(0, math.Min(1, t))
	mix := func(a, b uint8) uint8 { return uint8(float64(a)*(1-t) + float64(b)*t + 0.5) }
	return color.NRGBA{mix(TileTop.R, TileBottom.R), mix(TileTop.G, TileBottom.G), mix(TileTop.B, TileBottom.B), 0xff}
}

// render draws size×size pixels with 4×4 supersampling. A zero bg is
// transparent; otherwise the background is the graphite gradient.
func render(g glyph, size int, scale float64, bg, fg color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			hits := 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					if at(g, x, y, scale) {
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

// AppPNG returns the full-bleed app icon (home screen, manifest). The door
// stays inside the maskable-icon safe zone.
func AppPNG(size int) []byte { return encode(render(closedDoor, size, 1.0, Background, Foreground)) }

func trayGlyph(open bool) glyph {
	if open {
		return openDoor
	}
	return closedDoor
}

// TrayPNG returns a black-on-transparent template icon for the menu bar: the
// door closed (locked) or open (unlocked).
func TrayPNG(size int, open bool) []byte {
	return encode(render(trayGlyph(open), size, 1.45, color.NRGBA{}, color.NRGBA{0, 0, 0, 0xff}))
}

// PillDoorPNG is the open door in white, for the amber pill in the menu bar
// (macOS, while unlocked).
func PillDoorPNG(size int) []byte {
	return encode(render(openDoor, size, 1.45, color.NRGBA{}, color.NRGBA{0xff, 0xff, 0xff, 0xff}))
}

// TrayICO wraps a white tray icon in an ICO container (Windows needs ICO).
func TrayICO(size int, open bool) []byte {
	p := encode(render(trayGlyph(open), size, 1.45, color.NRGBA{}, color.NRGBA{0xff, 0xff, 0xff, 0xff}))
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

// MacPNG returns the macOS app icon: the door on a rounded tile inside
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
						if at(closedDoor, x, y, 0.8) {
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
