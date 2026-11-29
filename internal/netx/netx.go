// Package netx brings Session Gate onto the network: Tailscale Funnel for a
// stable public HTTPS address (production), or plain http://localhost for
// development.
package netx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/logtail"
	"tailscale.com/tsnet"

	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/store"
)

// Phase is the network's state.
type Phase string

const (
	PhaseStarting    Phase = "starting"
	PhaseNeedsLogin  Phase = "needs_login"
	PhaseConnecting  Phase = "connecting"
	PhaseNeedsFunnel Phase = "needs_funnel" // signed in, but Funnel/HTTPS not allowed on the tailnet
	PhaseReady       Phase = "ready"
	PhaseError       Phase = "error"
)

// Status describes the network for the tray and setup page.
type Status struct {
	Phase    Phase  `json:"phase"`
	Origin   string `json:"origin,omitempty"`    // e.g. https://session-gate.tail1234.ts.net
	LoginURL string `json:"login_url,omitempty"` // Tailscale sign-in link
	Message  string `json:"message,omitempty"`   // human-readable detail
	FixURL   string `json:"fix_url,omitempty"`   // where to fix a problem
}

// Watcher receives status changes.
type Watcher func(Status)

type tracker struct {
	mu     sync.Mutex
	st     Status
	notify Watcher
}

func (t *tracker) set(st Status) {
	t.mu.Lock()
	changed := t.st != st
	t.st = st
	t.mu.Unlock()
	if changed && t.notify != nil {
		t.notify(st)
	}
}

func (t *tracker) get() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.st
}

func newServer(h http.Handler, logger *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		// No WriteTimeout: run_command may legitimately take minutes.
		IdleTimeout: 2 * time.Minute,
		ErrorLog:    slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}
}

// ---- local (development) ----

// Local serves h on addr (e.g. "localhost:8787") over plain HTTP.
type Local struct {
	Addr   string
	Logger *slog.Logger
	t      tracker
}

// Status returns the current status.
func (l *Local) Status() Status { return l.t.get() }

// Watch sets the status callback. Call before Run.
func (l *Local) Watch(w Watcher) { l.t.notify = w }

