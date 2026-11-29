// Package app wires Session Gate together.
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
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/browser"
	"github.com/parsadotsh/session-gate/internal/config"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/localauth"
	"github.com/parsadotsh/session-gate/internal/localui"
	"github.com/parsadotsh/session-gate/internal/mcpserver"
	"github.com/parsadotsh/session-gate/internal/netx"
	"github.com/parsadotsh/session-gate/internal/push"
	"github.com/parsadotsh/session-gate/internal/secrets"
	"github.com/parsadotsh/session-gate/internal/store"
	"github.com/parsadotsh/session-gate/internal/tools"
	"github.com/parsadotsh/session-gate/internal/totp"
	"github.com/parsadotsh/session-gate/internal/tray"
	"github.com/parsadotsh/session-gate/internal/webapp"
)

// Options come from the command line.
type Options struct {
	DataDir  string
	Mode     string // overrides config when set
	Headless bool
	Secrets  string // "keychain" (default) or "file"
	Verbose  bool
	Version  string
}

// DefaultDataDir is where Session Gate keeps its files.
func DefaultDataDir() string {
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "session-gate")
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
	service := "session-gate"
	if abs, _ := filepath.Abs(opts.DataDir); abs != DefaultDataDir() {
		h := sha256.Sum256([]byte(abs))
		service += " (" + hex.EncodeToString(h[:4]) + ")"
	}
	return secrets.Keychain(service), nil
}

// App is a running Session Gate.
type App struct {
	opts   Options
	cfg    config.Config
	logger *slog.Logger

	db      *store.DB
	gate    *gate.Gate
	audit   *audit.Log
	push    *push.Sender
	web     *webapp.App
	mcp     *mcpserver.Server
	conn    *connector
	tools   *tools.Tools
	totp    *totp.Authenticator
	setup   *localui.Server
	network interface {
		Status() netx.Status
		Watch(netx.Watcher)
		Run(context.Context, http.Handler) error
	}

	trayUpdates chan tray.Model
	trayMu      sync.Mutex
}

