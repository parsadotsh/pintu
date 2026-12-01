//go:build darwin && cgo

package permissions

/*
#cgo LDFLAGS: -framework CoreGraphics
#include <CoreGraphics/CoreGraphics.h>
*/
import "C"

// ScreenRecordingURL is the System Settings page that grants it.
const ScreenRecordingURL = "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"

// screenAllowed reports Screen Recording, without prompting.
func screenAllowed() bool { return bool(C.CGPreflightScreenCaptureAccess()) }

// requestScreen asks macOS for Screen Recording: the first time, it shows
// its prompt and adds Pintu to the list in System Settings (where the user
// turns it on).
func requestScreen() bool { return bool(C.CGRequestScreenCaptureAccess()) }
