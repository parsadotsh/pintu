//go:build !windows && !linux && (!darwin || !cgo)

package screen

import "errors"

const Supported = false

var errUnsupported = errors.New("Pintu can't take screenshots on this system")

func Windows() ([]Window, error)              { return nil, errUnsupported }
func ScreenAllowed() bool                     { return false }
func capture(Target, *Window) ([]byte, error) { return nil, errUnsupported }

// WholeScreenOnly: single windows and displays can be chosen.
const WholeScreenOnly = false
