//go:build !darwin || !cgo

package localauth

import "context"

// Available reports whether owner authentication can be requested. Only
// macOS is supported in v1.
func Available() (bool, string) {
	return false, "Touch ID approval is only available on macOS"
}

// Authenticate always fails with ErrUnavailable on this platform.
func Authenticate(ctx context.Context, reason string) error { return ErrUnavailable }
