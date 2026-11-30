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

// drawPill draws the pill: amber (fill), the open door in white, and the
// text ("4m") in the system font, at any scale.
static NSImage *drawPill(NSImage *door, NSString *label, NSColor *fill) {
	NSDictionary *attrs = @{
		NSFontAttributeName: [NSFont monospacedDigitSystemFontOfSize:12 weight:NSFontWeightSemibold],
		NSForegroundColorAttributeName: NSColor.whiteColor,
	};
	NSSize ts = label.length ? [label sizeWithAttributes:attrs] : NSZeroSize;
	const CGFloat h = 18, d = 15, padL = 4, gap = 2.5, padR = 6.5;
	CGFloat w = label.length ? ceil(padL + d + gap + ts.width + padR) : h + 6;
	NSImage *pill = [NSImage imageWithSize:NSMakeSize(w, h) flipped:NO drawingHandler:^BOOL(NSRect r) {
		[fill setFill];
		[[NSBezierPath bezierPathWithRoundedRect:r xRadius:5.5 yRadius:5.5] fill];
		CGFloat x = label.length ? padL : (w - d) / 2;
		[door drawInRect:NSMakeRect(x, (h - d) / 2, d, d) fromRect:NSZeroRect operation:NSCompositingOperationSourceOver fraction:1];
		if (label.length) [label drawAtPoint:NSMakePoint(padL + d + gap, round((h - ts.height) / 2)) withAttributes:attrs];
		return YES;
	}];
	pill.template = NO;
	return pill;
}

// The deeper amber shown over the pill on the pulse's second beat.
static CALayer *deepLayer(NSStatusBarButton *b, BOOL create) {
	for (CALayer *l in b.layer.sublayers)
		if ([l.name isEqualToString:@"pintuDeep"]) return l;
	if (!create) return nil;
	CALayer *l = [CALayer layer];
	l.name = @"pintuDeep";
	l.opacity = 0;
	[b.layer addSublayer:l];
	return l;
}

// showPill puts the amber pill in the menu bar (the tray's own SetIcon
// can't: it squares every image), pulsing or not. The pulse is two steps,
// bright amber and a deeper amber, with the door and the time always solid
// white: a deliberate beat, not a fade. A fade makes the compositor redraw
// every frame (~18% of a core in WindowServer); two steps cost nothing
// measurable.
static void showPill(const void *door, int doorLen, const char *text, int pulse) {
	NSData *doorData = [NSData dataWithBytes:door length:doorLen];
	NSString *label = [NSString stringWithUTF8String:text];
	dispatch_async(dispatch_get_main_queue(), ^{
		NSStatusBarButton *b = pillButton();
		if (!b) return;
		NSImage *doorImg = [[NSImage alloc] initWithData:doorData];
		b.image = drawPill(doorImg, label, [NSColor colorWithSRGBRed:0.949 green:0.608 blue:0.114 alpha:1]);
		b.imagePosition = NSImageLeft;
		b.wantsLayer = YES;
		[b layoutSubtreeIfNeeded];
		// Reduce Motion (Accessibility) keeps it still.
		BOOL animate = pulse && !NSWorkspace.sharedWorkspace.accessibilityDisplayShouldReduceMotion;
		CALayer *deep = deepLayer(b, animate);
		if (!animate) {
			[deep removeFromSuperlayer];
			return;
		}
		CGFloat scale = b.window.backingScaleFactor ?: 2;
		NSImage *deepImg = drawPill(doorImg, label, [NSColor colorWithSRGBRed:0.80 green:0.45 blue:0.04 alpha:1]);
		[CATransaction begin];
		[CATransaction setDisableActions:YES];
		deep.contentsScale = scale;
		deep.contents = [deepImg layerContentsForContentsScale:scale];
		deep.frame = [b.cell imageRectForBounds:b.bounds];
		[CATransaction commit];
		if (![deep animationForKey:@"pintuPulse"]) {
			CAKeyframeAnimation *a = [CAKeyframeAnimation animationWithKeyPath:@"opacity"];
			a.values = @[@0, @1];
			a.keyTimes = @[@0, @0.55, @1];
			a.calculationMode = kCAAnimationDiscrete;
			a.duration = 1.8;
			a.repeatCount = HUGE_VALF;
			[deep addAnimation:a forKey:@"pintuPulse"];
		}
	});
}

// hidePill removes the pulse; the tray's own icon then replaces the image.
static void hidePill(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		NSStatusBarButton *b = pillButton();
		if (b) [deepLayer(b, NO) removeFromSuperlayer];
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
