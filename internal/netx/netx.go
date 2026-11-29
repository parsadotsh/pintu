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

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/logtail"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"

	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/store"
)

// Phase is the network's state.
type Phase string

const (
	PhaseStarting      Phase = "starting"
	PhaseNeedsLogin    Phase = "needs_login"    // LoginURL is set
	PhaseNeedsApproval Phase = "needs_approval" // a tailnet admin must approve this device
	PhaseConnecting    Phase = "connecting"
	PhaseNeedsFunnel   Phase = "needs_funnel" // signed in; Checks says what is missing
	PhaseCertificate   Phase = "certificate"  // Funnel is on; getting the HTTPS certificate
	PhaseReady         Phase = "ready"
	PhaseError         Phase = "error"
)

// Checks are the tailnet settings Sesame needs. They are all reported at
// once so the setup page can show a checklist rather than one error at a
// time.
type Checks struct {
	MagicDNS    bool `json:"magic_dns"`
	HTTPS       bool `json:"https"`  // HTTPS certificates enabled for the tailnet
	Funnel      bool `json:"funnel"` // the "funnel" node attribute, port 443 allowed
	Certificate bool `json:"certificate"`
}

// Status describes the network for the tray and setup page. It is
// comparable, so watchers are only told about real changes.
type Status struct {
	Phase    Phase  `json:"phase"`
	Origin   string `json:"origin,omitempty"`    // e.g. https://maple-4821.tail1234.ts.net
	LoginURL string `json:"login_url,omitempty"` // Tailscale sign-in link
	// Detail is a technical explanation for errors (not shown as the main
	// message: the setup page has its own words for every phase).
	Detail string `json:"detail,omitempty"`

	// Once signed in.
	Account string `json:"account,omitempty"` // Tailscale login, e.g. you@example.com
	Tailnet string `json:"tailnet,omitempty"` // MagicDNS suffix, e.g. tail1234.ts.net
	Machine string `json:"machine,omitempty"` // this machine's name in the tailnet
	Checks  Checks `json:"checks"`
	// EnableURL is Tailscale's one-click page that turns on HTTPS and Funnel
	// for this machine (what `tailscale funnel` prints). EnableText is
	// Tailscale's explanation, e.g. when only an admin can do it.
	EnableURL  string `json:"enable_url,omitempty"`
	EnableText string `json:"enable_text,omitempty"`
	// Local is true in local (development) mode.
	Local bool `json:"local,omitempty"`
	// While getting the certificate: which attempt, and (between attempts)
	// when the next one starts, in Unix seconds. 0 means a request is out.
	CertAttempt int   `json:"cert_attempt,omitempty"`
	CertRetryAt int64 `json:"cert_retry_at,omitempty"`

	// Route is how Sesame is reachable (RouteFunnel, RouteProxy, …).
	Route string `json:"route,omitempty"`
	// The proxy routes: the local address the tunnel forwards to, the
	// result of the last check of the public URL, and when it ran.
	Listen    string `json:"listen,omitempty"`
	Probe     string `json:"probe,omitempty"`
	CheckedAt int64  `json:"checked_at,omitempty"`
	// Cloudflare is in front: requests longer than 100 seconds fail, so
	// Sesame waits and runs commands for less.
	Cloudflare bool `json:"cloudflare,omitempty"`
}

// Manual fix-up links, for when the one-click link isn't available.
const (
	AdminDNSURL      = "https://login.tailscale.com/admin/dns"
	AdminPolicyURL   = "https://login.tailscale.com/admin/acls/file"
	AdminMachinesURL = "https://login.tailscale.com/admin/machines"
)

// Watcher receives status changes.
type Watcher func(Status)

type tracker struct {
	mu     sync.Mutex
	st     Status
	notify Watcher
	route  string // filled into statuses that don't say
}

func (t *tracker) set(st Status) {
	t.mu.Lock()
	if st.Route == "" {
		st.Route = t.route
	}
	changed := t.st != st
	t.st = st
	t.mu.Unlock()
	if changed && t.notify != nil {
		t.notify(st)
	}
}

