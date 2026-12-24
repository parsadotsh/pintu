// Package app wires Pintu together.
package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/chats"
	"github.com/parsadotsh/pintu/internal/config"
	"github.com/parsadotsh/pintu/internal/desktop"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/human"
	"github.com/parsadotsh/pintu/internal/icon"
	"github.com/parsadotsh/pintu/internal/localauth"
	"github.com/parsadotsh/pintu/internal/localui"
	"github.com/parsadotsh/pintu/internal/mcpserver"
	"github.com/parsadotsh/pintu/internal/netx"
	"github.com/parsadotsh/pintu/internal/oauth"
	"github.com/parsadotsh/pintu/internal/permissions"
	"github.com/parsadotsh/pintu/internal/router"
	"github.com/parsadotsh/pintu/internal/secrets"
	"github.com/parsadotsh/pintu/internal/store"
	"github.com/parsadotsh/pintu/internal/tools"
	"github.com/parsadotsh/pintu/internal/totp"
	"github.com/parsadotsh/pintu/internal/update"
	"github.com/parsadotsh/pintu/internal/webapp"
)

// Options come from the command line.
type Options struct {
	DataDir  string
	Mode     string // overrides config when set
	Headless bool
	Secrets  string // "keychain" (default) or "file"
	Verbose  bool
	Version  string
	// DroppedEnv names the coding-agent variables removed at startup
	// (DropAgentEnv), for the log.
	DroppedEnv []string
}

// SecretStore returns the secret backend for opts, namespaced so that a
// development instance (custom data dir) never touches the real one's items.
func SecretStore(opts Options) (secrets.Store, error) {
	if opts.Secrets == "file" {
		return secrets.File(filepath.Join(opts.DataDir, "secrets.json"))
	}
	if opts.Secrets != "" && opts.Secrets != "keychain" {
		return nil, fmt.Errorf("--secrets must be keychain or file, not %q", opts.Secrets)
	}
	service := keychainService(opts.DataDir)
	if abs, _ := filepath.Abs(opts.DataDir); abs != DefaultDataDir() {
		h := sha256.Sum256([]byte(abs))
		service += " (" + hex.EncodeToString(h[:4]) + ")"
	}
	return secrets.Keychain(service), nil
}

// App is a running Pintu.
type App struct {
	opts    Options
	cfgMu   sync.Mutex
	cfg     config.Config
	logger  *slog.Logger
	secrets secrets.Store
	stop    context.CancelFunc // stops serving

	db      *store.DB
	folders *permissions.Manager // macOS's protected folders
	gate    *gate.Gate
	chats   *chats.Registry
	audit   *audit.Log
	web     *webapp.App
	oauth   *oauth.Server
	mcp     *mcpserver.Server
	conn    *connector
	tools   *tools.Tools
	totp    *totp.Authenticator
	network *netx.Switch
	servers *router.Router // the owner's MCP servers
	updates *update.Manager
	// permissionsForgotten: this is a new version, and macOS has to be asked
	// for everything again.
	permissionsForgotten bool

	shell       *desktop.App // nil when headless
	trayMu      sync.Mutex
	lastPending map[string]bool

	setupMu   sync.Mutex
	setupDone bool
}

type network interface {
	Status() netx.Status
	Watch(netx.Watcher)
	Run(context.Context, http.Handler) error
	Logout(context.Context) error
}

