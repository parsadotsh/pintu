//go:build windows

package app

import (
	"os"
	"os/exec"
)

// reexec starts Pintu again and ends this process: Windows can't replace a
// running program in place.
func reexec(exe string) error {
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = append(os.Environ(), restartedEnv+"=1")
	if err := cmd.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
