//go:build darwin && cgo

package desktop

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit -framework QuartzCore
#import <AppKit/AppKit.h>
#import <QuartzCore/QuartzCore.h>
#include <stdlib.h>

// The menu-bar button of Pintu's status item (Pintu has one), found in its
// status bar window.
static NSStatusBarButton *findButton(NSView *v) {
	if ([v isKindOfClass:[NSStatusBarButton class]]) return (NSStatusBarButton *)v;
	for (NSView *s in v.subviews) {
		NSStatusBarButton *b = findButton(s);
		if (b) return b;
	}
	return nil;
}

static NSStatusBarButton *pillButton(void) {
	Class cls = NSClassFromString(@"NSStatusBarWindow");
	for (NSWindow *w in NSApp.windows) {
		if (!cls || ![w isKindOfClass:cls]) continue;
		NSStatusBarButton *b = findButton(w.contentView.superview ?: w.contentView);
		if (b) return b;
	}
	return nil;
}

// showPill puts the amber pill (the open door, white, and text such as
// "4m") in the menu bar, pulsing or not. Drawn with the system font at any
// scale. The tray's own SetIcon can't: it squares every image.
static void showPill(const void *door, int doorLen, const char *text, int pulse) {
	NSData *doorData = [NSData dataWithBytes:door length:doorLen];
	NSString *label = [NSString stringWithUTF8String:text];
	dispatch_async(dispatch_get_main_queue(), ^{
		NSStatusBarButton *b = pillButton();
		if (!b) return;
		NSImage *doorImg = [[NSImage alloc] initWithData:doorData];
		NSDictionary *attrs = @{
			NSFontAttributeName: [NSFont monospacedDigitSystemFontOfSize:12 weight:NSFontWeightSemibold],
			NSForegroundColorAttributeName: NSColor.whiteColor,
		};
		NSSize ts = label.length ? [label sizeWithAttributes:attrs] : NSZeroSize;
		const CGFloat h = 18, d = 15, padL = 4, gap = 2.5, padR = 6.5;
		CGFloat w = label.length ? ceil(padL + d + gap + ts.width + padR) : h + 6;
		NSImage *pill = [NSImage imageWithSize:NSMakeSize(w, h) flipped:NO drawingHandler:^BOOL(NSRect r) {
			[[NSColor colorWithSRGBRed:0.949 green:0.608 blue:0.114 alpha:1] setFill];
			[[NSBezierPath bezierPathWithRoundedRect:r xRadius:5.5 yRadius:5.5] fill];
			CGFloat x = label.length ? padL : (w - d) / 2;
			[doorImg drawInRect:NSMakeRect(x, (h - d) / 2, d, d) fromRect:NSZeroRect operation:NSCompositingOperationSourceOver fraction:1];
			if (label.length) [label drawAtPoint:NSMakePoint(padL + d + gap, round((h - ts.height) / 2)) withAttributes:attrs];
			return YES;
		}];
		pill.template = NO;
		b.image = pill;
		b.imagePosition = NSImageLeft;
		b.wantsLayer = YES;
		CALayer *layer = b.layer;
		// Reduce Motion (Accessibility) keeps it still.
		BOOL animate = pulse && !NSWorkspace.sharedWorkspace.accessibilityDisplayShouldReduceMotion;
		if (animate && ![layer animationForKey:@"pintuPulse"]) {
			CAKeyframeAnimation *a = [CAKeyframeAnimation animationWithKeyPath:@"opacity"];
			a.values = @[@1.0, @0.9, @0.75, @0.6, @0.5, @0.45, @0.5, @0.6, @0.75, @0.9];
			a.calculationMode = kCAAnimationDiscrete;
			a.duration = 1.6;
			a.repeatCount = HUGE_VALF;
			[layer addAnimation:a forKey:@"pintuPulse"];
		} else if (!animate) {
			[layer removeAnimationForKey:@"pintuPulse"];
		}
	});
}

// hidePill stops the pulse; the tray's own icon then replaces the image.
static void hidePill(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		NSStatusBarButton *b = pillButton();
		if (b && b.layer) [b.layer removeAnimationForKey:@"pintuPulse"];
	});
}
*/
import "C"

import "unsafe"

const pillSupported = true

func showPill(door []byte, text string, pulse bool) {
	ct := C.CString(text)
	defer C.free(unsafe.Pointer(ct))
	p := 0
	if pulse {
		p = 1
	}
	C.showPill(unsafe.Pointer(&door[0]), C.int(len(door)), ct, C.int(p))
}

func hidePill() { C.hidePill() }
