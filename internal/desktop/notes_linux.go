package desktop

import (
	"golang.org/x/sys/unix"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"github.com/godbus/dbus/v5"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// linuxNotes shows notifications over the session bus. Wails has some too,
// but they don't say which app they're from (so desktops show no icon, and
// can't list Pintu in their settings), and drop the token a click comes with,
// without which Wayland doesn't let Pintu's window come forward.
type linuxNotes struct {
	conn   *dbus.Conn
	logger *slog.Logger
	// clicked gets the button ("" for the notification itself).
	clicked func(id, button, token string)

	mu     sync.Mutex
	ids    map[string]uint32 // ours to the desktop's
	tokens map[uint32]string
}

const (
	notifyName  = "org.freedesktop.Notifications"
	notifyPath  = "/org/freedesktop/Notifications"
	urgencyHigh = 2
)

func newLinuxNotes(logger *slog.Logger, clicked func(id, button, token string)) *linuxNotes {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil
	}
	if err := conn.AddMatchSignal(dbus.WithMatchInterface(notifyName), dbus.WithMatchObjectPath(notifyPath)); err != nil {
		conn.Close()
		return nil
	}
	n := &linuxNotes{conn: conn, logger: logger, clicked: clicked, ids: map[string]uint32{}, tokens: map[uint32]string{}}
	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)
	go func() {
		for s := range signals {
			n.signal(s)
		}
	}()
	return n
}

func (n *linuxNotes) signal(s *dbus.Signal) {
	if len(s.Body) < 2 {
		return
	}
	theirs, _ := s.Body[0].(uint32)
	n.mu.Lock()
	id := ""
	for k, v := range n.ids {
		if v == theirs {
			id = k
		}
	}
	if id == "" {
		n.mu.Unlock()
		return // another app's
	}
	token := n.tokens[theirs]
	switch s.Name {
	case notifyName + ".ActivationToken": // comes before ActionInvoked
		n.tokens[theirs], _ = s.Body[1].(string)
	case notifyName + ".NotificationClosed":
		delete(n.ids, id)
		delete(n.tokens, theirs)
	}
	n.mu.Unlock()
	if s.Name == notifyName+".ActionInvoked" {
		button, _ := s.Body[1].(string)
		if button == "default" {
			button = ""
		}
		n.clicked(id, button, token)
	}
}

type button struct{ id, title string }

// show shows a notification, in place of the one with the same id.
func (n *linuxNotes) show(id, title, body string, urgent bool, buttons ...button) {
	actions := []string{"default", "Open Pintu"}
	for _, b := range buttons {
		actions = append(actions, b.id, b.title)
	}
	hints := map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant(AppID)}
	if urgent {
		hints["urgency"] = dbus.MakeVariant(byte(urgencyHigh)) // stays until it's dealt with
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var theirs uint32
	err := n.conn.Object(notifyName, notifyPath).Call(notifyName+".Notify", 0,
		"Pintu", n.ids[id], AppID, title, body, actions, hints, int32(-1)).Store(&theirs)
	if err != nil {
		n.logger.Warn("notification", "err", err)
		return
	}
	n.ids[id] = theirs
}

// close takes a notification away, if it's still there.
func (n *linuxNotes) close(id string) {
	n.mu.Lock()
	theirs, ok := n.ids[id]
	n.mu.Unlock()
	if ok {
		n.conn.Object(notifyName, notifyPath).Call(notifyName+".CloseNotification", dbus.FlagNoReplyExpected, theirs)
	}
}

// Complain tells the owner why Pintu couldn't start: opened from the app menu
// or at login, it has no other way to say so. In a terminal it has, and this
// does nothing.
func Complain(message string) {
	if st, err := os.Stderr.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		if _, err := unix.IoctlGetTermios(int(os.Stderr.Fd()), unix.TCGETS); err == nil {
			return
		}
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return
	}
	defer conn.Close()
	conn.Object(notifyName, notifyPath).Call(notifyName+".Notify", 0, "Pintu", uint32(0), AppID, "Pintu couldn't start", strings.ToUpper(message[:1])+message[1:],
		[]string{}, map[string]dbus.Variant{"desktop-entry": dbus.MakeVariant(AppID), "urgency": dbus.MakeVariant(byte(urgencyHigh))}, int32(-1))
	// GNOME takes it down once whoever sent it is gone.
	time.Sleep(12 * time.Second)
}

// useToken has the window come forward with the token of the click that asked
// for it. On the main thread, before the window is shown or focused.
func useToken(w *application.WebviewWindow, token string) {
	if token == "" || w.NativeWindow() == nil {
		return
	}
	setStartupID := sync.OnceValue(func() (f func(window uintptr, id string)) {
		gtk, err := purego.Dlopen("libgtk-4.so.1", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err == nil {
			purego.RegisterLibFunc(&f, gtk, "gtk_window_set_startup_id")
		}
		return f
	})()
	if setStartupID != nil {
		setStartupID(uintptr(w.NativeWindow()), token)
	}
}
