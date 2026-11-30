package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"time"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/config"
	"github.com/parsadotsh/session-gate/internal/netx"
	"github.com/parsadotsh/session-gate/internal/router"
	"github.com/parsadotsh/session-gate/internal/secrets"
	"github.com/parsadotsh/session-gate/internal/store"
)

// How Pintu goes online: Tailscale Funnel (the default), the owner's own
// tunnel or reverse proxy ("Your own URL"), or a Cloudflare Tunnel. The
// route can change while Pintu runs.

// makeNetwork returns the network for cfg's mode.
func (a *App) makeNetwork(cfg config.Config) network {
	switch {
	case cfg.Mode == config.ModeProxy:
		return a.newProxy(cfg, netx.RouteProxy)
	case cfg.Mode == config.ModeCloudflare:
		token, _ := a.secrets.Get(secrets.CloudflareToken)
		bin, _ := cloudflaredPath()
		return &netx.Cloudflare{Proxy: a.newProxy(cfg, netx.RouteCloudflare), Bin: bin, Token: token}
	case harnessNetwork != nil: // test builds only (go build -tags harness)
		return harnessNetwork(cfg, a.logger)
	case cfg.Mode == config.ModeLocal:
		return &netx.Local{Addr: cfg.LocalAddr, Logger: a.logger}
	default:
		return &netx.Funnel{Hostname: cfg.Hostname, Dir: filepath.Join(a.opts.DataDir, "tailscale"), DB: a.db,
			Logger: a.logger, LogUpload: cfg.TailscaleLogUpload}
	}
}

func (a *App) newProxy(cfg config.Config, route string) *netx.Proxy {
	p := &netx.Proxy{Addr: cfg.ProxyAddr, URL: cfg.PublicURL, Route: route, Logger: a.logger, Retry: harnessProbeRetry}
	if harnessProbeClient != nil {
		p.Client = harnessProbeClient(p)
	}
	return p
}

func (a *App) saveConfig(f func(*config.Config)) error {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	next := a.cfg
	f(&next)
	if err := next.Validate(); err != nil {
		return err
	}
	if err := config.Save(filepath.Join(a.opts.DataDir, "config.json"), next); err != nil {
		return err
	}
	a.cfg = next
	return nil
}

// setRoute switches how Pintu goes online ("funnel", "proxy",
// "cloudflare"), keeping the saved public URL and port.
func (a *App) setRoute(mode string) error {
	switch mode {
	case config.ModeFunnel, config.ModeProxy:
	case config.ModeCloudflare:
		if t, _ := a.secrets.Get(secrets.CloudflareToken); t == "" || a.config().PublicURL == "" {
			return errors.New("connect a Cloudflare Tunnel first")
		}
	default:
		return fmt.Errorf("unknown route %q", mode)
	}
	if err := a.saveConfig(func(c *config.Config) { c.Mode = mode }); err != nil {
		return err
	}
	a.logger.Info("network route changed", "mode", mode)
	a.network.Use(a.makeNetwork(a.config()))
	return nil
}