// Run starts Pintu and blocks until ctx is cancelled or the user
// quits from the tray.
func Run(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	headless := opts.Headless || !desktopAvailable()
	unlock, err := lockDataDir(opts.DataDir)
	if err != nil {
		if errors.Is(err, errRunning) && !headless {
			// Opened again: the one that's running shows its window.
			desktop.HandOff(instanceID(opts.DataDir))
		}
		return err
	}
	defer unlock()
	a, err := build(opts)
	if err != nil {
		return err
	}
	defer a.db.Close()
	a.stop = cancel
	appForHarness = a
	a.updates = a.newUpdater(!headless)
	if a.permissionsForgotten {
		a.updates.PermissionsForgotten()
	}
	if err := a.servers.Start(); err != nil {
		a.logger.Error("starting MCP servers", "err", err)
	}
	defer a.servers.Close()

	errc := make(chan error, 1)
	go func() { errc <- a.network.Run(ctx, a.router()) }()
	go a.sweep(ctx)

	if headless {
		// No desktop (a server, or --headless): the page is served on
		// loopback and opened with a one-time link.
		setup, err := localui.Start(a.uiDeps())
		if err != nil {
			return err
		}
		defer setup.Close()
		if m := desktop.Missing(); m != "" && !opts.Headless && runtime.GOOS == "linux" {
			fmt.Printf("\nPintu's window needs %s, which isn't installed.\n", m)
			how := ""
			if cmd := packages(); cmd != nil {
				how = " Install it with: " + strings.Join(cmd, " ")
			}
			go desktop.Complain("Its window needs " + m + "." + how)
		}
		fmt.Printf("\nPintu %s is running (%s mode).\nOpen Pintu (this computer only): %s\n\n", opts.Version, a.cfg.Mode, setup.LaunchURL())
		select {
		case <-ctx.Done():
		case err := <-errc:
			return err
		}
		return nil
	}

	defer func() { shellForHarness = nil }()
	appIcon := icon.AppPNG
	if runtime.GOOS == "darwin" {
		appIcon = icon.MacPNG
	}
	a.shell = desktop.New(desktop.Options{
		Handler: localui.Embedded(a.uiDeps(), &localui.Desktop{
			OpenURL:   func(u string) error { return a.shell.OpenURL(u) },
			Copy:      func(t string) error { return a.shell.Copy(t) },
			ShowMain:  func(view string) { a.shell.ShowMain(view) },
			HidePanel: func() { a.shell.HidePanel() },
			PanelSize: func(h int) { a.shell.SetPanelHeight(h) },
			Quit:      func() { a.shell.Quit() },
			Autostart: func() (bool, error) { return a.shell.Autostart() },
			SetAutostart: func(on bool) error {
				a.markAutostartChosen()
				return a.shell.SetAutostart(on)
			},
			Pulse: func() bool {
				a.cfgMu.Lock()
				defer a.cfgMu.Unlock()
				return a.cfg.TrayPulse
			},
			SetPulse: func(on bool) error {
				if err := a.saveConfig(func(c *config.Config) { c.TrayPulse = on }); err != nil {
					return err
				}
				a.updateTray()
				return nil
			},
			OS: runtime.GOOS,
		}),
		AppIcon:     appIcon(512),
		TrayIcon:    trayIcon,
		PillDoor:    icon.PillDoorPNG(64),
		Logger:      a.logger,
		ShowMain:    a.needsSetup(),
		ConfirmQuit: a.confirmQuit,
		OnQuit:      cancel,
		OnLock:      a.lockFromNotification,
		InstanceID:  instanceID(opts.DataDir),
		AutostartID: a.autostartID(),
		Quiet:       harnessQuiet,
		BeforeShow:  harnessBeforeShow,
	})
	shellForHarness = a.shell
	a.updates.Attach(a.shell.Updater())
	go a.updates.Run(ctx)
	go func() {
		select {
		case <-ctx.Done():
		case err := <-errc:
			if err != nil {
				a.logger.Error("network stopped", "err", err)
			}
		}
		// Asked to stop (a signal, a reset) or unable to go on: no question.
		a.shell.QuitNow()
	}()
	a.updateTray()
	go a.tickTray(ctx)
	a.folders.OnSettled = a.shell.BringBack
	// A privacy prompt on the Mac (a command looking into a protected
	// folder): stop what's waiting on it and tell Claude, instead of
	// hanging until the command times out. Not while setup is asking for
	// the folders on purpose.
	go permissions.Watch(ctx, a.logger, func(p permissions.Prompt) {
		if !a.folders.Walking() {
			a.mcp.Prompted(p)
		}
	})
	return a.shell.Run()
}

// tickTray keeps the time left on the menu-bar pill current, to the second
// like the panel (the pill only changes when its text does).
func (a *App) tickTray(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// Under trayMu, in order with updateTray: a tick can't put the
			// pill back after a lock.
			a.trayMu.Lock()
			unlocks := a.gate.Sessions()
			a.shell.SetUnlocked(len(unlocks) > 0, a.pill(unlocks))
			a.trayMu.Unlock()
		}
	}
}

// pill is what the menu bar shows while unlocked: the time until Pintu
// locks itself (when the last unlock would end, if nothing happens) and
// whether it pulses.
func (a *App) pill(unlocks []gate.Session) desktop.Pill {
	var end time.Time
	for _, s := range unlocks {
		if s.IdleExpiresAt.After(end) {
			end = s.IdleExpiresAt
		}
	}
	a.cfgMu.Lock()
	pulse := a.cfg.TrayPulse
	a.cfgMu.Unlock()
	return desktop.Pill{Left: timeLeft(time.Until(end)), Pulse: pulse}
}

// timeLeft is a duration for the menu bar, rounded the way Pintu's panel
// and window round it (short() in ui.js), so they always agree: "<1m",
// "4m", "1h".
func timeLeft(d time.Duration) string {
	s := d.Seconds()
	switch {
	case s <= 0:
		return ""
	case s < 59.5:
		return "<1m"
	}
	m := math.Round(s / 60)
	switch {
	case m < 60:
		return fmt.Sprintf("%.0fm", m)
	case m < 2880:
		return fmt.Sprintf("%.0fh", math.Round(m/60))
	}
	return fmt.Sprintf("%.0fd", math.Round(m/1440))
}

// instanceSuffix tells development instances (another data folder) apart
// from the real one.
func (a *App) instanceSuffix() string { return instanceSuffix(a.opts.DataDir) }

