//go:build darwin && !cgo

package tray

// Available reports whether this build has a tray. macOS builds without cgo
// have none; run with --headless.
const Available = false

// Run is a no-op without a tray.
func Run(actions Actions, updates <-chan Model) {}

// Quit is a no-op without a tray.
func Quit() {}
