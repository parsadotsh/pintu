package secrets

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	place   = "the desktop's password store"
	service = "org.freedesktop.secrets"
)

// ErrNoStore: nothing on this system keeps passwords.
var ErrNoStore = errors.New("this system has no password store for Pintu to keep its keys in: turn on KWallet (KDE), or install gnome-keyring, then open Pintu again")

// ErrLocked: the owner didn't unlock it when the desktop asked.
var ErrLocked = errors.New("your password store (KWallet or GNOME Keyring) is locked, and Pintu keeps its keys there: open Pintu again, and unlock it when your desktop asks")

func explain(err error) error {
	if strings.Contains(err.Error(), "failed to unlock") || strings.Contains(err.Error(), "dismissed") {
		return ErrLocked
	}
	return err
}

var awake struct {
	sync.Mutex
	yes bool
}

// wake makes sure a password store answers. Desktops usually start theirs at
// login. If this one hasn't (automatic login, say, or Pintu was quicker), it
// is started here: GNOME's by the standard name, but KDE's only by its own.
func wake() error {
	awake.Lock()
	defer awake.Unlock()
	if awake.yes {
		return nil
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return ErrNoStore
	}
	defer conn.Close()
	bus := conn.BusObject()
	there := func() bool {
		var yes bool
		return bus.Call("org.freedesktop.DBus.NameHasOwner", 0, service).Store(&yes) == nil && yes
	}
	for _, name := range []string{service, "org.kde.secretservicecompat", "org.kde.kwalletd6"} {
		if there() {
			break
		}
		bus.Call("org.freedesktop.DBus.StartServiceByName", 0, name, uint32(0))
	}
	for end := time.Now().Add(5 * time.Second); !there(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			return ErrNoStore
		}
	}
	awake.yes = true
	return nil
}
