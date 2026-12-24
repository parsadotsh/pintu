package desktop

import (
	"os"
	"runtime"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// notes are native notifications ("Claude resumed", with Lock now). On macOS
// they need an app bundle (a bundle identifier); a bare binary (development,
// tests) goes without. On Linux they go over the session bus.
type notes struct {
	d    *App
	ns   *notifications.NotificationService
	bus  *linuxNotes // Linux's, instead of ns
	once sync.Once
	ok   bool
}

func newNotes(d *App) (*notes, []application.Service) {
	if d.opts.Quiet {
		return nil, nil // a test
	}
	switch runtime.GOOS {
	case "darwin":
		exe, err := os.Executable()
		if err != nil || !strings.Contains(exe, ".app/Contents/MacOS/") {
			return nil, nil
		}
	case "linux":
		if !haveSessionBus() {
			return nil, nil
		}
		n := &notes{d: d}
		if n.bus = newLinuxNotes(d.opts.Logger, n.clicked); n.bus == nil {
			return nil, nil
		}
		return n, nil
	}
	n := &notes{d: d, ns: notifications.New()}
	return n, []application.Service{application.NewService(n.ns)}
}

// resumed is what the id of a "resumed" notification starts with; the
// unlock's own id follows.
const resumed = "resumed-"

// clicked is a click on Linux.
func (n *notes) clicked(id, button, token string) {
	session, isResumed := strings.CutPrefix(id, resumed)
	switch {
	case isResumed && button == "lock":
		n.bus.close(id)
		if n.d.opts.OnLock != nil {
			n.d.opts.OnLock(session)
		}
	case isResumed:
		n.d.showMain("sess:"+session, token)
	default:
		n.d.showMain("", token)
	}
}

// listen handles clicks: Lock now locks; the notification itself opens
// that unlock in Pintu.
func (n *notes) listen() {
	if n == nil || n.bus != nil {
		return
	}
	n.ns.OnNotificationResponse(func(r notifications.NotificationResult) {
		if r.Error != nil {
			return
		}
		id, _ := r.Response.UserInfo["session"].(string)
		if id == "" {
			n.d.ShowMain("")
			return
		}
		if r.Response.ActionIdentifier == "lock" {
			if n.d.opts.OnLock != nil && id != "" {
				n.d.opts.OnLock(id)
			}
			return
		}
		n.d.ShowMain("sess:" + id)
	})
}

// ready registers the notification's action and asks macOS, once, whether
// Pintu may show notifications.
func (n *notes) ready() bool {
	n.once.Do(func() {
		_ = n.ns.RegisterNotificationCategory(notifications.NotificationCategory{ID: "resumed",
			Actions: []notifications.NotificationAction{{ID: "lock", Title: "Lock now"}}})
		ok, _ := n.ns.CheckNotificationAuthorization()
		if !ok {
			ok, _ = n.ns.RequestNotificationAuthorization()
		}
		n.ok = ok
	})
	return n.ok
}

// AskToNotify asks macOS, once, whether Pintu may show notifications. It is
// called at the first unlock, when the question makes sense.
func (d *App) AskToNotify() {
	if d.notes != nil && d.notes.bus == nil {
		go d.notes.ready()
	}
}

// NotifyResumed tells the owner an app is using the computer again after a
// while, with Lock now; clicking it opens that unlock in Pintu.
func (d *App) NotifyResumed(sessionID, title, subtitle, body string) {
	n := d.notes
	if n == nil {
		return
	}
	if n.bus != nil {
		if subtitle != "" {
			body = subtitle + "\n" + body
		}
		go n.bus.show(resumed+sessionID, title, body, false, button{"lock", "Lock now"})
		return
	}
	go func() {
		if !n.ready() {
			return
		}
		if err := n.ns.SendNotificationWithActions(notifications.NotificationOptions{
			ID: resumed + sessionID, Title: title, Subtitle: subtitle, Body: body, CategoryID: "resumed",
			Data: map[string]any{"session": sessionID},
		}); err != nil {
			d.opts.Logger.Warn("notification", "err", err)
		}
	}()
}
