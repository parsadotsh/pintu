//go:build !windows

// Package procs has what starting programs needs on Windows, where Pintu is
// an app without a console.
package procs

import "os/exec"

// Hide does nothing here: only Windows opens console windows.
func Hide(*exec.Cmd) {}
