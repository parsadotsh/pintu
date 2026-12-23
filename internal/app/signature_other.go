//go:build !darwin || !cgo

package app

func adHocSigned() bool { return false }
func bundleID() string  { return "" }