// instanceID is how a second Pintu finds the running one. On Linux it is part
// of a D-Bus name, where no part may start with a digit.
func instanceID(dataDir string) string {
	if s := instanceSuffix(dataDir); s != "" {
		return BundleID + ".data-" + s[1:]
	}
	return BundleID
}

func instanceSuffix(dataDir string) string {
	if abs, _ := filepath.Abs(dataDir); abs != DefaultDataDir() {
		h := sha256.Sum256([]byte(abs))
		return "." + hex.EncodeToString(h[:4])
	}
	return ""
}

// autostartID is the login-item identifier, only for the real instance.
func (a *App) autostartID() string {
	if a.instanceSuffix() != "" || harnessNetwork != nil {
		return ""
	}
	return "computer.pintu.app"
}

// confirmQuit asks before quitting while Claude is using the computer:
// with Pintu closed, Claude can't reach it.
func (a *App) confirmQuit() (title, message, ok string) {
	if harnessConfirmQuit {
		return "Quit Pintu?", "A test.", "Quit"
	}
	unlocks := a.gate.Sessions()
	if len(unlocks) == 0 {
		return "", "", ""
	}
	computer := map[string]string{"darwin": "this Mac", "windows": "this PC"}[runtime.GOOS]
	if computer == "" {
		computer = "this computer"
	}
	if len(unlocks) == 1 {
		c := unlocks[0].App.Name
		return "Quit Pintu?", fmt.Sprintf("Pintu is unlocked for %s. Until you reopen Pintu, %s won't be able to reach %s.", c, c, computer), "Quit"
	}
	return "Quit Pintu?", fmt.Sprintf("Pintu is unlocked for %d apps. Until you reopen Pintu, they won't be able to reach %s.", len(unlocks), computer), "Quit"
}

// uiDeps are what Pintu's own page works with.
func (a *App) uiDeps() localui.Deps {
	return localui.Deps{
		Gate: a.gate, Audit: a.audit, App: a.web, TOTP: a.totp, Connector: a.conn,
		Network: a.network.Status, Owner: a.askOwner,
		ApproveLocal: a.approveLocal, Deny: func(id string) (localui.Result, error) { return a.deny(id, "Pintu") },
		OAuth:             a.oauth,
		TouchID:           touchIDStatus,
		SetUpLocal:        localauth.SetUp,
		SetupDone:         func() bool { return !a.needsSetup() },
		Reset:             a.reset,
		ConnectorLastSeen: a.mcp.LastSeen, Logger: a.logger, Version: a.opts.Version, Mode: a.cfg.Mode,
		DataDir: a.opts.DataDir, ApprovalPage: a.cfg.ApprovalPage,
		SetIdlePresets: a.setIdlePresets,
		Folders:        a.folders,
		OpenSettings:   openSettings,
		OnChanged:      a.updateTray,
		Apps:           a.apps,
		Chats:          a.chats,
		Updates:        a.updates,
		Router:         a.servers, ToolsListedAt: a.mcp.ToolsListedAt,
		NetworkControl: &localui.NetworkControl{SetRoute: a.setRoute, SetProxyPort: a.setProxyPort,
			VerifyURL: a.verifyURL, CheckNow: a.checkNow, SetCloudflare: a.setCloudflare, TunnelLog: a.tunnelLog,
			Cloudflared: func() bool { _, err := cloudflaredPath(); return err == nil }},
	}
}

// apps are the connected apps that can be unlocked: one per OAuth
// connection, or the connector itself when it doesn't sign in (then every
// client shares one lock).
func (a *App) apps() []gate.App {
	if a.conn == nil || a.conn.Mode() != mcpserver.ModeOAuth {
		return []gate.App{{ID: "connector", Name: "Claude"}}
	}
	// One per app: re-adding the connector in Claude leaves the earlier
	// connection behind (until it's replaced, disconnected or expires), and
	// the live one is the one used last. Named without the domain
	// ("Claude"), unless two apps of that name come from different domains.
	latest := map[string]oauth.GrantInfo{}
	var order []string
	for _, g := range a.oauth.Grants() { // newest first
		cur, ok := latest[g.Client]
		if !ok {
			order = append(order, g.Client)
		}
		if !ok || g.LastUsedAt.After(cur.LastUsedAt) {
			latest[g.Client] = g
		}
	}
	names := map[string]int{}
	for _, c := range order {
		names[latest[c].Name]++
	}
	var out []gate.App
	for _, c := range order {
		g := latest[c]
		name := g.Name
		if names[name] > 1 {
			name = g.Client
		}
		out = append(out, gate.App{ID: g.ID, Name: name})
	}
	return out
}