// Run starts Session Gate and blocks until ctx is cancelled or the user
// quits from the tray.
func Run(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a, err := build(opts)
	if err != nil {
		return err
	}
	defer a.db.Close()

	errc := make(chan error, 1)
	go func() { errc <- a.network.Run(ctx, a.router()) }()
	go a.sweep(ctx)

	firstRun := a.needsSetup()
	if opts.Headless || !tray.Available {
		fmt.Printf("\nSession Gate %s is running (%s mode).\nSetup page (this computer only): %s\n\n", opts.Version, a.cfg.Mode, a.setup.LaunchURL())
		select {
		case <-ctx.Done():
		case err := <-errc:
			return err
		}
		return nil
	}

	if firstRun {
		go func() {
			time.Sleep(500 * time.Millisecond)
			a.openSetup()
		}()
	}
	go func() {
		select {
		case <-ctx.Done():
		case err := <-errc:
			if err != nil {
				a.logger.Error("network stopped", "err", err)
			}
		}
		tray.Quit()
	}()
	a.updateTray()
	tray.Run(tray.Actions{
		OpenSetup: a.openSetup,
		OpenURL:   func(u string) { browser.Open(u) },
		Approve:   func(id string) { go a.approveFromTray(id) },
		Deny:      func(id string) { a.deny(id, "menu bar") },
		RevokeAll: func() {
			n := a.gate.RevokeAll()
			a.web.LockAll()
			a.audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, Source: "menu bar",
				Summary: fmt.Sprintf("All sessions revoked from the menu bar (%d ended)", n)})
		},
		Quit: func() { cancel(); tray.Quit() },
	}, a.trayUpdates)
	return nil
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
	dbPath := filepath.Join(opts.DataDir, "session-gate.db")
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

	a := &App{opts: opts, cfg: cfg, logger: logger, db: db, trayUpdates: make(chan tray.Model, 8)}
	a.audit = audit.New(db, logger, 50_000)

	restored, err := store.List[gate.SessionRecord](db, store.KindSession)
	if err != nil {
		db.Close()
		return nil, err
	}
	gcfg := gate.DefaultConfig()
	gcfg.IdleTimeout = cfg.IdleTimeout.D()
	gcfg.MaxLifetime = cfg.MaxSessionLifetime.D()
	var recs []gate.SessionRecord
	for _, r := range restored {
		recs = append(recs, r)
	}
	a.gate = gate.New(gcfg, nil, persister{db}, recs)
	a.gate.OnEvent = a.onGateEvent

	vapid, _, err := secrets.GetOrCreate(sec, secrets.VAPIDPrivateKey, push.NewVAPIDKey)
	if err != nil {
		db.Close()
		return nil, err
	}
	if a.push, err = push.NewSender(db, logger, vapid, "https://localhost"); err != nil {
		db.Close()
		return nil, err
	}

	appSecret, err := setting(db, "app_path_secret", randomSecret)
	if err != nil {
		db.Close()
		return nil, err
	}
	a.web = webapp.New(webapp.Options{Gate: a.gate, Audit: a.audit, DB: db, Push: a.push, Logger: logger, PathSecret: appSecret,
		TailnetOnly: cfg.ApprovalPage == config.ApprovalTailnet})
	a.web.OnChange(a.updateTray, a.updateTray)

	if cfg.Mode == config.ModeLocal {
		a.network = &netx.Local{Addr: cfg.LocalAddr, Logger: logger}
	} else {
		a.network = &netx.Funnel{Hostname: cfg.Hostname, Dir: filepath.Join(opts.DataDir, "tailscale"), DB: db,
			Logger: logger, LogUpload: cfg.TailscaleLogUpload}
	}
	a.network.Watch(a.onNetwork)

	if a.conn, err = loadConnector(db, sec, func() string { return a.network.Status().Origin }); err != nil {
		db.Close()
		return nil, err
	}
	a.totp = totp.NewAuthenticator(db, nil)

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

	allow, _ := cfg.AllowedPrefixes()
	a.tools = tools.New(tcfg)
	a.pruneOutputs() // remove leftovers from sessions that ended while we were not running
	a.mcp = mcpserver.New(mcpserver.Options{
		Gate: a.gate, Tools: a.tools, Audit: a.audit, TOTP: a.totp, Logger: logger,
		Credentials: a.conn.Credentials, Allowlist: allow, Approvers: a.approvers, Version: opts.Version,
	})

	a.setup, err = localui.Start(localui.Deps{
		Gate: a.gate, Audit: a.audit, App: a.web, Push: a.push, TOTP: a.totp, Connector: a.conn,
		Network: a.network.Status, Owner: func(ctx context.Context, reason string) error { return ownerCheck(ctx, reason) },
		ApproveLocal:      a.approveLocal,
		ConnectorLastSeen: a.mcp.LastSeen, Logger: logger, Version: opts.Version, Mode: cfg.Mode,
		DataDir: opts.DataDir, ApprovalPage: cfg.ApprovalPage,
		Sessions:  localui.SessionLimits{Idle: gcfg.IdleTimeout, Max: gcfg.MaxLifetime},
		OnChanged: a.updateTray,
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	logger.Info("Session Gate started", "version", opts.Version, "mode", cfg.Mode, "data", opts.DataDir,
		"secrets", sec.Describe(), "restored_sessions", len(recs))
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
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	return mux
}

func (a *App) onNetwork(st netx.Status) {
	a.logger.Info("network", "phase", st.Phase, "origin", st.Origin, "message", st.Message, "login_url", st.LoginURL)
	if st.Origin != "" {
		if err := a.web.SetOrigin(st.Origin); err != nil {
			a.logger.Error("approval page origin", "err", err)
		}
		a.push.SetSubscriber(st.Origin)
	}
	if a.opts.Headless && st.LoginURL != "" {
		fmt.Printf("\nSign in to Tailscale to put Session Gate online:\n  %s\n\n", st.LoginURL)
	}
	a.updateTray()
}

func (a *App) onGateEvent(ev gate.Event) {
	switch ev.Kind {
	case gate.EventRequestCreated:
		req := *ev.Request
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			res, err := a.web.NotifyRequest(ctx, req)
			if err != nil {
				a.logger.Warn("push notification", "err", err)
				return
			}
			a.logger.Info("push notification sent", "request", req.Code, "sent", res.Sent, "failed", res.Failed, "removed", res.Removed)
		}()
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
				Summary: fmt.Sprintf("Session %s %s", ev.Session.RequestCode, ev.EndReason)})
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

