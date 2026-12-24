//go:build !linux

package desktop

import (
	"log/slog"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// What only Linux has.
type linuxNotes struct{}

type button struct{ id, title string }

func newLinuxNotes(*slog.Logger, func(id, button, token string)) *linuxNotes { return nil }

func (*linuxNotes) show(id, title, body string, urgent bool, buttons ...button) {}
func (*linuxNotes) close(id string)                                             {}

// Complain is only for Linux.
func Complain(string) {}

func useToken(*application.WebviewWindow, string) {}

func allowWindow(*slog.Logger) {}

func prefersDark() bool { return false }

func dressAutostart(string) {}
