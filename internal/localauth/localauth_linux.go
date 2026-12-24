package localauth

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

// On Linux the desktop's own dialog (KDE's, GNOME's, …) asks, through polkit:
// for the account's password, or a fingerprint where the system uses one. It
// is the way apps confirm their owner there (1Password does the same).
//
// polkit only knows questions that are described in a system folder, so this
// needs one small file installed there once, by an administrator (SetUp, or
// "pintu install"). Until then, Available says no and everything works as on
// a system without it.

// Policy describes Pintu's question to polkit.
//
//go:embed computer.pintu.app.policy
var Policy []byte

// PolicyPath is where polkit finds it.
const PolicyPath = "/usr/share/polkit-1/actions/computer.pintu.app.policy"

const (
	action    = "computer.pintu.app.confirm"
	authority = "org.freedesktop.PolicyKit1.Authority"
)

var cancelID atomic.Uint64

func polkit(conn *dbus.Conn) dbus.BusObject {
	return conn.Object("org.freedesktop.PolicyKit1", "/org/freedesktop/PolicyKit1/Authority")
}

var status struct {
	sync.Mutex
	at  time.Time
	yes bool
	why string
}

// Available reports whether owner authentication can be requested, and if
// not, why.
func Available() (bool, string) {
	status.Lock()
	defer status.Unlock()
	// The window asks every couple of seconds.
	if time.Since(status.at) > 10*time.Second {
		status.yes, status.why = look()
		status.at = time.Now()
	}
	return status.yes, status.why
}

func forget() {
	status.Lock()
	status.at = time.Time{}
	status.Unlock()
}

func look() (bool, string) {
	if !graphical() {
		return false, "there's no desktop to ask on"
	}
	if _, err := os.Stat(PolicyPath); err != nil {
		return false, "it isn't set up yet"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return false, "the system's message bus doesn't answer"
	}
	defer conn.Close()
	// Asked without a dialog, polkit says whether one would be needed. An
	// unknown question is an error.
	r, err := check(ctx, conn, 0, "")
	switch {
	case err != nil:
		return false, "polkit doesn't answer"
	case !r.Authorized && !r.Challenge:
		return false, "polkit only confirms people who are signed in at this computer"
	}
	return true, ""
}

func graphical() bool { return os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "" }

type result struct {
	Authorized bool
	Challenge  bool
	Details    map[string]string
}

func check(ctx context.Context, conn *dbus.Conn, flags uint32, cancel string) (result, error) {
	subject := struct {
		Kind    string
		Details map[string]dbus.Variant
	}{"system-bus-name", map[string]dbus.Variant{"name": dbus.MakeVariant(conn.Names()[0])}}
	var r result
	err := polkit(conn).CallWithContext(ctx, authority+".CheckAuthorization", 0,
		subject, action, map[string]string{}, flags, cancel).Store(&r)
	return r, err
}

// Authenticate shows the desktop's dialog and blocks until the owner responds
// or ctx is cancelled (which dismisses it). polkit doesn't let an app put its
// own words there, so the reason isn't shown.
func Authenticate(ctx context.Context, _ string) error {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer conn.Close()
	id := "pintu-" + strconv.FormatUint(cancelID.Add(1), 10)
	stop := context.AfterFunc(ctx, func() {
		polkit(conn).Call(authority+".CancelCheckAuthorization", 0, id)
	})
	defer stop()
	const interactive = 1
	r, err := check(context.Background(), conn, interactive, id)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		forget()
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	case r.Authorized:
		return nil
	case r.Details["polkit.dismissed"] != "":
		return ErrCancelled
	case r.Challenge:
		// polkit wanted to ask, and nothing on the desktop can.
		return fmt.Errorf("%w: this desktop has no polkit agent to ask with", ErrUnavailable)
	}
	return ErrFailed
}

// CanSetUp reports whether SetUp could make Available say yes.
func CanSetUp() bool {
	if !graphical() {
		return false
	}
	if _, err := os.Stat(PolicyPath); err == nil {
		return false
	}
	_, err := exec.LookPath("pkexec")
	return err == nil
}

// SetUp installs the file polkit needs. The desktop asks for an
// administrator's password.
func SetUp(ctx context.Context) error {
	tee, err := exec.LookPath("tee")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "pkexec", tee, PolicyPath)
	// The file goes over a pipe, so nothing else can change it on the way.
	cmd.Stdin = bytes.NewReader(Policy)
	var out strings.Builder
	cmd.Stderr = &out
	defer forget()
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && (exit.ExitCode() == 126 || exit.ExitCode() == 127) && !strings.Contains(out.String(), "agent"):
		return ErrCancelled // dismissed, or not an administrator
	}
	return fmt.Errorf("couldn't set it up: %s", strings.TrimSpace(out.String()))
}

// What it's called: to the owner, and to Claude about the owner.
const (
	Name  = "your password"
	Their = "their password"
)
