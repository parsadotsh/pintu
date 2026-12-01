//go:build !darwin || !cgo

package desktop

import "unsafe"

// watchOutsideClicks: elsewhere the panel becomes the focused window when
// it opens, so losing the focus closes it.
func watchOutsideClicks(bool, unsafe.Pointer, func()) {}
