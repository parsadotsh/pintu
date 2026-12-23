//go:build windows

package tools

import (
	"os/exec"
	"syscall"

	"github.com/parsadotsh/pintu/internal/procs"
	"golang.org/x/sys/windows"
)

// setProcessGroup makes cancellation kill the whole process tree, and keeps
// the command from opening a console window.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	procs.Hide(cmd)
	cmd.Cancel = func() error { return procs.KillTree(cmd.Process.Pid) }
}

func signalName(*exec.ExitError) string { return "" }