// Run serves until ctx is done.
func (l *Local) Run(ctx context.Context, h http.Handler) error {
	ln, err := net.Listen("tcp", l.Addr)
	if err != nil {
		l.t.set(Status{Phase: PhaseError, Message: err.Error()})
		return err
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	// WebAuthn needs a host name, not an IP: always use "localhost".
	l.t.set(Status{Phase: PhaseReady, Origin: "http://localhost:" + port,
		Message: "Local development mode: reachable only from this computer."})
	srv := newServer(h, l.Logger)
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ---- Tailscale Funnel ----

// Funnel serves h publicly on https://<hostname>.<tailnet>.ts.net via
// Tailscale Funnel.
type Funnel struct {
	Hostname  string
	Dir       string // tsnet working directory (logs, TLS certificates)
	DB        *store.DB
	Logger    *slog.Logger
	LogUpload bool // send tsnet diagnostics to Tailscale

	t   tracker
	srv *tsnet.Server
}

// Status returns the current status.
func (f *Funnel) Status() Status { return f.t.get() }

// Watch sets the status callback. Call before Run.
func (f *Funnel) Watch(w Watcher) { f.t.notify = w }

// Run connects to Tailscale and serves until ctx is done. While the owner
// has not signed in, Status carries the sign-in link.
func (f *Funnel) Run(ctx context.Context, h http.Handler) error {
	if !f.LogUpload {
		logtail.Disable()
	}
	f.t.set(Status{Phase: PhaseStarting, Message: "Starting Tailscale…"})
	f.srv = &tsnet.Server{
		Hostname: f.Hostname,
		Dir:      filepath.Clean(f.Dir),
		Store:    stateStore{f.DB},
		Logf:     func(format string, a ...any) { f.Logger.Debug("tailscale: " + fmt.Sprintf(format, a...)) },
		UserLogf: func(format string, a ...any) { f.Logger.Info("tailscale: " + fmt.Sprintf(format, a...)) },
	}
	defer f.srv.Close()
	if err := f.srv.Start(); err != nil {
		f.t.set(Status{Phase: PhaseError, Message: "Tailscale failed to start: " + err.Error()})
		return err
	}
	lc, err := f.srv.LocalClient()
	if err != nil {
		return err
	}

	// Wait for sign-in, reporting the login link.
	var origin string
	for origin == "" {
		st, err := lc.Status(ctx)
		if ctx.Err() != nil {
			return nil
		}
		switch {
		case err != nil:
			f.t.set(Status{Phase: PhaseStarting, Message: "Starting Tailscale…"})
		case st.BackendState == ipn.Running.String() && len(st.CertDomains) > 0:
			origin = "https://" + st.CertDomains[0]
		case st.BackendState == ipn.Running.String():
			f.t.set(Status{Phase: PhaseNeedsFunnel,
				Message: "HTTPS certificates are not enabled for your tailnet. Enable HTTPS in the Tailscale admin console (DNS page), then wait a moment.",
				FixURL:  "https://login.tailscale.com/admin/dns"})
		case st.AuthURL != "":
			f.t.set(Status{Phase: PhaseNeedsLogin, LoginURL: st.AuthURL, Message: "Sign in to Tailscale to put Session Gate online."})
		case st.BackendState == ipn.NeedsMachineAuth.String():
			f.t.set(Status{Phase: PhaseNeedsLogin, Message: "This machine is waiting for approval in the Tailscale admin console.",
				FixURL: "https://login.tailscale.com/admin/machines"})
		default:
			f.t.set(Status{Phase: PhaseConnecting, Message: "Connecting to Tailscale…"})
		}
		if origin == "" {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
		}
	}

	// Open the Funnel listener; retry while the tailnet policy forbids it so
	// that fixing it in the admin console is picked up without a restart.
	// It also accepts connections from the tailnet: a phone running
	// Tailscale resolves the ts.net name to this machine's tailnet address.
	var ln net.Listener
	for {
		ln, err = f.srv.ListenFunnel("tcp", ":443")
		if err == nil {
			break
		}
		f.t.set(Status{Phase: PhaseNeedsFunnel, Origin: origin,
			Message: "Tailscale Funnel is not allowed for this machine: " + err.Error(),
			FixURL:  "https://tailscale.com/kb/1223/funnel#requirements-and-limitations"})
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(10 * time.Second):
		}
	}

	// Fetch the certificate now so the first request from Claude doesn't
	// wait for Let's Encrypt.
	f.t.set(Status{Phase: PhaseConnecting, Origin: origin, Message: "Getting an HTTPS certificate…"})
	go func() {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if _, _, err := lc.CertPair(cctx, strings.TrimPrefix(origin, "https://")); err != nil {
			f.Logger.Warn("fetching HTTPS certificate", "err", err)
			f.t.set(Status{Phase: PhaseReady, Origin: origin, Message: "Online (the HTTPS certificate is still being issued)."})
			return
		}
		f.t.set(Status{Phase: PhaseReady, Origin: origin})
	}()

	srv := newServer(h, f.Logger)
	srv.ConnContext = funnelConnContext
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		f.t.set(Status{Phase: PhaseError, Origin: origin, Message: err.Error()})
		return err
	}
	return nil
}

// funnelConnContext records how a connection arrived and, for Funnel, the
// original client address (http.Request.RemoteAddr would be the relay).
// Everything that isn't a Funnel connection came over the tailnet.
func funnelConnContext(ctx context.Context, c net.Conn) context.Context {
	if tc, ok := c.(*tls.Conn); ok {
		if fc, ok := tc.NetConn().(*ipn.FunnelConn); ok {
			ctx = clientip.WithRoute(ctx, clientip.RouteFunnel)
			if fc.Src.IsValid() {
				ctx = clientip.WithAddr(ctx, fc.Src.Addr().Unmap())
			}
			return ctx
		}
	}
	return clientip.WithRoute(ctx, clientip.RouteTailnet)
}

// stateStore keeps Tailscale's node state (including its private keys) in
// Session Gate's database, sealed with the Tailscale state key.
type stateStore struct{ db *store.DB }

func (s stateStore) ReadState(id ipn.StateKey) ([]byte, error) {
	b, err := s.db.ReadTailscaleState(string(id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ipn.ErrStateNotExist
	}
	return b, err
}

func (s stateStore) WriteState(id ipn.StateKey, bs []byte) error {
	return s.db.WriteTailscaleState(string(id), bs)
}
