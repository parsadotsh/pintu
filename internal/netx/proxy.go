package netx

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/parsadotsh/session-gate/internal/clientip"
)

// Routes: how Sesame is reachable from the internet.
const (
	RouteFunnel     = "funnel"     // Tailscale Funnel
	RouteProxy      = "proxy"      // the owner's own tunnel or reverse proxy, at a URL they give
	RouteCloudflare = "cloudflare" // a Cloudflare Tunnel that Sesame runs
	RouteLocal      = "local"      // development
)

// Phases of the proxy routes.
const (
	PhaseNeedsURL    Phase = "needs_url"   // listening; no public URL yet
	PhaseVerifying   Phase = "verifying"   // checking the public URL reaches Sesame
	PhaseUnreachable Phase = "unreachable" // the public URL doesn't reach Sesame (Probe says why)
)

// ProbePath is where Sesame answers its own reachability check.
const ProbePath = "/.well-known/sesame-probe/"

// Probe results.
const (
	ProbeOK        = "ok"
	ProbeBadURL    = "bad_url"     // not an https:// host name, or has a path
	ProbeDNS       = "dns"         // the name doesn't resolve
	ProbeConnect   = "connect"     // nothing answered (tunnel or proxy not running)
	ProbeTLS       = "tls"         // no valid HTTPS certificate
	ProbeUpstream  = "upstream"    // the proxy answered but couldn't reach Sesame (502, 503, 504, 52x)
	ProbeElsewhere = "elsewhere"   // something else answered (another app, a warning page)
	ProbeTimeout   = "timeout"     // it took too long
	ProbeListen    = "port_in_use" // Sesame couldn't listen on its local address
)

// ProbeResult says whether a public URL reaches this Sesame.
type ProbeResult struct {
	Code       string `json:"code"`
	Detail     string `json:"detail,omitempty"`     // the technical reason
	Status     int    `json:"status,omitempty"`     // the HTTP status, when one came back
	Cloudflare bool   `json:"cloudflare,omitempty"` // Cloudflare is in front (100-second request limit)
}

// OK reports success.
func (p ProbeResult) OK() bool { return p.Code == ProbeOK }

// CheckURL validates a public origin: https, a host name (not an IP or
// localhost), no path. It returns the cleaned origin.
func CheckURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("enter the address, like https://sesame.example.com")
	}
	if u.Scheme != "https" {
		return "", errors.New("the address must start with https://")
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("use the address alone, without a path")
	}
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err == nil {
		return "", errors.New("use a host name, not an IP address (passkeys need one)")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || !strings.Contains(host, ".") {
		return "", errors.New("use a public address that Claude can reach")
	}
	if u.User != nil {
		return "", errors.New("leave the user name and password out of the address")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

// Proxy serves Sesame on a local address that the owner's own tunnel or
// reverse proxy forwards to, and checks that the public URL really reaches
// it.
type Proxy struct {
	Addr   string // listen address, e.g. "127.0.0.1:8787"
	URL    string // the public origin; "" until the owner gives one
	Route  string // RouteProxy or RouteCloudflare
	Logger *slog.Logger
	// Recheck is how often a working URL is checked again (default 5 min).
	Recheck time.Duration
	// Client makes the probe requests (tests replace it).
	Client *http.Client
	// Hold delays the first check until SetURL (a tunnel that isn't
	// connected yet would only fail it).
	Hold bool
	// Settle is how long a new address (or a just-connected tunnel) is
	// given before a failed check counts (default 30 s): Cloudflare's edge
	// takes a few seconds to learn about a new tunnel connection. Until
	// then, checks are retried every Retry (default 2 s).
	Settle, Retry time.Duration

	t      tracker
	mu     sync.Mutex
	nonces map[string]time.Time
	kick   chan struct{}
	listen string // the address actually listened on
}

// Status returns the current status.
func (p *Proxy) Status() Status { return p.t.get() }

// Watch sets the status callback. Call before Run.
func (p *Proxy) Watch(w Watcher) { p.t.notify = w }

// Logout does nothing: there is no account to sign out of.
func (p *Proxy) Logout(context.Context) error { return nil }

func (p *Proxy) route() string {
	if p.Route == "" {
		return RouteProxy
	}
	return p.Route
}

func (p *Proxy) base() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	listen := p.Addr
	if p.listen != "" {
		listen = p.listen
	}
	return Status{Route: p.route(), Listen: listen, Origin: p.URL}
}

// SetURL changes the public URL and checks it again.
func (p *Proxy) SetURL(origin string) {
	p.mu.Lock()
	p.URL = origin
	k := p.kick
	p.mu.Unlock()
	if k != nil {
		select {
		case k <- struct{}{}:
		default:
		}
	}
}

// Run listens and serves until ctx is done, checking the public URL
// when it changes and every Recheck.
func (p *Proxy) Run(ctx context.Context, h http.Handler) error {
	st := p.base()
	ln, err := net.Listen("tcp", p.Addr)
	if err != nil {
		st.Phase, st.Probe, st.Detail = PhaseError, ProbeListen, err.Error()
		p.t.set(st)
		return err
	}
	p.mu.Lock()
	p.kick = make(chan struct{}, 1)
	p.listen = ln.Addr().String()
	p.mu.Unlock()
	srv := newServer(p.Handler(h), p.Logger)
	go func() { <-ctx.Done(); srv.Close() }()
	go p.watch(ctx)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		st := p.base()
		st.Phase, st.Detail = PhaseError, err.Error()
		p.t.set(st)
		return err
	}
	return nil
}

