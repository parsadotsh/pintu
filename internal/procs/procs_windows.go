//go:build windows

// Package procs has what starting programs needs on Windows, where Pintu is
// an app without a console.
package procs

import (
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// Hide keeps a console program from opening a window of its own.
func Hide(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// KillTree ends a process and everything it started.
func KillTree(pid int) error {
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	Hide(kill)
	return kill.Run()
}