func build(opts Options) (*App, error) {
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return nil, err
	}
	logger := newLogger(opts)
	cfg, err := config.Load(filepath.Join(opts.DataDir, "config.json"))
	if err != nil {
		return nil, err
	}
	if opts.Mode != "" {
		cfg.Mode = opts.Mode
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
	}

	sec, err := SecretStore(opts)
	if err != nil {
		return nil, err
	}
	dbPath := dbPath(opts.DataDir)
	keys, err := loadKeys(sec, store.Exists(dbPath))
	if err != nil {
		return nil, err
	}
	db, err := store.Open(dbPath, keys)
	if errors.Is(err, store.ErrWrongKey) {
		return nil, fmt.Errorf("%w (%s). If you moved or restored the data folder, restore the matching keychain items too", err, sec.Describe())
	}
	if err != nil {
		return nil, err
	}

	a := &App{opts: opts, cfg: cfg, logger: logger, secrets: sec, db: db}
	a.audit = audit.New(db, logger, 50_000)

	restored, err := store.List[gate.SessionRecord](db, store.KindSession)
	if err != nil {
		db.Close()
		return nil, err
	}
	gcfg := gate.DefaultConfig()
	gcfg.IdlePresets = [2]time.Duration{cfg.IdlePresets[0].D(), cfg.IdlePresets[1].D()}
	gcfg.MaxLifetime = cfg.MaxSessionLifetime.D()
	var recs []gate.SessionRecord
	for _, r := range restored {
		recs = append(recs, r)
	}
	a.gate = gate.New(gcfg, nil, persister{db}, recs)
	a.gate.OnEvent = a.onGateEvent
	savedChats, err := store.List[chats.Chat](db, store.KindChat)
	if err != nil {
		db.Close()
		return nil, err
	}
	var chatList []chats.Chat
	for _, c := range savedChats {
		chatList = append(chatList, c)
	}
	a.chats = chats.New(nil, chatPersister{db}, chatList)

	appSecret, err := setting(db, "app_path_secret", randomSecret)
	if err != nil {
		db.Close()
		return nil, err
	}
	a.web = webapp.New(webapp.Options{Gate: a.gate, Audit: a.audit, DB: db, Logger: logger, PathSecret: appSecret,
		TailnetOnly: cfg.ApprovalPage == config.ApprovalTailnet, TouchID: touchIDAvailable,
		ComputerName: computerName(), ToolServers: func() []string {
			if a.servers == nil {
				return nil
			}
			return a.servers.Names()
		}, Apps: func() []gate.App { return a.apps() }, Chats: a.chats})
	a.web.OnEnrolled(a.updateTray)

	a.network = netx.NewSwitch(a.makeNetwork(cfg))
	a.network.Watch(a.onNetwork)

	if a.conn, err = loadConnector(db, sec, func() string { return a.network.Status().Origin }); err != nil {
		db.Close()
		return nil, err
	}
	a.totp = totp.NewAuthenticator(db, harnessNow)
	a.noteVersion() // before anything looks into a protected folder
	a.folders = permissions.New(router.Home(), folderStore{db})

	tcfg := tools.DefaultConfig()
	if len(cfg.Commands.Shell) > 0 {
		tcfg.Shell = cfg.Commands.Shell
	}
	tcfg.DefaultTimeout = cfg.Commands.DefaultTimeout.D()
	tcfg.MaxTimeout = cfg.Commands.MaxTimeout.D()
	tcfg.InlineHead = cfg.Commands.InlineHeadBytes
	tcfg.InlineTail = cfg.Commands.InlineTailBytes
	tcfg.OutputRetention = cfg.Commands.OutputRetention.D()
	tcfg.MaxSavedBytes = cfg.Commands.MaxSavedOutputBytes
	tcfg.OutputDir = filepath.Join(opts.DataDir, "command-output")
	tcfg.MaxReadBytes = cfg.Files.MaxReadBytes
	tcfg.MaxWriteBytes = cfg.Files.MaxWriteBytes

	a.oauth, err = oauth.New(oauth.Options{
		DB: db, Audit: a.audit, Logger: logger,
		Origin: func() string { return a.network.Status().Origin }, Resource: a.conn.URL,
		Enabled:  func() bool { return a.conn.Mode() == mcpserver.ModeOAuth },
		Passkeys: a.web, TouchID: touchIDAvailable, OnChange: a.updateTray, ComputerName: computerName(),
		AccessTTL: cfg.OAuth.AccessTokenTTL.D(), RefreshIdle: cfg.OAuth.RefreshIdleTimeout.D(), RefreshMax: cfg.OAuth.RefreshMaxLifetime.D(),
	})
	if err != nil {
		db.Close()
		return nil, err
	}

	allow, _ := cfg.AllowedPrefixes()
	a.tools = tools.New(tcfg)
	a.pruneOutputs() // remove leftovers from sessions that ended while we were not running
	// The owner's own MCP servers: their tools are offered through Pintu,
	// behind the same session approval.
	a.servers = router.New(router.Options{DB: db, Logger: logger, Version: opts.Version, OnChange: func() {
		if a.mcp != nil {
			a.mcp.SyncRouted()
		}
	}})
	a.mcp = mcpserver.New(mcpserver.Options{
		Gate: a.gate, Tools: a.tools, Audit: a.audit, TOTP: a.totp, Logger: logger,
		Credentials: a.conn.Credentials, OAuth: oauthVerifier{a.oauth}, Allowlist: allow, Approvers: a.approvers,
		RequestURL: a.web.RequestURL, Version: opts.Version, Router: a.servers, Servers: a.servers, RequestLimit: a.requestLimit,
		PhoneLink: func() (mcpserver.PhonePage, error) {
			link, exp, err := a.web.MintHomeLink()
			return mcpserver.PhonePage{URL: link, Expires: exp, TailnetOnly: cfg.ApprovalPage == config.ApprovalTailnet}, err
		},
		Origin: func() string { return a.network.Status().Origin },
		Chats:  a.chats,
		OnResumed: func(app gate.App, sess gate.Session, idle time.Duration, action string, chat chats.Chat) {
			if a.shell != nil {
				a.shell.NotifyResumed(sess.ID, app.Name+" resumed", chat.Title, fmt.Sprintf("After %s idle: %s", human.Duration(idle), action))
			}
		},
	})

	logger.Info("Pintu started", "version", opts.Version, "mode", cfg.Mode, "data", opts.DataDir,
		"secrets", sec.Describe(), "restored_sessions", len(recs))
	if len(opts.DroppedEnv) > 0 {
		logger.Info("dropped coding-agent environment variables (Pintu runs as if opened from the Dock)", "names", opts.DroppedEnv)
	}
	return a, nil
}

