//go:build harness

// The test harness: a build of Pintu (go build -tags harness) whose
// Tailscale and Touch ID are simulated, so every page and state can be
// driven from a browser and screenshotted. It is never part of a release
// build. A control server (PINTU_HARNESS_CONTROL, e.g. 127.0.0.1:8790)
// lets the test script move the fake network between states and decide
// how the fake Touch ID answers.
//
//	POST /network  {"phase": "...", "checks": {...}, "enable_url": "...", ...}
//	GET  /login           simulates finishing the Tailscale sign-in
//	GET  /enable-funnel   simulates the one-click Funnel approval
//	POST /touchid  {"answer": "approve"|"cancel"|"unavailable", "delay_ms": 800}
//	GET  /touchid/prompts the Touch ID prompts shown so far
//	POST /clock    {"advance_ms": 30000} moves the clock forward (authenticator codes)
//	POST /screen   {"allowed": true} sets the simulated Screen Recording permission
package app

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/parsadotsh/pintu/internal/permissions"
	"github.com/parsadotsh/pintu/internal/router"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/parsadotsh/pintu/internal/config"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/localauth"
	"github.com/parsadotsh/pintu/internal/netx"
	"github.com/parsadotsh/pintu/internal/store"
	"github.com/parsadotsh/pintu/internal/update"
)

type fakeTouchID struct {
	mu      sync.Mutex
	answer  string // approve | cancel | unavailable
	delay   time.Duration
	prompts []string
}

var touch = &fakeTouchID{answer: "approve", delay: 600 * time.Millisecond}

// clockOffset moves the test clock forward (POST /clock).
var clockOffset atomic.Int64

// screenAllowed is the simulated Screen Recording permission (POST /screen).
var screenAllowed atomic.Bool

// enableDelay is how long the simulated one-click Funnel approval takes
// (PINTU_HARNESS_ENABLE_MS, default 2.5 s).
func enableDelay() time.Duration {
	if ms, err := strconv.Atoi(os.Getenv("PINTU_HARNESS_ENABLE_MS")); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return 2500 * time.Millisecond
}

// readEnvFile takes the harness's settings from a file next to the app
// ("harness.json"), for an app opened by macOS or by the updater, which has
// neither the test's environment nor its arguments.
func readEnvFile() {
	exe, _ := os.Executable()
	app := appBundle(exe)
	if app == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(app), "harness.json"))
	if err != nil {
		return
	}
	var f struct {
		Env  map[string]string
		Args []string
	}
	if err := json.Unmarshal(b, &f); err != nil {
		panic(err)
	}
	for k, v := range f.Env {
		os.Setenv(k, v)
	}
	if len(os.Args) == 1 {
		os.Args = append(os.Args, f.Args...)
	}
}