func (p *Proxy) watch(ctx context.Context) {
	every := p.Recheck
	if every == 0 {
		every = 5 * time.Minute
	}
	settle, retry := p.Settle, p.Retry
	if settle == 0 {
		settle = 30 * time.Second
	}
	if retry == 0 {
		retry = 2 * time.Second
	}
	if p.Hold {
		select {
		case <-ctx.Done():
			return
		case <-p.kick:
		}
	}
	// Until quiet, failed checks are retried without changing the status:
	// right after a start or a change (settle), or after one failed check
	// while online (a blip).
	quiet := time.Now().Add(settle)
	for {
		st := p.base()
		wait := every
		cur := p.t.get()
		switch {
		case cur.Phase == PhaseTunnelStarting || cur.Phase == PhaseTunnelStopped:
			// cloudflared isn't connected: its status says more than a
			// failed check would. It kicks when it connects.
		case st.Origin == "":
			st.Phase = PhaseNeedsURL
			p.t.set(st)
		default:
			if cur.Origin != st.Origin || (cur.Phase != PhaseReady && cur.Phase != PhaseVerifying && cur.Phase != PhaseUnreachable) {
				st.Phase = PhaseVerifying
				p.t.set(st)
				cur = st
			}
			res := p.Probe(ctx, st.Origin)
			if ctx.Err() != nil {
				return
			}
			switch {
			case res.OK():
				quiet = time.Time{}
				p.done(res)
			case time.Now().Before(quiet):
				wait = retry
			case cur.Phase == PhaseReady && quiet.IsZero():
				quiet, wait = time.Now().Add(3*retry), retry
			default:
				p.Logger.Info("public address doesn't reach Sesame", "url", st.Origin, "probe", res.Code, "detail", res.Detail)
				p.done(res)
				wait = 30 * time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-p.kick:
			quiet = time.Now().Add(settle)
		case <-time.After(wait):
		}
	}
}

// done records a check's result as the status.
func (p *Proxy) done(res ProbeResult) {
	st := p.base()
	st.Probe, st.Cloudflare = res.Code, res.Cloudflare
	st.CheckedAt = time.Now().Unix()
	if res.OK() {
		st.Phase = PhaseReady
	} else {
		st.Phase, st.Detail = PhaseUnreachable, res.Detail
	}
	p.t.set(st)
}

// Handler answers the reachability check and, for requests forwarded by a
// proxy on this computer, takes the client address from its headers.
func (p *Proxy) Handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if nonce, ok := strings.CutPrefix(r.URL.Path, ProbePath); ok {
			p.answer(w, nonce)
			return
		}
		ctx := clientip.WithRoute(r.Context(), clientip.RoutePublic)
		if a := forwardedFor(r); a.IsValid() {
			ctx = clientip.WithAddr(ctx, a)
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// forwardedFor is the client address a proxy on this computer reports
// (Cloudflare's CF-Connecting-IP, or the last X-Forwarded-For hop). Headers
// from anywhere else are ignored.
func forwardedFor(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	if a, err := netip.ParseAddr(host); err != nil || !a.IsLoopback() {
		return netip.Addr{}
	}
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); v != "" {
		if a, err := netip.ParseAddr(v); err == nil {
			return a.Unmap()
		}
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if a, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1])); err == nil {
			return a.Unmap()
		}
	}
	return netip.Addr{}
}

