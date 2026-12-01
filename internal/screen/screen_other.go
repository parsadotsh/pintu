//go:build !darwin || !cgo

package screen

import "errors"

const supported = false

func Windows() ([]Window, error) { return nil, errors.New("screenshots are macOS-only for now") }
func ScreenAllowed() bool        { return false }
