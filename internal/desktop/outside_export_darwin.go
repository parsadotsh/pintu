//go:build darwin && cgo

package desktop

import "C"

//export goClickedOutsidePanel
func goClickedOutsidePanel() {
	if f := outsideClick.Load(); f != nil {
		go (*f)()
	}
}
