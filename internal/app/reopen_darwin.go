package app

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// reopenWhenGone has macOS open the app bundle again (with the same
// arguments) once this process has exited.
func reopenWhenGone(app string) error {
	script := `pid=$1; app=$2; shift 2; while kill -0 "$pid" 2>/dev/null; do sleep 0.1; done; exec /usr/bin/open -n "$app" --args "$@"`
	cmd := exec.Command("/bin/sh", append([]string{"-c", script, "sh", strconv.Itoa(os.Getpid()), app}, os.Args[1:]...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}
