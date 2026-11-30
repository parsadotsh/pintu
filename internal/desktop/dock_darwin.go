//go:build darwin && cgo

package desktop

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>

// setInDock makes Pintu a regular app (in the Dock and Cmd-Tab) while its
// window is open, and a menu-bar-only app otherwise.
static void setInDock(int on) {
	dispatch_async(dispatch_get_main_queue(), ^{
		NSApplicationActivationPolicy p = on ? NSApplicationActivationPolicyRegular : NSApplicationActivationPolicyAccessory;
		if ([NSApp activationPolicy] == p) return;
		[NSApp setActivationPolicy:p];
		if (on) [NSApp activateIgnoringOtherApps:YES];
	});
}
*/
import "C"

// inDock: while the main window is open, Pintu shows in the Dock and in
// Cmd-Tab like any app with a window, so another app taking focus (the
// browser for a sign-in, Claude) never leaves the window unreachable.
func inDock(on bool) {
	v := 0
	if on {
		v = 1
	}
	C.setInDock(C.int(v))
}