// ownerCheck asks the OS to confirm the owner is present (Touch ID). A
// variable so tests can replace it.
var ownerCheck = func(ctx context.Context, reason string) error {
	if !touchIDAvailable() {
		return localauth.ErrUnavailable
	}
	return localauth.Authenticate(ctx, reason)
}

var touchIDAvailable = func() bool {
	ok, _ := localauth.Available()
	return ok
}

func (a *App) approvers() mcpserver.Approvers {
	keys, _ := a.web.Passkeys()
	subs, _ := a.push.List()
	return mcpserver.Approvers{Phones: len(keys), PushDevices: len(subs), TouchID: touchIDAvailable()}
}

// approveLocal asks for Touch ID and approves request id. If another method
// (phone, authenticator code) approves while the prompt is open, the prompt
// is dismissed.
func (a *App) approveLocal(ctx context.Context, id string) (gate.Request, error) {
	req, ok := a.gate.Request(id)
	if !ok {
		return gate.Request{}, gate.ErrUnknownRequest
	}
	if req.State != gate.StatePending {
		return req, gate.ErrNotPending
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
				if r, ok := a.gate.Request(id); !ok || r.State != gate.StatePending {
					cancel()
					return
				}
			}
		}
	}()
	if err := ownerCheck(ctx, "approve Claude session "+req.Code); err != nil {
		if r, _ := a.gate.Request(id); r.State != gate.StatePending {
			return r, gate.ErrNotPending // someone else won; not a failure
		}
		return req, err
	}
	got, err := a.gate.Approve(id, gate.MethodLocal)
	if err != nil {
		return got, err
	}
	a.audit.Record(audit.Entry{Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: id, Source: "this computer",
		Summary: fmt.Sprintf("Request %s approved with Touch ID", got.Code)})
	return got, nil
}

func (a *App) approveFromTray(id string) {
	if _, err := a.approveLocal(context.Background(), id); err != nil {
		a.logger.Info("tray approval", "request", id, "result", err)
	}
	a.updateTray()
}

func (a *App) deny(id, where string) {
	r, err := a.gate.Deny(id)
	if err == nil {
		a.audit.Record(audit.Entry{Event: audit.EventSessionDenied, Outcome: audit.OutcomeOK, RequestID: id, Source: where,
			Summary: fmt.Sprintf("Request %s denied from the %s", r.Code, where)})
	}
	a.updateTray()
}

// ---- tray / setup page ----

func (a *App) openSetup() {
	if err := browser.Open(a.setup.LaunchURL()); err != nil {
		a.logger.Error("opening the setup page", "err", err)
	}
}

func (a *App) needsSetup() bool {
	keys, err := a.web.Passkeys()
	return err == nil && len(keys) == 0 && !a.totp.Enrolled()
}

func (a *App) updateTray() {
	a.trayMu.Lock()
	defer a.trayMu.Unlock()
	st := a.network.Status()
	m := tray.Model{Pending: a.gate.Pending(), Sessions: len(a.gate.Sessions()), TouchID: touchIDAvailable(), Setup: a.needsSetup()}
	switch st.Phase {
	case netx.PhaseReady:
		m.Headline = "Ready"
		if m.Setup {
			m.Headline = "Setup needed"
		}
	case netx.PhaseNeedsLogin:
		m.Headline = "Sign in to Tailscale"
		m.LoginURL = st.LoginURL
	case netx.PhaseNeedsFunnel:
		m.Headline = "Funnel not enabled (see setup page)"
	case netx.PhaseError:
		m.Headline = "Offline (see setup page)"
	default:
		m.Headline = "Connecting…"
	}
	select {
	case a.trayUpdates <- m:
	default: // tray not running (headless) or busy; the next update will catch up
	}
}

// ---- helpers ----

type persister struct{ db *store.DB }

func (p persister) SaveSession(r gate.SessionRecord) error {
	return p.db.Put(store.KindSession, r.ID, r)
}
func (p persister) DeleteSession(id string) error { return p.db.Delete(store.KindSession, id) }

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
	logPath := filepath.Join(opts.DataDir, "session-gate.log")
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
