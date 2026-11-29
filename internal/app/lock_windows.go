//go:build windows

package app

const lockName = "sesame.lock"

// lockDataDir is not implemented on Windows yet.
func lockDataDir(dir string) (unlock func(), err error) { return func() {}, nil }
