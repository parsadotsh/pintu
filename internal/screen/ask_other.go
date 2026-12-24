//go:build !linux

package screen

// Answer and Ask are only for Linux (macOS's permission is in the permissions
// package).
func Answer() string { return "" }
func Ask() error     { return ErrNotAllowed }
