//go:build !darwin || !cgo

package permissions

const ScreenRecordingURL = ""

func screenAllowed() bool     { return false }
func ScreenAllowedHere() bool { return false }
func requestScreen() bool     { return false }
