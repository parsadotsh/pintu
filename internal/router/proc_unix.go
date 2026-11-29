//go:build !windows

package router

import (
	"os/exec"
	"syscall"
	"time"
)

// setGroup puts the server in its own process group, so stopping it also
// stops what it started (npx → node, uv → python).
func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	syscall.Kill(-pid, syscall.SIGTERM)
	go func() {
		time.Sleep(3 * time.Second)
		syscall.Kill(-pid, syscall.SIGKILL)
	}()
}
