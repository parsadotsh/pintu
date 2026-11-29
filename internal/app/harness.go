//go:build harness

// The test harness: a build of Sesame (go build -tags harness) whose
// Tailscale and Touch ID are simulated, so every page and state can be
// driven from a browser and screenshotted. It is never part of a release
// build. A control server (SESAME_HARNESS_CONTROL, e.g. 127.0.0.1:8790)
// lets the test script move the fake network between states and decide
// how the fake Touch ID answers.
//
//	POST /network  {"phase": "...", "checks": {...}, "enable_url": "...", ...}
//	GET  /login           simulates finishing the Tailscale sign-in
//	GET  /enable-funnel   simulates the one-click Funnel approval
//	POST /touchid  {"answer": "approve"|"cancel"|"unavailable", "delay_ms": 800}
//	GET  /touchid/prompts the Touch ID prompts shown so far
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/parsadotsh/session-gate/internal/router"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/parsadotsh/session-gate/internal/config"
	"github.com/parsadotsh/session-gate/internal/localauth"
	"github.com/parsadotsh/session-gate/internal/netx"
)

type fakeTouchID struct {
	mu      sync.Mutex
	answer  string // approve | cancel | unavailable
	delay   time.Duration
	prompts []string
}

var touch = &fakeTouchID{answer: "approve", delay: 600 * time.Millisecond}

func init() {
	control := os.Getenv("SESAME_HARNESS_CONTROL")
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
	// Other apps' MCP configs are read from here, not the real home folder.
	if home := os.Getenv("SESAME_HARNESS_HOME"); home != "" {
		router.Home = func() string { return home }
	}
	if os.Getenv("SESAME_HARNESS_QUIET") != "" {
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
	f.set(netx.Status{Phase: netx.PhaseNeedsLogin, LoginURL: "http://" + os.Getenv("SESAME_HARNESS_CONTROL") + "/login"})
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
			time.Sleep(2500 * time.Millisecond)
			fn.set(netx.Status{Phase: netx.PhaseReady, Checks: netx.Checks{MagicDNS: true, HTTPS: true, Funnel: true, Certificate: true}})
		}()
		page(w, "Funnel enabled (simulated)", "You can close this tab.")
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
		req, err := a.gate.CreateRequest(r.URL.Query().Get("reason"), "203.0.113.7")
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
	mux.HandleFunc("GET /network", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(fn.Status())
	})
	if err := http.ListenAndServe(addr, mux); err != nil {
		fmt.Fprintln(os.Stderr, "harness control:", err)
	}
}

var snapshotFunc = snapshot
