//go:build windows

package router

import (
	"os/exec"

	"github.com/parsadotsh/pintu/internal/procs"
)

func setGroup(cmd *exec.Cmd) { procs.Hide(cmd) }

// killGroup stops the server and what it started (npx → node).
func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if procs.KillTree(cmd.Process.Pid) != nil {
		cmd.Process.Kill()
	}
}
