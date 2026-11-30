//go:build !darwin || !cgo

package desktop

// The amber pill is macOS only; elsewhere the tray shows Pintu's icon and
// its tooltip says whether Pintu is unlocked.
const pillSupported = false

func showPill([]byte, string, bool) {}
func hidePill()                     {}