func init() {
	readEnvFile()
	// Releases from a test server, whose build record is a list of hashes.
	if u := os.Getenv("PINTU_HARNESS_UPDATES"); u != "" {
		harnessUpdates = true
		cert, _ := os.ReadFile(os.Getenv("PINTU_HARNESS_CERT"))
		update.UseTestServer(u, bundleID(), cert)
	}
	control := os.Getenv("PINTU_HARNESS_CONTROL")
	if control == "" {
		return
	}
	fn := &fakeNetwork{}
	harnessNetwork = func(cfg config.Config, logger *slog.Logger) network {
		fn.addr, fn.logger = cfg.LocalAddr, logger
		fn.machine = cfg.Hostname
		return fn
	}
	touchIDStatus = func() (bool, string) {
		touch.mu.Lock()
		defer touch.mu.Unlock()
		if touch.answer == "unavailable" {
			return false, "Touch ID isn't available on this computer."
		}
		return true, ""
	}
	ownerCheck = func(ctx context.Context, reason string) error {
		touch.mu.Lock()
		answer, delay := touch.answer, touch.delay
		touch.prompts = append(touch.prompts, reason)
		touch.mu.Unlock()
		if answer == "unavailable" {
			return localauth.ErrUnavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if answer == "cancel" {
			return localauth.ErrCancelled
		}
		return nil
	}
	// "Your own URL": checks of https://<anything> go straight to Pintu's
	// local listener; a few names stand for the usual failures.
	harnessProbeClient = func(p *netx.Proxy) *http.Client {
		return &http.Client{Timeout: 5 * time.Second, Transport: probeTransport{p}}
	}
	// Tests don't wait out real delays: address checks retry quickly, and
	// the clock (authenticator codes) can be moved forward (POST /clock).
	harnessProbeRetry = 250 * time.Millisecond
	// Screen Recording: the real check answers for the app that started the
	// test, and the real request prompts on this Mac.
	permissions.ScreenCheck = func() bool { return screenAllowed.Load() }
	permissions.ScreenRequest = func() bool { return screenAllowed.Load() }
	harnessNow = func() time.Time { return time.Now().Add(time.Duration(clockOffset.Load())) }
	// A stand-in for cloudflared (Cloudflare Tunnel), if the test gives one.
	harnessCloudflared = os.Getenv("PINTU_HARNESS_CLOUDFLARED")
	// Other apps' MCP configs are read from here, not the real home folder.
	if home := os.Getenv("PINTU_HARNESS_HOME"); home != "" {
		router.Home = func() string { return home }
	}
	if os.Getenv("PINTU_HARNESS_QUIET") != "" {
		harnessQuiet = true
		harnessBeforeShow = makeInvisible
	}
	go serveControl(control, fn)
}

// fakeNetwork serves over plain HTTP on localhost (so passkeys work in the
// test browser) while reporting Tailscale-like states.
type fakeNetwork struct {
	addr, machine string
	logger        *slog.Logger
	mu            sync.Mutex
	st            netx.Status
	origin        string
	watch         netx.Watcher
}

func (f *fakeNetwork) Status() netx.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}
func (f *fakeNetwork) Watch(w netx.Watcher) { f.watch = w }
func (f *fakeNetwork) set(st netx.Status) {
	f.mu.Lock()
	st.Route = netx.RouteFunnel
	st.Machine = f.machine
	if st.Phase != netx.PhaseNeedsLogin && st.Phase != netx.PhaseStarting && st.Phase != netx.PhaseNeedsApproval && st.Phase != netx.PhaseConnecting {
		st.Origin = f.origin
		if st.Account == "" {
			st.Account = "owner@example.com"
		}
		if st.Tailnet == "" {
			st.Tailnet = "tail1a2b3c.ts.net"
		}
	}
	f.st = st
	w := f.watch
	f.mu.Unlock()
	if w != nil {
		w(st)
	}
}
func (f *fakeNetwork) Logout(context.Context) error {
	f.set(netx.Status{Phase: netx.PhaseNeedsLogin, LoginURL: "http://" + os.Getenv("PINTU_HARNESS_CONTROL") + "/login"})
	return nil
}
func (f *fakeNetwork) Run(ctx context.Context, h http.Handler) error {
	ln, err := net.Listen("tcp", f.addr)
	if err != nil {
		return err
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	f.mu.Lock()
	f.origin = "http://localhost:" + port
	f.mu.Unlock()
	f.set(netx.Status{Phase: netx.PhaseStarting})
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func serveControl(addr string, fn *fakeNetwork) {
	ctl := "http://" + addr
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, title, text string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><title>%s</title><body style="font:16px system-ui;padding:40px"><h1>%s</h1><p>%s</p>`, title, title, text)
	}
	mux.HandleFunc("POST /network", func(w http.ResponseWriter, r *http.Request) {
		var st netx.Status
		if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if st.Phase == netx.PhaseNeedsLogin && st.LoginURL == "" {
			st.LoginURL = ctl + "/login"
		}
		if st.Phase == netx.PhaseNeedsFunnel && st.EnableURL == "-" {
			st.EnableURL = ""
		} else if st.Phase == netx.PhaseNeedsFunnel && st.EnableURL == "" {
			st.EnableURL = ctl + "/enable-funnel"
		}
		fn.set(st)
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		fn.set(netx.Status{Phase: netx.PhaseNeedsFunnel, Checks: netx.Checks{MagicDNS: true}, EnableURL: ctl + "/enable-funnel"})
		page(w, "Signed in to Tailscale (simulated)", "You can close this tab.")
	})
	mux.HandleFunc("GET /enable-funnel", func(w http.ResponseWriter, r *http.Request) {
		fn.set(netx.Status{Phase: netx.PhaseCertificate, Checks: netx.Checks{MagicDNS: true, HTTPS: true, Funnel: true}})
		go func() {
			time.Sleep(enableDelay())
			fn.set(netx.Status{Phase: netx.PhaseReady, Checks: netx.Checks{MagicDNS: true, HTTPS: true, Funnel: true, Certificate: true}})
		}()
		page(w, "Funnel enabled (simulated)", "You can close this tab.")
	})
	mux.HandleFunc("POST /screen", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Allowed bool `json:"allowed"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		screenAllowed.Store(body.Allowed)
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /clock", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AdvanceMS int64 `json:"advance_ms"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		clockOffset.Add(body.AdvanceMS * int64(time.Millisecond))
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /touchid", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Answer  string `json:"answer"`
			DelayMS int    `json:"delay_ms"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		touch.mu.Lock()
		if body.Answer != "" {
			touch.answer = body.Answer
		}
		if body.DelayMS > 0 {
			touch.delay = time.Duration(body.DelayMS) * time.Millisecond
		}
		touch.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /touchid/prompts", func(w http.ResponseWriter, r *http.Request) {
		touch.mu.Lock()
		defer touch.mu.Unlock()
		json.NewEncoder(w).Encode(touch.prompts)
	})
	mux.HandleFunc("POST /exec", func(w http.ResponseWriter, r *http.Request) {
		js, _ := io.ReadAll(r.Body)
		if shellForHarness != nil {
			shellForHarness.Exec(r.URL.Query().Get("window"), string(js))
		}
		w.WriteHeader(204)
	})
	// Updates: the state, and what the page can do. "asked" records a
	// folder prompt, as if this Pintu had permissions to lose; "confirm"
	// has quitting ask first, as while an app is unlocked.
	mux.HandleFunc("GET /update", func(w http.ResponseWriter, r *http.Request) {
		a := appForHarness
		if a == nil || a.updates == nil {
			http.Error(w, "not running", 503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"version": a.opts.Version, "pid": os.Getpid(), "state": a.updates.State()})
	})
	mux.HandleFunc("POST /update/{action}", func(w http.ResponseWriter, r *http.Request) {
		a := appForHarness
		var err error
		switch r.PathValue("action") {
		case "check":
			err = a.updates.Check(r.Context())
		case "install":
			err = a.updates.Install()
		case "seen":
			a.updates.Seen()
		case "asked":
			err = a.db.Put(store.KindSetting, settingFoldersAsked, map[string]bool{"Desktop": true})
		case "confirm":
			harnessConfirmQuit = true
		}
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /connector", func(w http.ResponseWriter, r *http.Request) {
		if a := appForHarness; a != nil {
			json.NewEncoder(w).Encode(map[string]string{"url": a.conn.URL()})
		}
	})
	mux.HandleFunc("POST /request", func(w http.ResponseWriter, r *http.Request) {
		a := appForHarness
		if a == nil {
			http.Error(w, "not running", 503)
			return
		}
		// From the connected Claude (the newest connection), as if it asked.
		app := gate.App{ID: "connector", Name: "Claude"}
		if gs := a.oauth.Grants(); len(gs) > 0 {
			app = gate.App{ID: gs[0].ID, Name: gs[0].Name}
		}
		req, err := a.gate.CreateRequest(app, r.URL.Query().Get("reason"), "203.0.113.7")
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		json.NewEncoder(w).Encode(req)
	})
	mux.HandleFunc("GET /snapshot", func(w http.ResponseWriter, r *http.Request) {
		png := snapshotFunc(r.URL.Query().Get("window") == "panel")
		if png == nil {
			http.Error(w, "no such window on screen", 404)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(png)
	})
	mux.HandleFunc("POST /show", func(w http.ResponseWriter, r *http.Request) {
		if shellForHarness != nil {
			switch r.URL.Query().Get("what") {
			case "panel":
				shellForHarness.ShowPanel()
			default:
				shellForHarness.ShowMain(r.URL.Query().Get("view"))
			}
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /hide", func(w http.ResponseWriter, r *http.Request) {
		if shellForHarness != nil {
			shellForHarness.HideMain()
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /network", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(fn.Status())
	})
	if err := http.ListenAndServe(addr, mux); err != nil {
		fmt.Fprintln(os.Stderr, "harness control:", err)
	}
}

var snapshotFunc = snapshot

// probeTransport stands in for DNS, a tunnel and certificates when Pintu
// checks its own public URL: down.* refuses, badcert.* has an untrusted
// certificate, other.* is some other web server, cf.* is behind Cloudflare,
// and everything else reaches this Pintu.
type probeTransport struct{ p *netx.Proxy }

func (t probeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	switch {
	case strings.HasPrefix(host, "down."):
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	case strings.HasPrefix(host, "badcert."):
		return nil, x509.UnknownAuthorityError{}
	case strings.HasPrefix(host, "other."):
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<html>It works!</html>")), Request: r}, nil
	}
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = "http", t.p.Status().Listen
	resp, err := http.DefaultTransport.RoundTrip(r2)
	if err == nil && strings.HasPrefix(host, "cf.") {
		resp.Header.Set("Cf-Ray", "8f2a1c-LHR")
	}
	return resp, err
}
