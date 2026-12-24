//go:build windows

package screen

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const Supported = true

// ScreenAllowed: Windows has no permission for this.
func ScreenAllowed() bool { return true }

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	pEnumWindows         = user32.NewProc("EnumWindows")
	pIsWindowVisible     = user32.NewProc("IsWindowVisible")
	pIsIconic            = user32.NewProc("IsIconic")
	pGetWindowText       = user32.NewProc("GetWindowTextW")
	pGetWindowRect       = user32.NewProc("GetWindowRect")
	pPrintWindow         = user32.NewProc("PrintWindow")
	pEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	pGetMonitorInfo      = user32.NewProc("GetMonitorInfoW")
	pGetDC               = user32.NewProc("GetDC")
	pReleaseDC           = user32.NewProc("ReleaseDC")
	pGetCursorInfo       = user32.NewProc("GetCursorInfo")
	pGetIconInfo         = user32.NewProc("GetIconInfo")
	pDrawIconEx          = user32.NewProc("DrawIconEx")

	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pDeleteDC           = gdi32.NewProc("DeleteDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pBitBlt             = gdi32.NewProc("BitBlt")
	pGdiFlush           = gdi32.NewProc("GdiFlush")

	pDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

type rect struct{ left, top, right, bottom int32 }

func (r rect) size() (w, h int) { return int(r.right - r.left), int(r.bottom - r.top) }

// Go can only make so many callbacks, so there is one of each, handing what
// it finds to the slice whose address it is given.
var (
	onWindow = syscall.NewCallback(func(hwnd uintptr, list *[]uintptr) uintptr {
		*list = append(*list, hwnd)
		return 1
	})
	onMonitor = syscall.NewCallback(func(mon, _, _ uintptr, list *[]uintptr) uintptr {
		*list = append(*list, mon)
		return 1
	})
)

// Windows lists the normal on-screen windows, front to back.
func Windows() ([]Window, error) {
	var handles []uintptr
	if r, _, err := pEnumWindows.Call(onWindow, uintptr(unsafe.Pointer(&handles))); r == 0 {
		return nil, fmt.Errorf("listing windows: %w", err)
	}
	var out []Window
	for _, h := range handles {
		if v, _, _ := pIsWindowVisible.Call(h); v == 0 {
			continue
		}
		if v, _, _ := pIsIconic.Call(h); v != 0 {
			continue // minimized
		}
		// Store apps keep invisible ("cloaked") windows around.
		const dwmwaCloaked = 14
		var cloaked uint32
		pDwmGetWindowAttribute.Call(h, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4)
		if cloaked != 0 {
			continue
		}
		buf := make([]uint16, 512)
		n, _, _ := pGetWindowText.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		title := windows.UTF16ToString(buf[:n])
		var r rect
		pGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
		w, ht := r.size()
		if title == "" || title == "Program Manager" || w < 40 || ht < 40 {
			continue // the desktop, and helpers nobody sees
		}
		out = append(out, Window{ID: int(h), App: appOf(h), Title: title, X: int(r.left), Y: int(r.top), Width: w, Height: ht})
	}
	return out, nil
}

// appOf is the name of the program a window belongs to ("chrome").
func appOf(hwnd uintptr) string {
	var pid uint32
	windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(p)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(p, 0, &buf[0], &n) != nil {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(windows.UTF16ToString(buf[:n])), ".exe")
}

type monitorInfo struct {
	size          uint32
	monitor, work rect
	flags         uint32
}

// displays are the monitors' places on the desktop, the main one first.
func displays() []rect {
	var mons []uintptr
	pEnumDisplayMonitors.Call(0, 0, onMonitor, uintptr(unsafe.Pointer(&mons)))
	var out []rect
	for _, m := range mons {
		mi := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
		if ok, _, _ := pGetMonitorInfo.Call(m, uintptr(unsafe.Pointer(&mi))); ok == 0 {
			continue
		}
		if mi.flags&1 != 0 { // MONITORINFOF_PRIMARY
			out = append([]rect{mi.monitor}, out...)
		} else {
			out = append(out, mi.monitor)
		}
	}
	return out
}

func capture(t Target, w *Window) ([]byte, error) {
	if w != nil {
		var r rect
		if ok, _, err := pGetWindowRect.Call(uintptr(w.ID), uintptr(unsafe.Pointer(&r))); ok == 0 {
			return nil, fmt.Errorf("the window is gone: %w", err)
		}
		return draw(r, func(dc uintptr) error {
			// PW_RENDERFULLCONTENT: also windows drawn by the GPU (browsers).
			if ok, _, _ := pPrintWindow.Call(uintptr(w.ID), dc, 2); ok == 0 {
				return errors.New("Windows wouldn't draw that window")
			}
			return nil
		}, t.Cursor)
	}
	all := displays()
	d := max(t.Display, 1)
	if d > len(all) {
		return nil, fmt.Errorf("there is no display %d (this computer has %d)", d, len(all))
	}
	r := all[d-1]
	return draw(r, func(dc uintptr) error {
		screen, _, _ := pGetDC.Call(0)
		if screen == 0 {
			return errors.New("Windows gave no access to the screen (is it locked?)")
		}
		defer pReleaseDC.Call(0, screen)
		width, height := r.size()
		const srcCopyLayered = 0x00CC0020 | 0x40000000 // SRCCOPY | CAPTUREBLT
		if ok, _, err := pBitBlt.Call(dc, 0, 0, uintptr(width), uintptr(height), screen, uintptr(r.left), uintptr(r.top), srcCopyLayered); ok == 0 {
			return fmt.Errorf("Windows wouldn't copy the screen (is it locked?): %w", err)
		}
		return nil
	}, t.Cursor)
}

type bitmapInfo struct {
	size                         uint32
	width, height                int32
	planes, bitCount             uint16
	compression, sizeImage       uint32
	xPelsPerMeter, yPelsPerMeter int32
	clrUsed, clrImportant        uint32
	colors                       [1]uint32
}

// draw makes a bitmap the size of r, has paint fill it, and returns it as PNG.
func draw(r rect, paint func(dc uintptr) error, cursor bool) ([]byte, error) {
	w, h := r.size()
	if w <= 0 || h <= 0 || w > 1<<15 || h > 1<<15 {
		return nil, fmt.Errorf("nothing to capture (%d × %d)", w, h)
	}
	dc, _, _ := pCreateCompatibleDC.Call(0)
	if dc == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	defer pDeleteDC.Call(dc)
	bi := bitmapInfo{width: int32(w), height: -int32(h), planes: 1, bitCount: 32} // top-down BGRA
	bi.size = uint32(unsafe.Offsetof(bi.colors))
	var bits unsafe.Pointer
	bmp, _, err := pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		return nil, fmt.Errorf("CreateDIBSection: %w", err)
	}
	defer pDeleteObject.Call(bmp)
	old, _, _ := pSelectObject.Call(dc, bmp)
	defer pSelectObject.Call(dc, old)
	if err := paint(dc); err != nil {
		return nil, err
	}
	if cursor {
		drawCursor(dc, r)
	}
	pGdiFlush.Call()

	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	src := unsafe.Slice((*byte)(bits), w*h*4)
	for i := 0; i < len(src); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = src[i+2], src[i+1], src[i], 0xff
	}
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func drawCursor(dc uintptr, r rect) {
	ci := struct {
		size, flags uint32
		cursor      uintptr
		x, y        int32
	}{}
	ci.size = uint32(unsafe.Sizeof(ci))
	if ok, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); ok == 0 || ci.flags&1 == 0 {
		return
	}
	ii := struct {
		icon               int32
		xHotspot, yHotspot uint32
		mask, color        uintptr
	}{}
	if ok, _, _ := pGetIconInfo.Call(ci.cursor, uintptr(unsafe.Pointer(&ii))); ok != 0 {
		pDeleteObject.Call(ii.mask)
		if ii.color != 0 {
			pDeleteObject.Call(ii.color)
		}
	}
	x, y := ci.x-r.left-int32(ii.xHotspot), ci.y-r.top-int32(ii.yHotspot)
	const diNormal = 3
	pDrawIconEx.Call(dc, uintptr(x), uintptr(y), ci.cursor, 0, 0, 0, 0, diNormal)
}

// WholeScreenOnly: single windows and displays can be chosen.
const WholeScreenOnly = false