// loadKeys returns the database keys. If the database exists but its key
// doesn't, it refuses to continue rather than silently starting over.
func loadKeys(sec secrets.Store, dbExists bool) (store.Keys, error) {
	get := func(name string) ([]byte, error) {
		v, err := sec.Get(name)
		if errors.Is(err, secrets.ErrNotFound) {
			if dbExists {
				return nil, fmt.Errorf("the database exists but its key %q is missing from %s; refusing to create a new one", name, sec.Describe())
			}
			k := store.NewKey()
			if err := sec.Set(name, base64.StdEncoding.EncodeToString(k)); err != nil {
				return nil, err
			}
			return k, nil
		}
		if err != nil {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(v)
	}
	master, err := get(secrets.MasterKey)
	if err != nil {
		return store.Keys{}, err
	}
	ts, err := get(secrets.TailscaleStateKey)
	if err != nil {
		return store.Keys{}, err
	}
	return store.Keys{Master: master, TailscaleState: ts}, nil
}

func (a *App) router() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(mcpserver.PathPrefix, a.mcp)
	mux.Handle(webapp.PathPrefix, a.web)
	mux.Handle(webapp.RequestPrefix, a.web)
	mux.Handle(webapp.HomePrefix, a.web)
	mux.Handle(webapp.AssetPrefix, a.web)
	for _, p := range oauth.Paths {
		mux.Handle(p, a.oauth)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	return mux
}

func (a *App) onNetwork(st netx.Status) {
	a.logger.Info("network", "phase", st.Phase, "origin", st.Origin, "checks", fmt.Sprintf("%+v", st.Checks), "detail", st.Detail, "login_url", st.LoginURL)
	if st.Origin != "" {
		if err := a.web.SetOrigin(st.Origin); err != nil {
			a.logger.Error("approval page origin", "err", err)
		}
	}
	if st.Phase == netx.PhaseReady {
		a.noteOrigin(st.Origin)
	}
	if a.opts.Headless && st.LoginURL != "" {
		fmt.Printf("\nSign in to Tailscale to put Pintu online:\n  %s\n\n", st.LoginURL)
	}
	a.updateTray()
}

func (a *App) onGateEvent(ev gate.Event) {
	switch ev.Kind {
	case gate.EventSessionStarted:
		// The first unlock is when asking to show notifications makes sense
		// ("Claude resumed after 8 minutes", with Lock now).
		if a.shell != nil {
			a.shell.AskToNotify()
		}
	case gate.EventRequestUpdated:
		if ev.Request.State == gate.StateExpired {
			a.audit.Record(audit.Entry{Event: audit.EventSessionDenied, Outcome: audit.OutcomeDenied, RequestID: ev.Request.ID,
				Summary: fmt.Sprintf("Request %s expired without being used", ev.Request.Code)})
		}
	case gate.EventSessionEnded:
		if a.tools != nil {
			if n, err := a.tools.DeleteOutputs(ev.Session.ID); err != nil {
				a.logger.Warn("deleting saved command output", "session", ev.Session.ID, "err", err)
			} else if n > 0 {
				a.logger.Info("deleted saved command output", "session", ev.Session.ID, "files", n)
			}
		}
		switch ev.EndReason {
		case gate.EndedIdle, gate.EndedLifetime, gate.EndedOnRestore:
			a.audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: ev.Session.ID,
				Summary: lockedSummary(ev.Session.App.Name, ev.EndReason)})
		}
	}
	go a.updateTray()
}

