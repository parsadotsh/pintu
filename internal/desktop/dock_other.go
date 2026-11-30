//go:build !darwin || !cgo

package desktop

// inDock is macOS only (elsewhere a window is always on the taskbar).
func inDock(bool) {}
