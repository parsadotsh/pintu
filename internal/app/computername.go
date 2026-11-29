package app

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// computerName is the name people know this computer by, e.g. "Parsa's
// MacBook Pro", for the request page. "" if unknown.
func computerName() string {
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("/usr/sbin/scutil", "--get", "ComputerName").Output(); err == nil {
			if n := strings.TrimSpace(string(out)); n != "" {
				return n
			}
		}
	}
	n, err := os.Hostname()
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(n, ".local")
}
