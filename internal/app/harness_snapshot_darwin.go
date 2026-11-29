//go:build harness && darwin

package app

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit -framework WebKit
#import <AppKit/AppKit.h>
#import <WebKit/WebKit.h>

static WKWebView *findWebView(NSView *v) {
	if ([v isKindOfClass:[WKWebView class]]) return (WKWebView *)v;
	for (NSView *s in v.subviews) {
		WKWebView *w = findWebView(s);
		if (w) return w;
	}
	return nil;
}

// makeInvisible makes every window of this app fully transparent and
// click-through. WebKit keeps rendering them (they are on screen), so
// snapshots still work, but the person at the computer sees nothing.
static void makeInvisible(void) {
	void (^apply)(void) = ^{
		for (NSWindow *w in [NSApp windows]) {
			w.alphaValue = 0;
			w.ignoresMouseEvents = YES;
			w.hasShadow = NO;
			// An invisible window counts as occluded, and WebKit would then
			// pause its timers and painting. Keep it running (WebKit SPI).
			WKWebView *web = findWebView(w.contentView);
			SEL sel = NSSelectorFromString(@"_setWindowOcclusionDetectionEnabled:");
			if (web && [web respondsToSelector:sel]) {
				((void (*)(id, SEL, BOOL))[web methodForSelector:sel])(web, sel, NO);
			}
		}
	};
	if ([NSThread isMainThread]) apply(); else dispatch_sync(dispatch_get_main_queue(), apply);
}

// snapshotWindow renders the web content of one of this app's windows
// (the main window, or the tray panel) as PNG, through WebKit itself.
// Called from a background thread; WebKit works on the main thread.
static int snapshotWindow(int panel, void **out, int *outLen) {
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	__block NSData *png = nil;
	dispatch_async(dispatch_get_main_queue(), ^{
		WKWebView *web = nil;
		for (NSWindow *w in [NSApp windows]) {
			if (!w.isVisible) continue;
			if (([w isKindOfClass:[NSPanel class]] ? 1 : 0) != panel) continue;
			web = findWebView(w.contentView);
			if (web) break;
		}
		if (!web) { dispatch_semaphore_signal(done); return; }
		WKSnapshotConfiguration *cfg = [[WKSnapshotConfiguration alloc] init];
		[web takeSnapshotWithConfiguration:cfg completionHandler:^(NSImage *img, NSError *err) {
			if (img) {
				CGImageRef cg = [img CGImageForProposedRect:NULL context:nil hints:nil];
				NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithCGImage:cg];
				png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
			}
			dispatch_semaphore_signal(done);
		}];
	});
	if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC)) != 0 || !png) return 0;
	*outLen = (int)png.length;
	*out = malloc(png.length);
	memcpy(*out, png.bytes, png.length);
	return 1;
}
*/
import "C"

import "unsafe"

func makeInvisible() { C.makeInvisible() }

// snapshot returns a PNG of the main window's or the tray panel's content.
func snapshot(panel bool) []byte {
	var out unsafe.Pointer
	var n C.int
	p := C.int(0)
	if panel {
		p = 1
	}
	if C.snapshotWindow(p, &out, &n) == 0 {
		return nil
	}
	defer C.free(out)
	return C.GoBytes(out, n)
}
