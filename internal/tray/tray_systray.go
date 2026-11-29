//go:build !darwin || cgo

package tray

import (
	"fmt"
	"runtime"
	"sync"

	"fyne.io/systray"

	"github.com/parsadotsh/session-gate/internal/icon"
)

// Available reports whether this build has a tray.
const Available = true

// Run shows the tray and blocks until Quit. It must be called from the
// main goroutine (macOS requires UI on the main thread).
func Run(actions Actions, updates <-chan Model) {
	systray.Run(func() { onReady(actions, updates) }, func() {})
}

// Quit removes the tray icon and makes Run return.
func Quit() { systray.Quit() }

type slot struct {
	parent, approve, deny *systray.MenuItem
	id                    string
}

func onReady(a Actions, updates <-chan Model) {
	switch runtime.GOOS {
	case "darwin":
		png := icon.TrayPNG(44)
		systray.SetTemplateIcon(png, png)
	case "windows":
		systray.SetIcon(icon.TrayICO(32))
	default:
		systray.SetIcon(icon.TrayPNG(44))
	}
	systray.SetTooltip("Session Gate")

	headline := systray.AddMenuItem("Session Gate: starting…", "")
	headline.Disable()
	login := systray.AddMenuItem("Sign in to Tailscale…", "Opens the Tailscale sign-in page")
	login.Hide()
	systray.AddSeparator()

	var slots [maxPendingSlots]*slot
	for i := range slots {
		p := systray.AddMenuItem("", "")
		s := &slot{parent: p, approve: p.AddSubMenuItem("Approve with Touch ID…", ""), deny: p.AddSubMenuItem("Deny", "")}
		p.Hide()
		slots[i] = s
	}
	sessions := systray.AddMenuItem("No active sessions", "")
	sessions.Disable()
	revoke := systray.AddMenuItem("Revoke all sessions", "Ends every session immediately")
	revoke.Hide()
	systray.AddSeparator()
	setup := systray.AddMenuItem("Open setup page…", "Phones, authenticator app, Claude connector, activity")
	systray.AddSeparator()
	quit := systray.AddMenuItem("Quit Session Gate", "")

	var mu sync.Mutex // guards loginURL and slot ids (read by click handlers)
	var loginURL string
	apply := func(m Model) {
		mu.Lock()
		defer mu.Unlock()
		headline.SetTitle("Session Gate: " + m.Headline)
		loginURL = m.LoginURL
		if m.LoginURL != "" {
			login.Show()
		} else {
			login.Hide()
		}
		for i, s := range slots {
			if i >= len(m.Pending) {
				s.parent.Hide()
				s.id = ""
				continue
			}
			r := m.Pending[i]
			s.id = r.ID
			s.parent.SetTitle(fmt.Sprintf("Request %s: %s", r.Code, short(r.Reason)))
			if m.TouchID {
				s.approve.SetTitle("Approve with Touch ID…")
				s.approve.Enable()
			} else {
				s.approve.SetTitle("Approve on your phone (Touch ID unavailable)")
				s.approve.Disable()
			}
			s.parent.Show()
		}
		switch m.Sessions {
		case 0:
			sessions.SetTitle("No active sessions")
			revoke.Hide()
		case 1:
			sessions.SetTitle("1 active session")
			revoke.Show()
		default:
			sessions.SetTitle(fmt.Sprintf("%d active sessions", m.Sessions))
			revoke.Show()
		}
		// A count next to the icon when something is waiting.
		if n := len(m.Pending); n > 0 {
			systray.SetTitle(fmt.Sprint(n))
			systray.SetTooltip(fmt.Sprintf("Session Gate: %d request(s) waiting for approval", n))
		} else {
			systray.SetTitle("")
			systray.SetTooltip("Session Gate: " + m.Headline)
		}
	}

	go func() {
		for m := range updates {
			apply(m)
		}
	}()
	for _, s := range slots {
		go func() {
			for {
				var deny bool
				select {
				case <-s.approve.ClickedCh:
				case <-s.deny.ClickedCh:
					deny = true
				}
				mu.Lock()
				id := s.id
				mu.Unlock()
				switch {
				case id == "":
				case deny:
					a.Deny(id)
				default:
					a.Approve(id)
				}
			}
		}()
	}
	go func() {
		for {
			select {
			case <-login.ClickedCh:
				mu.Lock()
				u := loginURL
				mu.Unlock()
				if u != "" {
					a.OpenURL(u)
				}
			case <-revoke.ClickedCh:
				a.RevokeAll()
			case <-setup.ClickedCh:
				a.OpenSetup()
			case <-quit.ClickedCh:
				a.Quit()
				return
			}
		}
	}()
}

func short(s string) string {
	if s == "" {
		return "no reason given"
	}
	r := []rune(s)
	if len(r) > 40 {
		return string(r[:39]) + "…"
	}
	return s
}
