//go:build windows

package tools

import (
	"os/exec"
	"strconv"
	"syscall"
)

// setProcessGroup makes cancellation kill the whole process tree.
// Untested on Windows in v1.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	cmd.Cancel = func() error {
		return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	}
}

func signalName(*exec.ExitError) string { return "" }
