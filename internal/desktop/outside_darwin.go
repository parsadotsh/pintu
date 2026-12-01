//go:build darwin && cgo

package desktop

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>

extern void goClickedOutsidePanel(void);

static id globalClicks, localClicks;

// watchClicks reports clicks outside the tray panel while it's open: in
// other apps (a global monitor: mouse clicks need no permission), and in
// Pintu's other windows, except the menu-bar icon (which toggles the panel
// itself). The panel never becomes the key window when it opens by itself
// (it mustn't take the keyboard), so "lost focus" alone can't close it.
static void watchClicks(int on, void *panelWindow) {
	NSWindow *panel = (__bridge NSWindow *)panelWindow;
	dispatch_async(dispatch_get_main_queue(), ^{
		NSEventMask mask = NSEventMaskLeftMouseDown | NSEventMaskRightMouseDown | NSEventMaskOtherMouseDown;
		if (on && !globalClicks) {
			globalClicks = [NSEvent addGlobalMonitorForEventsMatchingMask:mask handler:^(NSEvent *e) { goClickedOutsidePanel(); }];
			localClicks = [NSEvent addLocalMonitorForEventsMatchingMask:mask handler:^NSEvent *(NSEvent *e) {
				NSWindow *w = e.window;
				Class bar = NSClassFromString(@"NSStatusBarWindow");
				if (w && w != panel && !(bar && [w isKindOfClass:bar])) goClickedOutsidePanel();
				return e;
			}];
		} else if (!on && globalClicks) {
			[NSEvent removeMonitor:globalClicks];
			[NSEvent removeMonitor:localClicks];
			globalClicks = nil;
			localClicks = nil;
		}
	});
}
*/
import "C"

import (
	"sync/atomic"
	"unsafe"
)

// outsideClick is called for a click outside the open panel.
var outsideClick atomic.Pointer[func()]

// watchOutsideClicks starts (or stops) reporting clicks outside the panel.
func watchOutsideClicks(on bool, panel unsafe.Pointer, f func()) {
	if on {
		outsideClick.Store(&f)
	}
	v := 0
	if on {
		v = 1
	}
	C.watchClicks(C.int(v), panel)
}
