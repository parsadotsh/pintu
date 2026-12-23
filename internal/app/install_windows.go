//go:build windows

package app

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// noteInstalled keeps the version in Windows' list of installed apps right
// after Pintu has updated itself (the installer wrote it).
func noteInstalled(version string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Uninstall\Pintu`, registry.SET_VALUE)
	if err != nil {
		return // not installed with the installer
	}
	defer k.Close()
	k.SetStringValue("DisplayVersion", strings.TrimPrefix(version, "v"))
}