type probeAnswer struct {
	Sesame string `json:"sesame"`
	Nonce  string `json:"nonce"`
}

func (p *Proxy) answer(w http.ResponseWriter, nonce string) {
	p.mu.Lock()
	exp, ok := p.nonces[nonce]
	p.mu.Unlock()
	if !ok || time.Now().After(exp) {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(probeAnswer{Sesame: "probe", Nonce: nonce})
}

// Probe checks that origin reaches this Sesame: it asks for a one-time path
// that only this process answers.
func (p *Proxy) Probe(ctx context.Context, origin string) ProbeResult {
	clean, err := CheckURL(origin)
	if err != nil {
		return ProbeResult{Code: ProbeBadURL, Detail: err.Error()}
	}
	b := make([]byte, 16)
	rand.Read(b)
	nonce := hex.EncodeToString(b)
	p.mu.Lock()
	if p.nonces == nil {
		p.nonces = map[string]time.Time{}
	}
	now := time.Now()
	for n, exp := range p.nonces {
		if now.After(exp) {
			delete(p.nonces, n)
		}
	}
	p.nonces[nonce] = now.Add(time.Minute)
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.nonces, nonce)
		p.mu.Unlock()
	}()

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, clean+ProbePath+nonce, nil)
	req.Header.Set("User-Agent", "Sesame (reachability check)")
	resp, err := c.Do(req)
	if err != nil {
		return classify(err)
	}
	defer resp.Body.Close()
	res := ProbeResult{Status: resp.StatusCode, Cloudflare: resp.Header.Get("Cf-Ray") != "" || strings.EqualFold(resp.Header.Get("Server"), "cloudflare")}
	var got probeAnswer
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode == http.StatusOK && json.Unmarshal(body, &got) == nil && got.Nonce == nonce:
		res.Code = ProbeOK
	case resp.StatusCode == 502, resp.StatusCode == 503, resp.StatusCode == 504, resp.StatusCode >= 520 && resp.StatusCode <= 530:
		res.Code = ProbeUpstream
		res.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
	default:
		res.Code = ProbeElsewhere
		res.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		if strings.Contains(strings.ToLower(string(body)), "ngrok") {
			res.Detail += " (an ngrok warning page)"
		}
	}
	return res
}

func classify(err error) ProbeResult {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalid x509.CertificateInvalidError
	var recordErr tls.RecordHeaderError
	switch {
	case errors.As(err, &dnsErr):
		return ProbeResult{Code: ProbeDNS, Detail: dnsErr.Error()}
	case errors.As(err, &certErr), errors.As(err, &unknownAuth), errors.As(err, &hostErr), errors.As(err, &invalid), errors.As(err, &recordErr):
		return ProbeResult{Code: ProbeTLS, Detail: err.Error()}
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return ProbeResult{Code: ProbeTimeout, Detail: err.Error()}
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET):
		return ProbeResult{Code: ProbeConnect, Detail: err.Error()}
	}
	if strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:") {
		return ProbeResult{Code: ProbeTLS, Detail: err.Error()}
	}
	return ProbeResult{Code: ProbeConnect, Detail: err.Error()}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (p *Proxy) listening() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listen != ""
}
