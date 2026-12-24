package desktop

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/godbus/dbus/v5"
)

// prefersDark asks the desktop whether apps should be dark.
func prefersDark() bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var v dbus.Variant
	if err := conn.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop").CallWithContext(ctx,
		"org.freedesktop.portal.Settings.Read", 0, "org.freedesktop.appearance", "color-scheme").Store(&v); err != nil {
		return false
	}
	for { // Read wraps the value twice
		inner, ok := v.Value().(dbus.Variant)
		if !ok {
			break
		}
		v = inner
	}
	n, _ := v.Value().(uint32)
	return n == 1
}

// dressAutostart gives the login entry Pintu's icon (desktops list them).
func dressAutostart(id string) {
	conf, err := os.UserConfigDir()
	if err != nil {
		return
	}
	p := filepath.Join(conf, "autostart", id+".desktop")
	b, err := os.ReadFile(p)
	if err != nil || bytes.Contains(b, []byte("\nIcon=")) {
		return
	}
	os.WriteFile(p, append(bytes.TrimRight(b, "\n"), "\nIcon="+AppID+"\n"...), 0o644)
}
