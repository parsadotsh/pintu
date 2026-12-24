// Package localauth asks the operating system to confirm that the owner is
// present (Touch ID, Apple Watch or the account password on macOS; the
// account password or a fingerprint, through polkit, on Linux). Unlike a click
// on a menu item, this can't be synthesised by another process.
package localauth

import "errors"

var (
	// ErrUnavailable means the OS offers no owner authentication.
	ErrUnavailable = errors.New("owner authentication is not available on this computer")
	// ErrCancelled means the user (or the program) dismissed the prompt.
	ErrCancelled = errors.New("authentication was cancelled")
	// ErrFailed means authentication failed.
	ErrFailed = errors.New("authentication failed")
)