func (a *App) sweep(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for i := 1; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.gate.Sweep()
			a.oauth.Sweep()
			if i%20 == 0 { // every 5 minutes
				a.pruneOutputs()
			}
		}
	}
}

// pruneOutputs deletes saved command output that is past its retention
// period or belongs to a session that no longer exists.
func (a *App) pruneOutputs() {
	active := map[string]bool{}
	for _, s := range a.gate.Sessions() {
		active[s.ID] = true
	}
	n, err := a.tools.PruneOutputs(func(tag string) bool { return active[tag] }, time.Now())
	if err != nil {
		a.logger.Warn("pruning saved command output", "err", err)
	}
	if n > 0 {
		a.logger.Info("pruned saved command output", "files", n)
	}
}

// ---- approvals from this computer ----

// harnessQuiet and harnessBeforeShow keep a test app invisible (harness
// builds only).
var (
	harnessQuiet       bool
	harnessConfirmQuit bool
	harnessUpdates     bool // updates come from a test server
	harnessBeforeShow  func()
)

// shellForHarness and appForHarness let the test harness drive Pintu.
var (
	shellForHarness *desktop.App
	appForHarness   *App
)

// harnessProbeClient lets test builds check a public URL without DNS or
// certificates (see harness.go).
var harnessProbeClient func(*netx.Proxy) *http.Client

// Test builds: a clock that can be moved forward (authenticator codes), and
// a shorter retry for address checks (see harness.go).
var (
	harnessNow        func() time.Time
	harnessProbeRetry time.Duration
)

// harnessCloudflared replaces the cloudflared binary in test builds.
var harnessCloudflared string

// harnessNetwork replaces the network in test builds (see harness.go). It
// is always nil in normal builds.
var harnessNetwork func(config.Config, *slog.Logger) network

// ownerCheck asks the OS to confirm the owner is present (Touch ID). A
// variable so tests can replace it.
var ownerCheck = func(ctx context.Context, reason string) error {
	if !touchIDAvailable() {
		return localauth.ErrUnavailable
	}
	return localauth.Authenticate(ctx, reason)
}

var touchIDStatus = localauth.Available

func touchIDAvailable() bool {
	ok, _ := touchIDStatus()
	return ok
}

func (a *App) approvers() mcpserver.Approvers {
	keys, _ := a.web.Passkeys()
	return mcpserver.Approvers{Passkeys: len(keys), TouchID: touchIDAvailable(), HomeScreen: a.web.HomeScreens() > 0}
}

// approveLocal asks for Touch ID and approves a session request (req_…) or
// a connection request (auth_…). If another method (phone, passkey,
// authenticator code) decides while the prompt is open, the prompt is
// dismissed and the result says who won.
func (a *App) approveLocal(ctx context.Context, id string, idle time.Duration) (localui.Result, error) {
	var current func() (localui.Result, bool) // reports the request and whether it is still pending
	var reason string
	var approve func() (localui.Result, error)
	if strings.HasPrefix(id, "auth_") {
		current = func() (localui.Result, bool) {
			r, ok := a.oauth.Authorization(id)
			return localui.Result{Code: r.Code, Outcome: r.Outcome()}, ok && r.Status == oauth.StatusPending
		}
		r, _ := a.oauth.Authorization(id)
		name := r.ClientLabel
		if name == "" {
			name = r.ClientName
		}
		if name == "" {
			name = "an app"
		}
		reason = fmt.Sprintf("connect %s to Pintu (code %s)", name, r.Code)
		approve = func() (localui.Result, error) {
			r, err := a.oauth.Approve(id, oauth.ViaLocal)
			if err != nil {
				return localui.Result{Code: r.Code, Outcome: r.Outcome()}, localui.ErrDecided
			}
			return localui.Result{Code: r.Code, Outcome: r.Outcome()}, nil
		}
	} else {
		current = func() (localui.Result, bool) {
			r, ok := a.gate.Request(id)
			return localui.Result{Code: r.Code, Outcome: r.Outcome()}, ok && r.State == gate.StatePending
		}
		r, _ := a.gate.Request(id)
		reason = fmt.Sprintf("unlock this computer for %s (code %s)", r.App.Name, r.Code)
		approve = func() (localui.Result, error) {
			r, err := a.gate.Approve(id, gate.MethodLocal, idle)
			if err != nil {
				return localui.Result{Code: r.Code, Outcome: r.Outcome()}, localui.ErrDecided
			}
			a.audit.Record(audit.Entry{Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: id, Source: "this computer",
				Summary: fmt.Sprintf("Request %s approved with %s", r.Code, localauth.Name)})
			return localui.Result{Code: r.Code, Outcome: r.Outcome()}, nil
		}
	}

	res, pending := current()
	if res.Code == "" {
		return res, errors.New("this request no longer exists")
	}
	if !pending {
		return res, localui.ErrDecided
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, pending := current(); !pending {
					cancel()
					return
				}
			}
		}
	}()
	if err := a.askOwner(ctx, reason); err != nil {
		if res, pending := current(); !pending {
			return res, localui.ErrDecided // another method won; not a failure
		}
		return res, err
	}
	return approve()
}

