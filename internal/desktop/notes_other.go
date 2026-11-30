//go:build !darwin

package desktop

import "github.com/wailsapp/wails/v3/pkg/application"

// Native notifications are macOS only for now.
type notes struct{}

func newNotes(*App) (*notes, []application.Service) { return nil, nil }
func (n *notes) listen()                            {}

// AskToNotify does nothing here.
func (d *App) AskToNotify() {}

// NotifyResumed does nothing here.
func (d *App) NotifyResumed(sessionID, title, subtitle, body string) {}