func (t *tracker) update(f func(*Status)) {
	t.mu.Lock()
	st := t.st
	t.mu.Unlock()
	f(&st)
	t.set(st)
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

// Logout does nothing in local mode.
func (l *Local) Logout(context.Context) error { return nil }

// Run serves until ctx is done.
func (l *Local) Run(ctx context.Context, h http.Handler) error {
	l.t.route = RouteLocal
	ln, err := net.Listen("tcp", l.Addr)
	if err != nil {
		l.t.set(Status{Phase: PhaseError, Local: true, Detail: err.Error()})
		return err
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	// WebAuthn needs a host name, not an IP: always use "localhost".
	l.t.set(Status{Phase: PhaseReady, Local: true, Origin: "http://localhost:" + port})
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

	t  tracker
	mu sync.Mutex
	lc *local.Client
}

// Status returns the current status.
func (f *Funnel) Status() Status { return f.t.get() }

// Watch sets the status callback. Call before Run.
func (f *Funnel) Watch(w Watcher) { f.t.notify = w }

// Logout signs this machine out of Tailscale, which removes it from the
// tailnet. Used by reset.
func (f *Funnel) Logout(ctx context.Context) error {
	f.mu.Lock()
	lc := f.lc
	f.mu.Unlock()
	if lc == nil {
		return nil
	}
	return lc.Logout(ctx)
}

// Evaluate turns Tailscale's status into Sesame's. ready reports whether
// everything needed for Funnel is in place, so the listener can be opened.
func Evaluate(st *ipnstate.Status) (s Status, ready bool) {
	switch {
	case st == nil:
		return Status{Phase: PhaseStarting}, false
	case st.BackendState == ipn.NeedsLogin.String() || (st.AuthURL != "" && st.BackendState != ipn.Running.String()):
		if st.AuthURL == "" {
			return Status{Phase: PhaseStarting}, false // the sign-in link is on its way
		}
		return Status{Phase: PhaseNeedsLogin, LoginURL: st.AuthURL}, false
	case st.BackendState == ipn.NeedsMachineAuth.String():
		return Status{Phase: PhaseNeedsApproval}, false
	case st.BackendState != ipn.Running.String() || st.Self == nil:
		return Status{Phase: PhaseConnecting}, false
	}
	s = Status{Phase: PhaseNeedsFunnel}
	if st.CurrentTailnet != nil {
		s.Checks.MagicDNS = st.CurrentTailnet.MagicDNSEnabled
		s.Tailnet = st.CurrentTailnet.MagicDNSSuffix
	}
	if s.Tailnet == "" {
		s.Tailnet = st.MagicDNSSuffix
	}
	if u, ok := st.User[st.Self.UserID]; ok {
		s.Account = u.LoginName
	}
	s.Machine, _, _ = strings.Cut(strings.TrimSuffix(st.Self.DNSName, "."), ".")
	s.Checks.HTTPS = st.Self.HasCap(tailcfg.CapabilityHTTPS) && len(st.CertDomains) > 0
	s.Checks.Funnel = ipn.CheckFunnelAccess(443, st.Self) == nil
	if len(st.CertDomains) > 0 {
		s.Origin = "https://" + st.CertDomains[0]
	}
	ready = s.Checks.MagicDNS && s.Checks.HTTPS && s.Checks.Funnel
	if ready {
		s.Phase = PhaseCertificate
	}
	return s, ready
}

// Run connects to Tailscale and serves until ctx is done. While the owner
// has not signed in, Status carries the sign-in link; until Funnel is
// allowed, it carries the checklist and Tailscale's one-click link.
func (f *Funnel) Run(ctx context.Context, h http.Handler) error {
	if !f.LogUpload {
		logtail.Disable()
	}
	f.t.route = RouteFunnel
	f.t.set(Status{Phase: PhaseStarting})
	srv := &tsnet.Server{
		Hostname: f.Hostname,
		Dir:      filepath.Clean(f.Dir),
		Store:    stateStore{f.DB},
		Logf:     func(format string, a ...any) { f.Logger.Debug("tailscale: " + fmt.Sprintf(format, a...)) },
		UserLogf: func(format string, a ...any) { f.Logger.Info("tailscale: " + fmt.Sprintf(format, a...)) },
	}
	defer srv.Close()
	if err := srv.Start(); err != nil {
		f.t.set(Status{Phase: PhaseError, Detail: "Tailscale failed to start: " + err.Error()})
		return err
	}
	lc, err := srv.LocalClient()
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.lc = lc
	f.mu.Unlock()

	// Wait until signed in and allowed to use Funnel, reporting progress.
	// Fixing things in the admin console is picked up without a restart.
	var feature struct {
		url, text string
		at        time.Time
	}
	var ln net.Listener
	for ln == nil {
		st, err := lc.StatusWithoutPeers(ctx)
		if ctx.Err() != nil {
			return nil
		}
		s, ready := Evaluate(st)
		if err != nil {
			s = Status{Phase: PhaseStarting}
		}
		if s.Phase == PhaseNeedsFunnel {
			// Ask Tailscale for its one-click link (as `tailscale funnel`
			// does). Refresh it now and then: it may change, e.g. once an
			// admin has looked at it.
			if feature.at.IsZero() || time.Since(feature.at) > time.Minute {
				qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				if q, err := lc.QueryFeature(qctx, "funnel"); err == nil {
					feature.url, feature.text = q.URL, strings.TrimSpace(q.Text)
				} else {
					f.Logger.Info("asking Tailscale how to enable Funnel", "err", err)
				}
				cancel()
				feature.at = time.Now()
			}
			s.EnableURL, s.EnableText = feature.url, feature.text
		}
		if ready {
			ln, err = srv.ListenFunnel("tcp", ":443")
			if err != nil {
				s.Phase, s.Detail = PhaseNeedsFunnel, err.Error()
				s.Checks.Funnel = false
				ln = nil
			}
		}
		f.t.set(s)
		if ln == nil {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}

	// Fetch the certificate now so the first request from Claude doesn't
	// wait for Let's Encrypt.
	go func() {
		domain := strings.TrimPrefix(f.Status().Origin, "https://")
		for attempt := 1; ; attempt++ {
			// One request, in flight until the certificate is issued (or
			// it fails); the page shows that it's active, not waiting.
			f.t.update(func(s *Status) { s.CertAttempt, s.CertRetryAt = attempt, 0 })
			cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			_, _, err := lc.CertPair(cctx, domain)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				f.t.update(func(s *Status) {
					s.Phase, s.Detail, s.Checks.Certificate = PhaseReady, "", true
					s.CertAttempt, s.CertRetryAt = 0, 0
				})
				return
			}
			f.Logger.Warn("fetching HTTPS certificate", "err", err, "attempt", attempt)
			wait := min(time.Duration(attempt)*10*time.Second, time.Minute)
			f.t.update(func(s *Status) { s.Detail, s.CertRetryAt = err.Error(), time.Now().Add(wait).Unix() })
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()

	hs := newServer(h, f.Logger)
	hs.ConnContext = funnelConnContext
	go func() { <-ctx.Done(); hs.Close() }()
	if err := hs.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		f.t.update(func(s *Status) { s.Phase, s.Detail = PhaseError, err.Error() })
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

// LogoutStored signs a stored Tailscale identity out (removing the machine
// from the tailnet) without serving anything. Used by "sesame reset" when
// Sesame isn't running.
func LogoutStored(ctx context.Context, dir string, db *store.DB, logger *slog.Logger) error {
	logtail.Disable()
	srv := &tsnet.Server{
		Dir:   filepath.Clean(dir),
		Store: stateStore{db},
		Logf:  func(format string, a ...any) { logger.Debug("tailscale: " + fmt.Sprintf(format, a...)) },
	}
	defer srv.Close()
	if err := srv.Start(); err != nil {
		return err
	}
	lc, err := srv.LocalClient()
	if err != nil {
		return err
	}
	// Wait until the backend has loaded its state; signing out of a
	// machine that never signed in is a no-op.
	for {
		st, err := lc.StatusWithoutPeers(ctx)
		if err == nil && st.BackendState != ipn.NoState.String() && st.BackendState != ipn.Starting.String() {
			if st.BackendState == ipn.NeedsLogin.String() {
				return nil
			}
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	return lc.Logout(ctx)
}
