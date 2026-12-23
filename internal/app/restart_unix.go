//go:build !windows

package app

import (
	"os"
	"syscall"
)

// reexec replaces this process with a fresh Pintu.
func reexec(exe string) error { return syscall.Exec(exe, os.Args, os.Environ()) }
