//go:build linux

package desktop

import (
	"sync"

	"github.com/ebitengine/purego"
	"github.com/godbus/dbus/v5"
)

// haveSessionBus reports whether the desktop's message bus answers. Wails
// stops the whole app when it can't reach it for single-instance or
// notifications, and Pintu can do without both.
var haveSessionBus = sync.OnceValue(func() bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	conn.Close()
	return true
})

// Missing names what the window needs and this system doesn't have, or "".
var Missing = sync.OnceValue(func() string {
	for _, lib := range []struct{ file, name string }{
		{"libgtk-4.so.1", "GTK 4"},
		{"libwebkitgtk-6.0.so.4", "WebKitGTK 6.0"},
	} {
		if _, err := purego.Dlopen(lib.file, purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			return lib.name + " (" + lib.file + ")"
		}
	}
	return ""
})
