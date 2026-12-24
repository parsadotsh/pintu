// Package icon provides Pintu's icons: the app icon ("Peek": an arched door in
// its frame, swung open into the room, eyes peeking out from behind it, on a
// cream tile), drawn by scripts/appicon/peek.mjs and resized here, and the
// menu-bar door, closed or open, drawn here at any size.
package icon

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"

	"golang.org/x/image/draw"
)

// The app icon at 1024 px (regenerate with node scripts/appicon/peek.mjs).
var (
	//go:embed app.png
	appSrc []byte // full-bleed
	//go:embed app-mac.png
	macSrc []byte // the macOS tile, with its margin and shadow
)

var resizedMu sync.Mutex
var resizedPNG = map[[2]int][]byte{}

// resized returns the image (0: full-bleed, 1: macOS) at size×size,
// resampled once per size.
func resized(which, size int) []byte {
	src := [2][]byte{appSrc, macSrc}[which]
	resizedMu.Lock()
	defer resizedMu.Unlock()
	if b, ok := resizedPNG[[2]int{which, size}]; ok {
		return b
	}
	img, err := png.Decode(bytes.NewReader(src))
	if err != nil {
		panic(err)
	}
	b := src
	if img.Bounds().Dx() != size {
		dst := image.NewNRGBA(image.Rect(0, 0, size, size))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)
		b = encode(dst)
	}
	resizedPNG[[2]int{which, size}] = b
	return b
}

// AppPNG returns the full-bleed app icon (home screens, the web pages,
// Claude's connector list); the drawing stays inside the maskable-icon safe
// zone.
func AppPNG(size int) []byte { return resized(0, size) }

// MacPNG returns the macOS app icon: the tile inside the standard
// transparent margin (824 of 1024 points).
func MacPNG(size int) []byte { return resized(1, size) }

// DesktopPNG returns the app icon for Linux desktops, which show icons as they
// are: a tile with round corners and a little air around it.
func DesktopPNG(size int) []byte { return encode(tile(size, 0.045)) }

// DesktopTrayPNG is the same for the Linux tray, with an amber dot while an
// app is unlocked.
func DesktopTrayPNG(size int, open bool) []byte {
	img := tile(size, 0)
	if open {
		const r, ring = 0.16, 0.06
		c := 1 - r - 0.01
		each(img, func(x, y float64) bool { return math.Hypot(x-c, y-c) < r+ring }, color.NRGBA{})
		each(img, func(x, y float64) bool { return math.Hypot(x-c, y-c) < r }, color.NRGBA{0xff, 0x9f, 0x0a, 0xff})
	}
	return encode(img)
}

// tile is the full-bleed icon with round corners, inside a margin (a part of
// the size).
func tile(size int, margin float64) *image.NRGBA {
	src, err := png.Decode(bytes.NewReader(appSrc))
	if err != nil {
		panic(err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	m := int(math.Round(margin * float64(size)))
	draw.CatmullRom.Scale(img, img.Bounds().Inset(m), src, src.Bounds(), draw.Src, nil)
	lo := float64(m) / float64(size)
	hi, r := 1-lo, 0.225*(1-2*lo)
	each(img, func(x, y float64) bool {
		dx, dy := max(lo+r-x, x-(hi-r), 0), max(lo+r-y, y-(hi-r), 0)
		return math.Hypot(dx, dy) > r
	}, color.NRGBA{})
	return img
}

// each blends c (transparent: cuts out) where in is true, in unit-square
// terms, with 4×4 supersampling.
func each(img *image.NRGBA, in func(x, y float64) bool, c color.NRGBA) {
	n := img.Bounds().Dx()
	for py := range n {
		for px := range n {
			hits := 0
			for i := range 16 {
				if in((float64(px)+(float64(i%4)+0.5)/4)/float64(n), (float64(py)+(float64(i/4)+0.5)/4)/float64(n)) {
					hits++
				}
			}
			if hits == 0 {
				continue
			}
			k := float64(hits) / 16
			old := img.NRGBAAt(px, py)
			if c.A == 0 {
				old.A = uint8(math.Round(float64(old.A) * (1 - k)))
				img.SetNRGBA(px, py, old)
				continue
			}
			// Straight alpha: weigh the colours by how much each covers.
			oa := float64(old.A) / 255 * (1 - k)
			mix := func(a, b uint8) uint8 { return uint8(math.Round((float64(a)*k + float64(b)*oa) / (k + oa))) }
			img.SetNRGBA(px, py, color.NRGBA{mix(c.R, old.R), mix(c.G, old.G), mix(c.B, old.B), uint8(math.Round((k + oa) * 255))})
		}
	}
}

// The menu-bar door, in a 24-unit box: x 7.8–16.2, y 5.2–18.8, top corners
// rounded, and a round knob cut out near the right edge (it is hinged on
// the left).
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

// render draws the glyph in fg on transparent, size×size pixels with 4×4
// supersampling.
func render(g glyph, size int, scale float64, fg color.NRGBA) *image.NRGBA {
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
			img.SetNRGBA(px, py, color.NRGBA{fg.R, fg.G, fg.B, uint8(float64(fg.A) * float64(hits) / (ss * ss))})
		}
	}
	return img
}

func encode(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func trayGlyph(open bool) glyph {
	if open {
		return openDoor
	}
	return closedDoor
}

// TrayPNG returns a black-on-transparent template icon for the menu bar: the
// door closed (locked) or open (unlocked).
func TrayPNG(size int, open bool) []byte {
	return encode(render(trayGlyph(open), size, 1.45, color.NRGBA{0, 0, 0, 0xff}))
}

// PillDoorPNG is the open door in white, for the amber pill in the menu bar
// (macOS, while unlocked).
func PillDoorPNG(size int) []byte {
	return encode(render(openDoor, size, 1.45, color.NRGBA{0xff, 0xff, 0xff, 0xff}))
}

// TrayICO wraps a white tray icon in an ICO container (Windows needs ICO).
func TrayICO(size int, open bool) []byte {
	p := encode(render(trayGlyph(open), size, 1.45, color.NRGBA{0xff, 0xff, 0xff, 0xff}))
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
