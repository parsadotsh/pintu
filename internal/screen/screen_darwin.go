//go:build darwin && cgo

package screen

/*
#cgo LDFLAGS: -framework CoreGraphics -framework CoreFoundation
#include <CoreGraphics/CoreGraphics.h>
#include <stdlib.h>
#include <string.h>

typedef struct { int id, x, y, w, h; char app[256], title[512]; } pintuWin;

static void copyStr(CFDictionaryRef d, CFStringRef key, char *out, int n) {
	out[0] = 0;
	CFStringRef s = CFDictionaryGetValue(d, key);
	if (s && CFGetTypeID(s) == CFStringGetTypeID()) CFStringGetCString(s, out, n, kCFStringEncodingUTF8);
}

// listWindows fills out with the normal on-screen windows, front to back.
static int listWindows(pintuWin *out, int max) {
	CFArrayRef list = CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements, kCGNullWindowID);
	if (!list) return 0;
	int n = 0;
	for (CFIndex i = 0; i < CFArrayGetCount(list) && n < max; i++) {
		CFDictionaryRef d = CFArrayGetValueAtIndex(list, i);
		int layer = 0, id = 0;
		CFNumberRef num = CFDictionaryGetValue(d, kCGWindowLayer);
		if (num) CFNumberGetValue(num, kCFNumberIntType, &layer);
		if (layer != 0) continue; // menus, the menu bar, the Dock
		num = CFDictionaryGetValue(d, kCGWindowNumber);
		if (num) CFNumberGetValue(num, kCFNumberIntType, &id);
		CGRect r = CGRectZero;
		CFDictionaryRef b = CFDictionaryGetValue(d, kCGWindowBounds);
		if (b) CGRectMakeWithDictionaryRepresentation(b, &r);
		if (r.size.width < 40 || r.size.height < 40) continue;
		pintuWin *w = &out[n++];
		w->id = id; w->x = r.origin.x; w->y = r.origin.y; w->w = r.size.width; w->h = r.size.height;
		copyStr(d, kCGWindowOwnerName, w->app, sizeof w->app);
		copyStr(d, kCGWindowName, w->title, sizeof w->title);
	}
	CFRelease(list);
	return n;
}

static int screenAllowed(void) { return CGPreflightScreenCaptureAccess(); }
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"
)

const Supported = true

// Windows lists the normal on-screen windows, front to back. (Titles are
// empty without Screen Recording.)
func Windows() ([]Window, error) {
	buf := make([]C.pintuWin, 256)
	n := int(C.listWindows((*C.pintuWin)(unsafe.Pointer(&buf[0])), C.int(len(buf))))
	out := make([]Window, 0, n)
	for _, w := range buf[:n] {
		out = append(out, Window{ID: int(w.id), App: C.GoString(&w.app[0]), Title: C.GoString(&w.title[0]),
			X: int(w.x), Y: int(w.y), Width: int(w.w), Height: int(w.h)})
	}
	return out, nil
}

// ScreenAllowed reports Screen Recording for Pintu, freshly (a child
// process: the running app keeps its launch-time answer).
func ScreenAllowed() bool {
	if C.screenAllowed() != 0 {
		return true
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return exec.Command(exe, "check-screen").Run() == nil
}

// capture has macOS take the picture: the window, or else a display.
func capture(t Target, w *Window) ([]byte, error) {
	args := []string{"-x", "-t", "png"}
	if t.Cursor {
		args = append(args, "-C")
	}
	if w != nil {
		args = append(args, "-o", fmt.Sprintf("-l%d", w.ID))
	} else {
		args = append(args, fmt.Sprintf("-D%d", max(t.Display, 1)))
	}
	dir, err := os.MkdirTemp("", "pintu-shot-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "shot.png")
	b, err := exec.Command("/usr/sbin/screencapture", append(args, out)...).CombinedOutput()
	if err != nil || !exists(out) {
		msg := strings.TrimSpace(string(b))
		if strings.Contains(msg, "could not create image") || !ScreenAllowed() {
			return nil, ErrNotAllowed
		}
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return nil, errors.New("screencapture: " + msg)
	}
	return os.ReadFile(out)
}

func exists(p string) bool { st, err := os.Stat(p); return err == nil && st.Size() > 0 }

// WholeScreenOnly: single windows and displays can be chosen.
const WholeScreenOnly = false