// setProxyPort changes the local port the tunnel forwards to. The public
// URL stays, so nothing else changes.
func (a *App) setProxyPort(port int) error {
	if port < 1024 || port > 65535 {
		return errors.New("enter a port number between 1024 and 65535")
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if ln, err := net.Listen("tcp", addr); err != nil {
		if cur := a.network.Status(); cur.Listen != addr {
			return fmt.Errorf("port %d is already in use", port)
		}
	} else {
		ln.Close()
	}
	if err := a.saveConfig(func(c *config.Config) { c.ProxyAddr = addr }); err != nil {
		return err
	}
	if cfg := a.config(); cfg.Mode == config.ModeProxy || cfg.Mode == config.ModeCloudflare {
		a.network.Use(a.makeNetwork(cfg))
	}
	return nil
}

// cloudflaredPath finds cloudflared on the login shell's PATH (test builds
// can point elsewhere).
func cloudflaredPath() (string, error) {
	if harnessCloudflared != "" {
		return harnessCloudflared, nil
	}
	return router.LookPath("cloudflared")
}

// setCloudflare saves the owner's tunnel token and public hostname and
// starts the tunnel.
func (a *App) setCloudflare(tokenInput, host string) (fromCommand bool, err error) {
	token, fromCommand, err := netx.ParseTunnelToken(tokenInput)
	if err != nil {
		return false, err
	}
	origin, err := netx.CheckURL(host)
	if err != nil {
		return fromCommand, err
	}
	if _, err := cloudflaredPath(); err != nil {
		return fromCommand, errors.New("couldn't find cloudflared; install it first")
	}
	if err := a.secrets.Set(secrets.CloudflareToken, token); err != nil {
		return fromCommand, err
	}
	if err := a.saveConfig(func(c *config.Config) { c.Mode, c.PublicURL = config.ModeCloudflare, origin }); err != nil {
		return fromCommand, err
	}
	a.logger.Info("network route changed", "mode", "cloudflare", "url", origin)
	a.network.Use(a.makeNetwork(a.config()))
	return fromCommand, nil
}

// tunnelLog is cloudflared's recent output.
func (a *App) tunnelLog() []string {
	if c, ok := a.network.Current().(*netx.Cloudflare); ok {
		return c.Log()
	}
	return nil
}

// verifyURL checks that origin reaches this Pintu, through the route in use.
func (a *App) verifyURL(ctx context.Context, origin string) (netx.ProbeResult, error) {
	p := a.proxy()
	if p == nil {
		return netx.ProbeResult{}, errors.New("Pintu isn't using its own URL")
	}
	clean, err := netx.CheckURL(origin)
	if err != nil {
		return netx.ProbeResult{Code: netx.ProbeBadURL, Detail: err.Error()}, nil
	}
	res := p.Probe(ctx, clean)
	if res.OK() {
		if err := a.saveConfig(func(c *config.Config) { c.PublicURL = clean }); err != nil {
			return res, err
		}
		p.SetURL(clean)
	}
	return res, nil
}

// checkNow checks the public URL again (Settings → Check connection).
func (a *App) checkNow(ctx context.Context) (netx.ProbeResult, error) {
	p := a.proxy()
	if p == nil || p.Status().Origin == "" {
		return netx.ProbeResult{}, errors.New("there's no address to check")
	}
	res := p.Probe(ctx, p.Status().Origin)
	p.SetURL(p.Status().Origin) // refresh the status
	return res, nil
}

// proxy is the listener of the proxy routes (nil on Tailscale).
func (a *App) proxy() *netx.Proxy {
	switch n := a.network.Current().(type) {
	case *netx.Proxy:
		return n
	case *netx.Cloudflare:
		return n.Proxy
	}
	return nil
}

func (a *App) config() config.Config {
	a.cfgMu.Lock()
	defer a.cfgMu.Unlock()
	return a.cfg
}

// noteOrigin runs when the network is ready. If Pintu's public address
// changed since passkeys and Claude's connection were set up, those no
// longer work (passkeys are bound to the address, the connector URL
// includes it): end the sessions, disconnect Claude and remove the
// passkeys, so nothing half-works. The owner confirmed this in Pintu
// before changing the address.
func (a *App) noteOrigin(origin string) {
	if origin == "" {
		return
	}
	var last string
	err := a.db.Get(store.KindSetting, "origin", &last)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.logger.Warn("reading the last origin", "err", err)
		return
	}
	if last == origin {
		return
	}
	if err := a.db.Put(store.KindSetting, "origin", origin); err != nil {
		a.logger.Warn("saving the origin", "err", err)
	}
	if last == "" {
		return
	}
	sessions := a.gate.RevokeAll()
	grants := a.oauth.RevokeAll()
	keys, _ := a.web.Passkeys()
	for _, k := range keys {
		a.web.DeletePasskey(k.ID)
	}
	a.logger.Info("moved to a new address", "from", last, "to", origin, "sessions", sessions, "connections", grants, "passkeys", len(keys))
	a.audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Pintu",
		Summary: fmt.Sprintf("Moved to %s: Pintu locked (%d unlock(s) ended), Claude disconnected, %d passkey(s) removed", origin, sessions, len(keys))})
}

// requestLimit is how long one request may take on the current route:
// Cloudflare ends requests after 100 seconds.
func (a *App) requestLimit() time.Duration {
	if a.network.Status().Cloudflare {
		return 100 * time.Second
	}
	return 0
}

// setIdlePresets saves the two "lock after idle" choices and uses them from
// the next unlock.
func (a *App) setIdlePresets(p [2]time.Duration) error {
	if err := a.saveConfig(func(c *config.Config) {
		c.IdlePresets = []config.Duration{config.Duration(p[0]), config.Duration(p[1])}
		c.IdleTimeout = 0
	}); err != nil {
		return err
	}
	return a.gate.SetIdlePresets(p)
}
