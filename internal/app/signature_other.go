//go:build !darwin || !cgo

package app

func signature() string { return "" }
func bundleID() string  { return "" }
