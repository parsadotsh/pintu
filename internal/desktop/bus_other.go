//go:build !linux

package desktop

func haveSessionBus() bool { return true }

// Missing names what the window needs and this system doesn't have, or "".
func Missing() string { return "" }
