//go:build windows

package main

import (
	"os"
	"syscall"
)

// attachConsole reconnects stdout and stderr to the terminal that started
// Session Gate, if any. Release builds use the GUI subsystem (-H windowsgui)
// so that no console window opens when it is started normally; without
// this, "session-gate doctor" typed in a terminal would print nothing.
func attachConsole() {
	if _, err := os.Stdout.Stat(); err == nil {
		return // already has a usable stdout (console build, or redirected)
	}
	const attachParentProcess = uintptr(^uint32(0)) // ATTACH_PARENT_PROCESS
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("AttachConsole").Call(attachParentProcess)
	if r == 0 {
		return // started from Explorer or at login: no terminal to attach to
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
}
