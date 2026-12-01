//go:build darwin && cgo

package permissions

/*
#cgo LDFLAGS: -framework CoreGraphics
#include <CoreGraphics/CoreGraphics.h>
*/
import "C"

import (
	"os"
	"os/exec"
)

// ScreenRecordingURL is the System Settings page that grants it.
const ScreenRecordingURL = "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture"

// screenAllowed reports Screen Recording, without prompting. In Pintu's
// own process macOS keeps the answer it had at launch ("may not be able to
// record … until it is quit"), so if that's no, a fresh child process asks
// again (CheckScreenCommand): it sees a switch just turned on, whether the
// owner chose Quit & Reopen or Later.
func screenAllowed() bool {
	if ScreenAllowedHere() {
		return true
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return exec.Command(exe, CheckScreenCommand).Run() == nil
}

// ScreenAllowedHere is Screen Recording as this process sees it.
func ScreenAllowedHere() bool { return bool(C.CGPreflightScreenCaptureAccess()) }

// requestScreen asks macOS for Screen Recording: the first time, it shows
// its prompt and adds Pintu to the list in System Settings (where the user
// turns it on).
func requestScreen() bool { return bool(C.CGRequestScreenCaptureAccess()) }
