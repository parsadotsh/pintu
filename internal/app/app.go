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
	"strings"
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
	"github.com/parsadotsh/session-gate/internal/oauth"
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
	opts    Options
	cfg     config.Config
	logger  *slog.Logger
	secrets secrets.Store
	stop    context.CancelFunc // stops serving

	db      *store.DB
	gate    *gate.Gate
	audit   *audit.Log
	web     *webapp.App
	oauth   *oauth.Server
	mcp     *mcpserver.Server
	conn    *connector
	tools   *tools.Tools
	totp    *totp.Authenticator
	setup   *localui.Server
	network network

	trayUpdates chan tray.Model
	trayMu      sync.Mutex

	setupMu   sync.Mutex
	setupDone bool
}

type network interface {
	Status() netx.Status
	Watch(netx.Watcher)
	Run(context.Context, http.Handler) error
	Logout(context.Context) error
}

// Run starts Sesame and blocks until ctx is cancelled or the user
// quits from the tray.
func Run(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	unlock, err := lockDataDir(opts.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	a, err := build(opts)
	if err != nil {
		return err
	}
	defer a.db.Close()
	a.stop = cancel

	errc := make(chan error, 1)
	go func() { errc <- a.network.Run(ctx, a.router()) }()
	go a.sweep(ctx)

	firstRun := a.needsSetup()
	if opts.Headless || !tray.Available {
		fmt.Printf("\nSesame %s is running (%s mode).\nOpen Sesame (this computer only): %s\n\n", opts.Version, a.cfg.Mode, a.setup.LaunchURL())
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

	a := &App{opts: opts, cfg: cfg, logger: logger, secrets: sec, db: db, trayUpdates: make(chan tray.Model, 8)}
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

	appSecret, err := setting(db, "app_path_secret", randomSecret)
	if err != nil {
		db.Close()
		return nil, err
	}
	a.web = webapp.New(webapp.Options{Gate: a.gate, Audit: a.audit, DB: db, Logger: logger, PathSecret: appSecret,
		TailnetOnly: cfg.ApprovalPage == config.ApprovalTailnet, TouchID: touchIDAvailable,
		ComputerName: computerName()})
	a.web.OnEnrolled(a.updateTray)

	switch {
	case harnessNetwork != nil: // test builds only (go build -tags harness)
		a.network = harnessNetwork(cfg, logger)
	case cfg.Mode == config.ModeLocal:
		a.network = &netx.Local{Addr: cfg.LocalAddr, Logger: logger}
	default:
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
	a.mcp = mcpserver.New(mcpserver.Options{
		Gate: a.gate, Tools: a.tools, Audit: a.audit, TOTP: a.totp, Logger: logger,
		Credentials: a.conn.Credentials, OAuth: oauthVerifier{a.oauth}, Allowlist: allow, Approvers: a.approvers,
		RequestURL: a.web.RequestURL, Version: opts.Version,
	})

	a.setup, err = localui.Start(localui.Deps{
		Gate: a.gate, Audit: a.audit, App: a.web, TOTP: a.totp, Connector: a.conn,
		Network: a.network.Status, Owner: func(ctx context.Context, reason string) error { return ownerCheck(ctx, reason) },
		ApproveLocal: a.approveLocal, Deny: func(id string) (localui.Result, error) { return a.deny(id, "setup page") },
		OAuth:             a.oauth,
		TouchID:           touchIDStatus,
		SetupDone:         func() bool { return !a.needsSetup() },
		Reset:             a.reset,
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
	mux.Handle(webapp.RequestPrefix, a.web)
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
	if a.opts.Headless && st.LoginURL != "" {
		fmt.Printf("\nSign in to Tailscale to put Sesame online:\n  %s\n\n", st.LoginURL)
	}
	a.updateTray()
}

func (a *App) onGateEvent(ev gate.Event) {
	switch ev.Kind {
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
	return mcpserver.Approvers{Passkeys: len(keys), TouchID: touchIDAvailable()}
}

// approveLocal asks for Touch ID and approves a session request (req_…) or
// a connection request (auth_…). If another method (phone, passkey,
// authenticator code) decides while the prompt is open, the prompt is
// dismissed and the result says who won.
func (a *App) approveLocal(ctx context.Context, id string) (localui.Result, error) {
	var current func() (localui.Result, bool) // reports the request and whether it is still pending
	var reason string
	var approve func() (localui.Result, error)
	if strings.HasPrefix(id, "auth_") {
		current = func() (localui.Result, bool) {
			r, ok := a.oauth.Authorization(id)
			return localui.Result{Code: r.Code, Outcome: r.Outcome()}, ok && r.Status == oauth.StatusPending
		}
		r, _ := a.oauth.Authorization(id)
		reason = fmt.Sprintf("connect Claude to Session Gate (request %s)", r.Code)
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
		reason = "approve Claude session " + r.Code
		approve = func() (localui.Result, error) {
			r, err := a.gate.Approve(id, gate.MethodLocal)
			if err != nil {
				return localui.Result{Code: r.Code, Outcome: r.Outcome()}, localui.ErrDecided
			}
			a.audit.Record(audit.Entry{Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: id, Source: "this computer",
				Summary: fmt.Sprintf("Request %s approved with Touch ID", r.Code)})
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
	if err := ownerCheck(ctx, reason); err != nil {
		if res, pending := current(); !pending {
			return res, localui.ErrDecided // another method won; not a failure
		}
		return res, err
	}
	return approve()
}

func (a *App) approveFromTray(id string) {
	if _, err := a.approveLocal(context.Background(), id); err != nil {
		a.logger.Info("tray approval", "request", id, "result", err)
	}
	a.updateTray()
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

func (v oauthVerifier) Verify(token string) (string, error) {
	g, err := v.s.VerifyAccessToken(token)
	return g.Client, err
}

func (v oauthVerifier) Challenge(invalid bool) string { return v.s.Challenge(invalid) }

// ---- tray / setup page ----

func (a *App) openSetup() {
	if err := browser.Open(a.setup.LaunchURL()); err != nil {
		a.logger.Error("opening the setup page", "err", err)
	}
}

// needsSetup reports whether first-run setup is unfinished. Setup is done
// once Sesame has been online and Claude has connected, with at least one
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
		return false
	}
	return true
}

const settingSetupDone = "setup_done"

func (a *App) updateTray() {
	a.trayMu.Lock()
	defer a.trayMu.Unlock()
	st := a.network.Status()
	m := tray.Model{Sessions: len(a.gate.Sessions()), TouchID: touchIDAvailable(), Setup: a.needsSetup()}
	for _, r := range a.oauth.Pending() {
		m.Pending = append(m.Pending, tray.Item{ID: r.ID, Title: fmt.Sprintf("Connect Claude (%s)", r.Code)})
	}
	for _, r := range a.gate.Pending() {
		reason := []rune(r.Reason)
		if len(reason) == 0 {
			reason = []rune("no reason given")
		}
		if len(reason) > 40 {
			reason = append(reason[:39], '…')
		}
		m.Pending = append(m.Pending, tray.Item{ID: r.ID, Title: fmt.Sprintf("Session %s: %s", r.Code, string(reason))})
	}
	switch st.Phase {
	case netx.PhaseReady:
		m.Headline = "Ready"
		if m.Setup {
			m.Headline = "Finish setting up"
		}
	case netx.PhaseNeedsLogin:
		m.Headline = "Sign in to Tailscale"
		m.LoginURL = st.LoginURL
	case netx.PhaseNeedsApproval:
		m.Headline = "Waiting for Tailscale approval"
	case netx.PhaseNeedsFunnel:
		m.Headline = "Turn on Funnel to go online"
	case netx.PhaseCertificate:
		m.Headline = "Getting a certificate…"
	case netx.PhaseError:
		m.Headline = "Offline"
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
