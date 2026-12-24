package screen

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Supported: on Linux, the desktop takes the picture (its portal), of the
// whole screen. Wayland doesn't let one app see another's windows, so there
// is no list of them. The desktop asks the owner the first time, and
// remembers the answer.
const Supported = true

// WholeScreenOnly: there are no single windows or displays to choose.
const WholeScreenOnly = true

// AppID names Pintu to the portal, which remembers the owner's answer under
// it. It has to be the name of the installed .desktop file.
const AppID = "computer.pintu.app"

const portal = "org.freedesktop.portal.Desktop"

var errWindows = errors.New("on Linux, Pintu can only take a screenshot of the whole screen: leave out app, window_id and list_windows, and use crop to see a part of it")

func Windows() ([]Window, error) { return nil, errWindows }

// ScreenAllowed: only asking tells.
func ScreenAllowed() bool { return true }

// patience is how long the desktop's question may stay open: Claude waits.
const patience = 45 * time.Second

func capture(t Target, _ *Window) ([]byte, error) {
	if t.Display > 1 {
		return nil, errWindows
	}
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, errors.New("Pintu can't take screenshots without a desktop session")
	}
	defer conn.Close()
	desk := conn.Object(portal, "/org/freedesktop/portal/desktop")
	// Older portals don't have this, and tell who is asking some other way.
	desk.CallWithContext(ctx, "org.freedesktop.host.portal.Registry.Register", 0, AppID, map[string]dbus.Variant{})

	// The answer comes as a signal, on a path known beforehand, so that it
	// can't come before anyone listens.
	var b [8]byte
	rand.Read(b[:])
	token := "pintu" + hex.EncodeToString(b[:])
	sender := strings.ReplaceAll(strings.TrimPrefix(conn.Names()[0], ":"), ".", "_")
	path := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + sender + "/" + token)
	if err := conn.AddMatchSignal(dbus.WithMatchObjectPath(path), dbus.WithMatchInterface("org.freedesktop.portal.Request")); err != nil {
		return nil, err
	}
	signals := make(chan *dbus.Signal, 4)
	conn.Signal(signals)
	var handle dbus.ObjectPath
	if err := desk.CallWithContext(ctx, "org.freedesktop.portal.Screenshot.Screenshot", 0, "", map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(token),
		"interactive":  dbus.MakeVariant(false),
	}).Store(&handle); err != nil {
		return nil, fmt.Errorf("this desktop can't take screenshots for Pintu (it needs xdg-desktop-portal, with the part for this desktop): %w", err)
	}
	for {
		select {
		case <-ctx.Done():
			conn.Object(portal, path).Call("org.freedesktop.portal.Request.Close", 0)
			return nil, ErrNotAllowed
		case s, ok := <-signals:
			if !ok {
				return nil, errors.New("the desktop session ended")
			}
			if s.Path != path || s.Name != "org.freedesktop.portal.Request.Response" {
				continue
			}
			var code uint32
			var res map[string]dbus.Variant
			if err := dbus.Store(s.Body, &code, &res); err != nil {
				return nil, err
			}
			if code != 0 {
				return nil, ErrNotAllowed
			}
			uri, _ := res["uri"].Value().(string)
			u, err := url.Parse(uri)
			if err != nil || u.Scheme != "file" {
				return nil, fmt.Errorf("the desktop answered without a picture")
			}
			data, err := os.ReadFile(u.Path)
			// The desktop leaves the file in the owner's Pictures or /tmp.
			os.Remove(u.Path)
			return data, err
		}
	}
}

// Where the desktop keeps the owner's answers.
const (
	answers     = "org.freedesktop.impl.portal.PermissionStore"
	answersPath = "/org/freedesktop/impl/portal/PermissionStore"
)

// Answer is what the owner told the desktop about Pintu's screenshots: "yes",
// "no", or "" if it hasn't asked yet.
func Answer() string {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return ""
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var given map[string][]string
	var data dbus.Variant
	if err := conn.Object(answers, answersPath).CallWithContext(ctx, answers+".Lookup", 0, "screenshot", "screenshot").Store(&given, &data); err != nil {
		return ""
	}
	if a := given[AppID]; len(a) > 0 && (a[0] == "yes" || a[0] == "no") {
		return a[0]
	}
	return ""
}

// Ask has the desktop ask the owner to allow screenshots (by taking one, which
// is thrown away). After a "no" it wouldn't ask again by itself, so that is
// forgotten first: only call this when the owner wants to be asked.
func Ask() error {
	if Answer() == "no" {
		if conn, err := dbus.ConnectSessionBus(); err == nil {
			conn.Object(answers, answersPath).Call(answers+".DeletePermission", 0, "screenshot", "screenshot", AppID)
			conn.Close()
		}
	}
	_, err := capture(Target{}, nil)
	return err
}
