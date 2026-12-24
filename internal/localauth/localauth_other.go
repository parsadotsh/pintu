//go:build !linux && (!darwin || !cgo)

package localauth

import "context"

// Available reports whether owner authentication can be requested. It can on
// macOS and Linux.
func Available() (bool, string) {
	return false, "Pintu can't ask for you on this system yet"
}

// Authenticate always fails with ErrUnavailable on this platform.
func Authenticate(ctx context.Context, reason string) error { return ErrUnavailable }

// CanSetUp: nothing to set up here.
func CanSetUp() bool { return false }

// SetUp always fails with ErrUnavailable on this platform.
func SetUp(context.Context) error { return ErrUnavailable }

// What it's called: to the owner, and to Claude about the owner.
const (
	Name  = "your password"
	Their = "their password"
)
