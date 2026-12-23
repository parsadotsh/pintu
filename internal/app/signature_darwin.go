//go:build darwin && cgo

package app

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

// Asks the signature itself: the kernel's flags for a process (csops) don't
// say "ad hoc" on every macOS.
static int adHoc(void) {
	SecCodeRef code = NULL;
	SecStaticCodeRef file = NULL;
	CFDictionaryRef info = NULL;
	uint32_t flags = 0;
	if (SecCodeCopySelf(kSecCSDefaultFlags, &code) == errSecSuccess &&
	    SecCodeCopyStaticCode(code, kSecCSDefaultFlags, &file) == errSecSuccess &&
	    SecCodeCopySigningInformation(file, kSecCSSigningInformation, &info) == errSecSuccess) {
		CFNumberRef n = CFDictionaryGetValue(info, kSecCodeInfoFlags);
		if (n) CFNumberGetValue(n, kCFNumberSInt32Type, &flags);
	}
	if (info) CFRelease(info);
	if (file) CFRelease(file);
	if (code) CFRelease(code);
	return (flags & kSecCodeSignatureAdhoc) != 0;
}

static int bundleID(char *out, int n) {
	CFBundleRef b = CFBundleGetMainBundle();
	CFStringRef s = b ? CFBundleGetIdentifier(b) : NULL;
	return s && CFStringGetCString(s, out, n, kCFStringEncodingUTF8);
}
*/
import "C"

// adHocSigned reports whether this program's signature names no developer,
// so that macOS knows it only by its exact code.
func adHocSigned() bool { return C.adHoc() != 0 }

// bundleID is the identifier of the app this runs from, "" if none.
func bundleID() string {
	var buf [256]C.char
	if C.bundleID(&buf[0], 256) == 0 {
		return ""
	}
	return C.GoString(&buf[0])
}
