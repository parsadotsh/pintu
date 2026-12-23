//go:build !windows && (!darwin || !cgo)

package screen

import "errors"

// Supported: on Linux, screenshots would need each desktop's own consent
// dialog (Wayland), which nobody is there to answer.
const Supported = false

var errUnsupported = errors.New("Pintu can't take screenshots on this system")

func Windows() ([]Window, error)              { return nil, errUnsupported }
func ScreenAllowed() bool                     { return false }
func capture(Target, *Window) ([]byte, error) { return nil, errUnsupported }
