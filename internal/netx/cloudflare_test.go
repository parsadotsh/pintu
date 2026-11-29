package netx

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testToken() string {
	return base64.StdEncoding.EncodeToString([]byte(`{"a":"0123456789abcdef0123456789abcdef","t":"4a1c2b3d-0000-1111-2222-333344445555","s":"c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0"}`))
}

func TestParseTunnelToken(t *testing.T) {
	tok := testToken()
	for _, in := range []string{tok, "  " + tok + "\n", "sudo cloudflared service install " + tok, "cloudflared tunnel run --token " + tok} {
		got, cmd, err := ParseTunnelToken(in)
		if err != nil || got != tok || cmd != (strings.TrimSpace(in) != tok) {
			t.Fatalf("%q: %q %v %v", in, got, cmd, err)
		}
	}
	for _, in := range []string{"", "hello", "eyJhIjoiMSJ9", "eyJ" + strings.Repeat("A", 60)} {
		if _, _, err := ParseTunnelToken(in); err == nil {
			t.Fatalf("%q accepted", in)
		}
	}
}

func TestCloudflare(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	// A stand-in for cloudflared: says it connected (echoing the token,
	// which must not reach the log), then waits.
	os.WriteFile(bin, []byte("#!/bin/sh\necho \"INF token $TUNNEL_TOKEN\" >&2\necho 'INF Registered tunnel connection connIndex=0' >&2\nsleep 30\n"), 0o755)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tok := testToken()
	c := &Cloudflare{Proxy: &Proxy{Addr: "127.0.0.1:0", URL: "https://sesame.example.com", Logger: slog.New(slog.DiscardHandler), Recheck: time.Hour}, Bin: bin, Token: tok}
	c.Proxy.Client = &http.Client{Timeout: 3 * time.Second, Transport: lazyRewrite{c.Proxy}}
	seen := make(chan Status, 50)
	c.Watch(func(s Status) { seen <- s })
	go c.Run(ctx, http.NotFoundHandler())
	var phases []Phase
	deadline := time.After(10 * time.Second)
	for {
		select {
		case s := <-seen:
			phases = append(phases, s.Phase)
			if !s.Cloudflare || s.Route != RouteCloudflare {
				t.Fatalf("status: %+v", s)
			}
			if s.Phase == PhaseReady {
				if phases[0] != PhaseTunnelStarting {
					t.Fatalf("phases: %v", phases)
				}
				log := strings.Join(c.Log(), "\n")
				if strings.Contains(log, tok) || !strings.Contains(log, "[token]") {
					t.Fatalf("token in log:\n%s", log)
				}
				return
			}
		case <-deadline:
			t.Fatalf("never ready: %v %+v", phases, c.Status())
		}
	}
}

// lazyRewrite sends probes to the proxy's listener, once it has one.
type lazyRewrite struct{ p *Proxy }

func (l lazyRewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	return rewrite{to: &url.URL{Scheme: "http", Host: l.p.Status().Listen}}.RoundTrip(r)
}

// Cloudflare refusing the token stops cloudflared (it would retry forever)
// and says so; any other exit is restarted.
func TestCloudflareRefusedToken(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	// What cloudflared really prints, then it would keep retrying.
	os.WriteFile(bin, []byte("#!/bin/sh\necho 'INF Starting tunnel tunnelID=x' >&2\necho '2026-11-29T22:58:44Z ERR Register tunnel error from server side error=\"Unauthorized: Invalid tunnel secret\" connIndex=0' >&2\nsleep 30\n"), 0o755)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Cloudflare{Proxy: &Proxy{Addr: "127.0.0.1:0", URL: "https://sesame.example.com", Logger: slog.New(slog.DiscardHandler)}, Bin: bin, Token: testToken()}
	seen := make(chan Status, 50)
	c.Watch(func(s Status) { seen <- s })
	go c.Run(ctx, http.NotFoundHandler())
	for {
		select {
		case s := <-seen:
			if s.Phase != PhaseTunnelStopped {
				continue
			}
			if s.Probe != ProbeBadToken || s.Detail != "Invalid tunnel secret" {
				t.Fatalf("status: %+v", s)
			}
			time.Sleep(2500 * time.Millisecond) // past the first restart's backoff
			if n := strings.Count(strings.Join(c.Log(), "\n"), "Starting cloudflared"); n != 1 {
				t.Fatalf("started %d times:\n%s", n, strings.Join(c.Log(), "\n"))
			}
			return
		case <-time.After(10 * time.Second):
			t.Fatalf("never stopped: %+v", c.Status())
		}
	}
}

func TestCloudflareRestarts(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cloudflared")
	os.WriteFile(bin, []byte("#!/bin/sh\necho 'ERR failed to dial to edge' >&2\nexit 1\n"), 0o755)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Cloudflare{Proxy: &Proxy{Addr: "127.0.0.1:0", URL: "https://sesame.example.com", Logger: slog.New(slog.DiscardHandler)}, Bin: bin, Token: testToken()}
	seen := make(chan Status, 50)
	c.Watch(func(s Status) { seen <- s })
	go c.Run(ctx, http.NotFoundHandler())
	stopped := 0
	for {
		select {
		case s := <-seen:
			if s.Phase == PhaseTunnelStopped {
				if !strings.Contains(s.Detail, "failed to dial to edge") || s.Probe == ProbeBadToken {
					t.Fatalf("status: %+v", s)
				}
				if stopped++; stopped == 2 {
					return // it was started again
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("not restarted: %+v", c.Status())
		}
	}
}
