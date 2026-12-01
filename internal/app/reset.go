package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/netx"
	"github.com/parsadotsh/session-gate/internal/secrets"
	"github.com/parsadotsh/session-gate/internal/store"
)

// dataFiles are the entries Pintu creates in its data folder. Reset
// removes only these (never the whole folder, which the user may have
// pointed somewhere shared with --data-dir), then the folder if it is empty.
var dataFiles = []string{
	"session-gate.db", "session-gate.db-wal", "session-gate.db-shm", "session-gate.db-journal",
	"config.json", "session-gate.log", "session-gate.log.1", "secrets.json",
	"tailscale", "command-output", lockName,
}

// wipe deletes the keychain items and Pintu's files in the data folder.
func wipe(dataDir string, sec secrets.Store) error {
	var errs []error
	for _, name := range secrets.All {
		if err := sec.Delete(name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			errs = append(errs, fmt.Errorf("keychain item %s: %w", name, err))
		}
	}
	for _, name := range dataFiles {
		if err := os.RemoveAll(filepath.Join(dataDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	os.Remove(dataDir) // only succeeds if empty
	return errors.Join(errs...)
}

// reset is the setup page's "Erase Pintu and start over". It signs this
// machine out of Tailscale (which removes it from the tailnet), then, once
// the page has its answer, wipes everything and restarts into first run.
func (a *App) reset() error {
	a.audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Pintu", Summary: "Pintu erased"})
	a.gate.RevokeAll()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := a.network.Logout(ctx); err != nil {
		a.logger.Warn("signing out of Tailscale", "err", err)
	}
	go func() {
		time.Sleep(700 * time.Millisecond) // let the page get its response
		// Not a.stop(): Run would return and the process exit before the
		// restart. exec replaces the whole process anyway.
		a.servers.Close()
		a.db.Close()
		if err := wipe(a.opts.DataDir, a.secrets); err != nil {
			a.logger.Error("erasing Pintu", "err", err)
		}
		restart()
	}()
	return nil
}

// restart replaces this process with a fresh copy of itself.
func restart() {
	exe, err := os.Executable()
	if err == nil {
		// The Mac app: quit, and let macOS open a fresh copy once this one
		// is gone. Replacing the program in place (exec) keeps the same
		// process, and macOS its menu-bar item, which the new program can't
		// draw in: a blank gap, and no Pintu icon.
		if app := appBundle(exe); app != "" {
			script := `pid=$1; app=$2; shift 2; while kill -0 "$pid" 2>/dev/null; do sleep 0.1; done; exec /usr/bin/open -n "$app" --args "$@"`
			cmd := exec.Command("/bin/sh", append([]string{"-c", script, "sh", strconv.Itoa(os.Getpid()), app}, os.Args[1:]...)...)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err = cmd.Start(); err == nil {
				os.Exit(0)
			}
		}
		err = syscall.Exec(exe, os.Args, os.Environ())
	}
	fmt.Fprintln(os.Stderr, "pintu: restarting after reset:", err)
	os.Exit(0)
}

// appBundle is the macOS app bundle exe runs from ("…/Pintu.app"), or "".
func appBundle(exe string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	app := filepath.Dir(contents)
	if filepath.Base(macos) == "MacOS" && filepath.Base(contents) == "Contents" && strings.HasSuffix(app, ".app") {
		return app
	}
	return ""
}

// Reset is the command-line "pintu reset": the same as the setup page's,
// for when Pintu isn't running (or won't start).
func Reset(opts Options) error {
	unlock, err := lockDataDir(opts.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	sec, err := SecretStore(opts)
	if err != nil {
		return err
	}
	dbPath := filepath.Join(opts.DataDir, "session-gate.db")
	if store.Exists(dbPath) {
		if keys, err := loadKeys(sec, true); err == nil {
			if db, err := store.Open(dbPath, keys); err == nil {
				fmt.Println("Signing this computer out of Tailscale…")
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				err := netx.LogoutStored(ctx, filepath.Join(opts.DataDir, "tailscale"), db, slog.New(slog.NewTextHandler(io.Discard, nil)))
				cancel()
				if err != nil {
					fmt.Println("  Couldn't sign out of Tailscale:", err)
					fmt.Println("  Remove this computer at", netx.AdminMachinesURL)
				}
				db.Close()
			}
		}
	}
	if err := wipe(opts.DataDir, sec); err != nil {
		return err
	}
	fmt.Println("Pintu is erased. Open it again to set it up from the start.")
	fmt.Println("If you turned on Funnel for it, you can remove the \"funnel\" lines from your Tailscale policy:", netx.AdminPolicyURL)
	return nil
}
