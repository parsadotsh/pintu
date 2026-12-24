//go:build !linux

package app

import "errors"

var errInstall = errors.New("only Linux installs this way: on a Mac, move Pintu to Applications; on Windows, run Pintu-Setup.exe")

func Install() error   { return errInstall }
func Uninstall() error { return errInstall }

// packages is only for Linux.
func packages() []string { return nil }
