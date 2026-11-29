// Package tray shows Session Gate in the menu bar (macOS) / system tray.
package tray

// Model is what the tray displays.
type Model struct {
	Headline string // e.g. "Ready", "Sign in to Tailscale"
	LoginURL string // set when Tailscale needs a sign-in
	Setup    bool   // setup is incomplete
	Pending  []Item // session and connection requests waiting for approval
	Sessions int
	TouchID  bool // local approval possible
}

// Item is a request waiting for approval.
type Item struct {
	ID    string // session request (req_…) or connection request (auth_…)
	Title string // e.g. "Session K7Q-4MZ: deploy the site"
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

// maxPendingSlots is how many pending requests the menu shows.
const maxPendingSlots = 5
