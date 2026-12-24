//go:build darwin && cgo

package app

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

static int signature(char *out, int n) {
	SecCodeRef code = NULL;
	SecStaticCodeRef file = NULL;
	SecRequirementRef req = NULL;
	CFStringRef text = NULL;
	int ok = 0;
	if (SecCodeCopySelf(kSecCSDefaultFlags, &code) == errSecSuccess &&
	    SecCodeCopyStaticCode(code, kSecCSDefaultFlags, &file) == errSecSuccess &&
	    SecCodeCopyDesignatedRequirement(file, kSecCSDefaultFlags, &req) == errSecSuccess &&
	    SecRequirementCopyString(req, kSecCSDefaultFlags, &text) == errSecSuccess) {
		ok = CFStringGetCString(text, out, n, kCFStringEncodingUTF8);
	}
	if (text) CFRelease(text);
	if (req) CFRelease(req);
	if (file) CFRelease(file);
	if (code) CFRelease(code);
	return ok;
}

static int bundleID(char *out, int n) {
	CFBundleRef b = CFBundleGetMainBundle();
	CFStringRef s = b ? CFBundleGetIdentifier(b) : NULL;
	return s && CFStringGetCString(s, out, n, kCFStringEncodingUTF8);
}
*/
import "C"

// signature is what macOS knows this program by, and keeps its privacy
// permissions for: its identifier and certificate or, signed ad hoc, its exact
// code. "" if it can't be told.
func signature() string {
	var buf [2048]C.char
	if C.signature(&buf[0], 2048) == 0 {
		return ""
	}
	return C.GoString(&buf[0])
}

// bundleID is the identifier of the app this runs from, "" if none.
func bundleID() string {
	var buf [256]C.char
	if C.bundleID(&buf[0], 256) == 0 {
		return ""
	}
	return C.GoString(&buf[0])
}
