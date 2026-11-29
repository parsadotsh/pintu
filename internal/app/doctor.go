package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"

	"github.com/parsadotsh/session-gate/internal/config"
	"github.com/parsadotsh/session-gate/internal/localauth"
	"github.com/parsadotsh/session-gate/internal/secrets"
	"github.com/parsadotsh/session-gate/internal/store"
	"github.com/parsadotsh/session-gate/internal/tray"
)

// Doctor prints a diagnostic report without changing anything. It returns
// the process exit code.
func Doctor(opts Options) int {
	problems := 0
	ok := func(name, detail string) { fmt.Printf("  ✓ %-20s %s\n", name, detail) }
	bad := func(name, detail string) { problems++; fmt.Printf("  ✗ %-20s %s\n", name, detail) }
	info := func(name, detail string) { fmt.Printf("  · %-20s %s\n", name, detail) }

	fmt.Printf("Session Gate %s (%s/%s, %s)\n\n", opts.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	info("data folder", opts.DataDir)

	cfgPath := filepath.Join(opts.DataDir, "config.json")
	if cfg, err := loadConfigReadOnly(cfgPath); err != nil {
		bad("config", err.Error())
	} else {
		ok("config", fmt.Sprintf("%s mode, hostname %q, approval page %s, idle timeout %s, IP allowlist %v",
			cfg.Mode, cfg.Hostname, cfg.ApprovalPage, cfg.IdleTimeout.D(), cfg.IPAllowlist.Enabled))
	}

	sec, err := SecretStore(opts)
	if err != nil {
		bad("secrets", err.Error())
		return 1
	}
	info("secrets", sec.Describe())
	dbPath := filepath.Join(opts.DataDir, "session-gate.db")
	var keys store.Keys
	for _, name := range []string{secrets.MasterKey, secrets.TailscaleStateKey, secrets.ConnectorKey, secrets.VAPIDPrivateKey} {
		v, err := sec.Get(name)
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			info(name, "not created yet")
		case err != nil:
			bad(name, err.Error())
		default:
			ok(name, "present")
			if name == secrets.MasterKey {
				keys.Master, _ = base64.StdEncoding.DecodeString(v)
			}
			if name == secrets.TailscaleStateKey {
				keys.TailscaleState, _ = base64.StdEncoding.DecodeString(v)
			}
		}
	}

	switch {
	case !store.Exists(dbPath):
		info("database", "not created yet (first run)")
	case keys.Master == nil || keys.TailscaleState == nil:
		bad("database", "exists, but its keys are missing from the keychain")
	default:
		if db, err := store.Open(dbPath, keys); err != nil {
			bad("database", err.Error())
		} else {
			n, _ := store.List[map[string]any](db, store.KindPasskey)
			p, _ := store.List[map[string]any](db, store.KindPushSub)
			s, _ := store.List[map[string]any](db, store.KindSession)
			g, _ := store.List[map[string]any](db, store.KindGrant)
			ok("database", fmt.Sprintf("opens and decrypts; %d passkey(s), %d notification device(s), %d session(s)", len(n), len(p), len(s)))
			var conn connectorSetting
			if err := db.Get(store.KindSetting, settingConnector, &conn); err == nil {
				mode := conn.Mode
				if !validMode(mode) {
					mode = "oauth"
				}
				ok("connector", fmt.Sprintf("%s mode; %d connected app(s)", mode, len(g)))
			}
			db.Close()
		}
	}

	if avail, why := localauth.Available(); avail {
		ok("Touch ID", "available for approving on this computer")
	} else {
		info("Touch ID", why)
	}
	if tray.Available {
		ok("menu bar", "available")
	} else {
		info("menu bar", "not in this build (run with --headless)")
	}
	fmt.Println()
	if problems > 0 {
		fmt.Printf("%d problem(s) found.\n", problems)
		return 1
	}
	fmt.Println("No problems found.")
	return 0
}

// loadConfigReadOnly validates config.json without creating it.
func loadConfigReadOnly(path string) (config.Config, error) {
	if !store.Exists(path) {
		return config.Default(), nil
	}
	return config.Load(path)
}