// deny refuses a session request or a connection request.
func (a *App) deny(id, where string) (localui.Result, error) {
	defer a.updateTray()
	if strings.HasPrefix(id, "auth_") {
		r, err := a.oauth.Deny(id)
		if errors.Is(err, oauth.ErrNotPending) {
			return localui.Result{Code: r.Code, Outcome: r.Outcome()}, localui.ErrDecided
		}
		return localui.Result{Code: r.Code, Outcome: r.Outcome()}, err
	}
	r, err := a.gate.Deny(id)
	switch {
	case errors.Is(err, gate.ErrNotPending), errors.Is(err, gate.ErrRequestExpired):
		return localui.Result{Code: r.Code, Outcome: r.Outcome()}, localui.ErrDecided
	case err != nil:
		return localui.Result{}, err
	}
	a.audit.Record(audit.Entry{Event: audit.EventSessionDenied, Outcome: audit.OutcomeOK, RequestID: id, Source: where,
		Summary: fmt.Sprintf("Request %s denied from the %s", r.Code, where)})
	return localui.Result{Code: r.Code, Outcome: r.Outcome()}, nil
}

// oauthVerifier adapts the OAuth server to the MCP endpoint.
type oauthVerifier struct{ s *oauth.Server }

func (v oauthVerifier) Verify(token string) (gate.App, error) {
	g, err := v.s.VerifyAccessToken(token)
	return gate.App{ID: g.ID, Name: g.Name}, err
}

func (v oauthVerifier) Challenge(invalid bool) string { return v.s.Challenge(invalid) }

// ---- tray / setup page ----

// needsSetup reports whether first-run setup is unfinished. Setup is done
// once Pintu has been online and Claude has connected, with at least one
// way to approve sessions; that is remembered, so a later restart (still
// connecting) doesn't count as unfinished.
func (a *App) needsSetup() bool {
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	if a.setupDone {
		return false
	}
	var done bool
	if err := a.db.Get(store.KindSetting, settingSetupDone, &done); err == nil && done {
		a.setupDone = true
		return false
	}
	online := a.network.Status().Phase == netx.PhaseReady
	connected := len(a.oauth.Grants()) > 0 || !a.mcp.LastSeen().IsZero()
	keys, _ := a.web.Passkeys()
	canApprove := len(keys) > 0 || a.totp.Enrolled() || touchIDAvailable()
	if online && connected && canApprove {
		if err := a.db.Put(store.KindSetting, settingSetupDone, true); err != nil {
			a.logger.Warn("saving setup state", "err", err)
		}
		a.setupDone = true
		go a.defaultAutostart()
		return false
	}
	return true
}

const (
	settingSetupDone       = "setup_done"
	settingAutostartChosen = "autostart_chosen"
)

// defaultAutostart turns on "Open at login" when setup completes, unless
// the owner has already chosen. Pintu has to be running for Claude to
// reach this computer, so on is the right default; the switch is on the
// ready screen and in Settings.
func (a *App) defaultAutostart() {
	if a.shell == nil {
		return
	}
	var chosen bool
	if err := a.db.Get(store.KindSetting, settingAutostartChosen, &chosen); err == nil && chosen {
		return
	}
	a.markAutostartChosen()
	if err := a.shell.SetAutostart(true); err != nil {
		a.logger.Warn("turning on open at login", "err", err)
	}
}

func (a *App) markAutostartChosen() {
	if err := a.db.Put(store.KindSetting, settingAutostartChosen, true); err != nil {
		a.logger.Warn("saving autostart choice", "err", err)
	}
}

// desktopAvailable reports whether a desktop session can show windows.
func desktopAvailable() bool {
	if runtime.GOOS == "linux" {
		return (os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "") && desktop.Missing() == ""
	}
	return true
}

// trayIcon is a black template image on macOS (the system tints it): the
// door closed, or open while an app is unlocked. Elsewhere it is the app
// icon, on Linux with a dot while unlocked (the tooltip says so too).
func trayIcon(open bool) []byte {
	if runtime.GOOS == "darwin" {
		return icon.TrayPNG(44, open)
	}
	if runtime.GOOS == "linux" {
		return icon.DesktopTrayPNG(64, open)
	}
	return icon.AppPNG(64)
}

