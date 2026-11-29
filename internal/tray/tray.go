// Package tray shows Session Gate in the menu bar (macOS) / system tray.
package tray

import "github.com/parsadotsh/session-gate/internal/gate"

// Model is what the tray displays.
type Model struct {
	Headline string // e.g. "Ready", "Sign in to Tailscale"
	LoginURL string // set when Tailscale needs a sign-in
	Setup    bool   // setup is incomplete
	Pending  []gate.Request
	Sessions int
	TouchID  bool // local approval possible
}

// Actions are invoked from the tray. They are called on the tray's own
// goroutine and must not block for long (start goroutines for prompts).
type Actions struct {
	OpenSetup func()
	OpenURL   func(url string)
	Approve   func(id string)
	Deny      func(id string)
	RevokeAll func()
	Quit      func()
}

// maxPendingSlots is how many pending requests the menu shows (the gate
// allows 3).
const maxPendingSlots = 3
