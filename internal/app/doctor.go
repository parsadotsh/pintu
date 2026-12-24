package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	tsversion "tailscale.com/version"

	"github.com/parsadotsh/pintu/internal/config"
	"github.com/parsadotsh/pintu/internal/desktop"
	"github.com/parsadotsh/pintu/internal/localauth"
	"github.com/parsadotsh/pintu/internal/secrets"
	"github.com/parsadotsh/pintu/internal/store"
)

// Doctor prints a diagnostic report without changing anything. It returns
// the process exit code.
func Doctor(opts Options) int {
	problems := 0
	ok := func(name, detail string) { fmt.Printf("  ✓ %-20s %s\n", name, detail) }
	bad := func(name, detail string) { problems++; fmt.Printf("  ✗ %-20s %s\n", name, detail) }
	info := func(name, detail string) { fmt.Printf("  · %-20s %s\n", name, detail) }

	fmt.Printf("Pintu %s (%s/%s, %s)\n\n", opts.Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	info("data folder", opts.DataDir)

	cfgPath := filepath.Join(opts.DataDir, "config.json")
	if cfg, err := loadConfigReadOnly(cfgPath); err != nil {
		bad("config", err.Error())
	} else {
		ok("config", fmt.Sprintf("%s mode, hostname %q, approval page %s, lock after idle %s or %s, IP allowlist %v",
			cfg.Mode, cfg.Hostname, cfg.ApprovalPage, cfg.IdlePresets[0].D(), cfg.IdlePresets[1].D(), cfg.IPAllowlist.Enabled))
	}

	sec, err := SecretStore(opts)
	if err != nil {
		bad("secrets", err.Error())
		return 1
	}
	info("secrets", sec.Describe())
	info("tailscale", "version "+tsversion.Long())
	dbPath := dbPath(opts.DataDir)
	var keys store.Keys
	for _, name := range []string{secrets.MasterKey, secrets.TailscaleStateKey, secrets.ConnectorKey} {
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
		bad("database", "exists, but its keys are missing from where this system keeps passwords")
	default:
		if db, err := store.Open(dbPath, keys); err != nil {
			bad("database", err.Error())
		} else {
			n, _ := store.List[map[string]any](db, store.KindPasskey)
			s, _ := store.List[map[string]any](db, store.KindSession)
			g, _ := store.List[map[string]any](db, store.KindGrant)
			ok("database", fmt.Sprintf("opens and decrypts; %d passkey(s), %d session(s)", len(n), len(s)))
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
		ok("approving here", "with "+localauth.Name)
	} else {
		info("approving here", "off: "+why)
	}
	if desktopAvailable() {
		ok("desktop", "available (window and "+map[bool]string{true: "menu bar", false: "system tray"}[runtime.GOOS == "darwin"]+")")
	} else {
		why := "no display"
		if m := desktop.Missing(); m != "" {
			why = m + " isn't installed"
		}
		info("desktop", why+": Pintu runs headless and prints a link to its page")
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