// updateTray refreshes the tray (count and tooltip) and opens the tray
// panel when a new request arrives.
func (a *App) updateTray() {
	a.trayMu.Lock()
	defer a.trayMu.Unlock()
	if a.shell == nil {
		return
	}
	ids := map[string]bool{}
	for _, r := range a.oauth.Pending() {
		ids[r.ID] = true
	}
	for _, r := range a.gate.Pending() {
		ids[r.ID] = true
	}
	arrived := false
	for id := range ids {
		if !a.lastPending[id] {
			arrived = true
		}
	}
	a.lastPending = ids

	var headline string
	unlocks := a.gate.Sessions()
	switch st := a.network.Status(); st.Phase {
	case netx.PhaseReady:
		switch {
		case a.needsSetup():
			headline = "Finish setup"
		case len(unlocks) == 1:
			headline = "Unlocked for " + unlocks[0].App.Name
		case len(unlocks) > 1:
			headline = fmt.Sprintf("Unlocked for %d apps", len(unlocks))
		default:
			headline = "Locked"
		}
	case netx.PhaseNeedsLogin:
		headline = "Sign in to Tailscale"
	case netx.PhaseNeedsApproval:
		headline = "Waiting for Tailscale approval"
	case netx.PhaseNeedsFunnel:
		headline = "Turn on Funnel"
	case netx.PhaseCertificate:
		headline = "Getting a certificate…"
	case netx.PhaseError:
		headline = "Offline"
	default:
		headline = "Connecting…"
	}
	a.shell.SetUnlocked(len(unlocks) > 0, a.pill(unlocks))
	a.shell.SetPending(len(ids), headline)
	if arrived {
		a.shell.RequestArrived()
	}
}

// lockedSummary is the activity line for an unlock that ended by itself.
func lockedSummary(app string, why gate.EndReason) string {
	switch why {
	case gate.EndedIdle:
		return "Locked for " + app + " after being idle"
	case gate.EndedLifetime:
		return "Locked for " + app + ": it reached the maximum unlock time"
	case gate.EndedOnRestore:
		return "Locked for " + app + " while Pintu wasn't running"
	}
	return "Locked for " + app
}

// askOwner asks for Touch ID. The menu-bar panel stays up meanwhile (the
// system's Touch ID dialog takes the focus, which would otherwise hide it
// mid-unlock), so it can show the outcome.
func (a *App) askOwner(ctx context.Context, reason string) error {
	if a.shell != nil {
		a.shell.HoldPanel(true)
		defer a.shell.HoldPanel(false)
	}
	return ownerCheck(ctx, reason)
}

// lockFromNotification is a notification's Lock now.
func (a *App) lockFromNotification(id string) {
	var name string
	for _, s := range a.gate.Sessions() {
		if s.ID == id {
			name = s.App.Name
		}
	}
	if a.gate.Revoke(id) == nil {
		a.audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: id, Source: "this computer",
			Summary: "Locked for " + name + " from a notification"})
	}
	a.updateTray()
}

// ---- helpers ----

type persister struct{ db *store.DB }

func (p persister) SaveSession(r gate.SessionRecord) error {
	return p.db.Put(store.KindSession, r.ID, r)
}
func (p persister) DeleteSession(id string) error { return p.db.Delete(store.KindSession, id) }

type chatPersister struct{ db *store.DB }

func (p chatPersister) SaveChat(c chats.Chat) error { return p.db.Put(store.KindChat, c.ID, c) }
func (p chatPersister) DeleteChat(id string) error  { return p.db.Delete(store.KindChat, id) }

func setting(db *store.DB, name string, gen func() string) (string, error) {
	var v string
	err := db.Get(store.KindSetting, name, &v)
	if errors.Is(err, store.ErrNotFound) {
		v = gen()
		err = db.Put(store.KindSetting, name, v)
	}
	return v, err
}

// randomSecret returns 256 random bits, base64url-encoded.
func randomSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func newLogger(opts Options) *slog.Logger {
	level := slog.LevelInfo
	if opts.Verbose {
		level = slog.LevelDebug
	}
	var ws []io.Writer
	logPath := logPath(opts.DataDir)
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 10<<20 {
		os.Rename(logPath, logPath+".1")
	}
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		ws = append(ws, f)
	}
	// A GUI-subsystem Windows build has no stderr. io.MultiWriter stops at
	// the first failing writer, so only include stderr when it is usable.
	if _, err := os.Stderr.Stat(); err == nil {
		ws = append(ws, os.Stderr)
	}
	return slog.New(slog.NewTextHandler(io.MultiWriter(ws...), &slog.HandlerOptions{Level: level}))
}

// folderStore keeps which protected folders macOS has asked about.
type folderStore struct{ db *store.DB }

const settingFoldersAsked = "folders_asked"

func (f folderStore) LoadAsked() (map[string]bool, error) {
	m := map[string]bool{}
	err := f.db.Get(store.KindSetting, settingFoldersAsked, &m)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return m, err
}

func (f folderStore) SaveAsked(m map[string]bool) error {
	return f.db.Put(store.KindSetting, settingFoldersAsked, m)
}

// openSettings opens a System Settings page (macOS).
func openSettings(u string) error {
	if runtime.GOOS != "darwin" || !strings.HasPrefix(u, "x-apple.systempreferences:") {
		return errors.New("not available here")
	}
	return exec.Command("/usr/bin/open", u).Run()
}
