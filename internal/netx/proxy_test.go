package netx

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCheckURL(t *testing.T) {
	good := map[string]string{
		"https://sesame.example.com":      "https://sesame.example.com",
		"sesame.example.com":              "https://sesame.example.com",
		"https://Sesame.Example.com/":     "https://sesame.example.com",
		"https://sesame.example.com:8443": "https://sesame.example.com:8443",
	}
	for in, want := range good {
		got, err := CheckURL(in)
		if err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"http://sesame.example.com", "https://sesame.example.com/mcp", "https://1.2.3.4", "https://localhost",
		"https://sesame", "https://user:pw@sesame.example.com", "", "https://sesame.example.com/?x=1"} {
		if _, err := CheckURL(in); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
}

// proxyTo returns a client that sends every request for any host to addr
// (standing in for DNS and a tunnel).
func proxyTo(addr string, scheme string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
}

func TestProbe(t *testing.T) {
	p := &Proxy{Addr: "127.0.0.1:0", Logger: slog.New(slog.DiscardHandler)}
	sesame := httptest.NewServer(p.Handler(http.NotFoundHandler()))
	defer sesame.Close()

	// A plain-HTTP stand-in for the tunnel: the client speaks http to it.
	plain := func(target http.Handler) *http.Client {
		srv := httptest.NewServer(target)
		t.Cleanup(srv.Close)
		u, _ := url.Parse(srv.URL)
		return &http.Client{Timeout: 5 * time.Second, Transport: rewrite{to: u}}
	}
	fwd := func(w http.ResponseWriter, r *http.Request) {
		resp, err := http.Get(sesame.URL + r.URL.Path)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Cf-Ray", "abc-LHR")
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}

	p.Client = plain(http.HandlerFunc(fwd))
	if r := p.Probe(context.Background(), "https://sesame.example.com"); !r.OK() || !r.Cloudflare {
		t.Fatalf("through a working tunnel: %+v", r)
	}
	p.Client = plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }))
	if r := p.Probe(context.Background(), "https://sesame.example.com"); r.Code != ProbeUpstream {
		t.Fatalf("502: %+v", r)
	}
	p.Client = plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html>ngrok: You are about to visit</html>")
	}))
	if r := p.Probe(context.Background(), "https://sesame.example.com"); r.Code != ProbeElsewhere || !strings.Contains(r.Detail, "ngrok") {
		t.Fatalf("interstitial: %+v", r)
	}
	// A different Sesame (or a replay) doesn't count: the nonce must match.
	p.Client = plain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"sesame":"probe","nonce":"x"}`) }))
	if r := p.Probe(context.Background(), "https://sesame.example.com"); r.Code != ProbeElsewhere {
		t.Fatalf("wrong nonce: %+v", r)
	}
	// Nothing listening.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	p.Client = proxyTo(dead, "https")
	if r := p.Probe(context.Background(), "https://sesame.example.com"); r.Code != ProbeConnect {
		t.Fatalf("refused: %+v", r)
	}
	// A self-signed certificate.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(fwd))
	defer tlsSrv.Close()
	p.Client = proxyTo(strings.TrimPrefix(tlsSrv.URL, "https://"), "https")
	if r := p.Probe(context.Background(), "https://sesame.example.com"); r.Code != ProbeTLS {
		t.Fatalf("bad certificate: %+v", r)
	}
	if r := p.Probe(context.Background(), "http://sesame.example.com"); r.Code != ProbeBadURL {
		t.Fatalf("http: %+v", r)
	}
	// Used nonces don't answer again.
	if resp, _ := http.Get(sesame.URL + ProbePath + "x"); resp.StatusCode != 404 {
		t.Fatalf("unknown nonce answered %d", resp.StatusCode)
	}
}

type rewrite struct{ to *url.URL }

func (rw rewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = rw.to.Scheme, rw.to.Host
	return http.DefaultTransport.RoundTrip(r)
}

func TestForwardedFor(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("X-Forwarded-For", "10.0.0.1, 160.79.104.10")
	if a := forwardedFor(r); a.String() != "160.79.104.10" {
		t.Fatalf("xff: %v", a)
	}
	r.Header.Set("CF-Connecting-IP", "153.61.208.7")
	if a := forwardedFor(r); a.String() != "153.61.208.7" {
		t.Fatalf("cf: %v", a)
	}
	r.RemoteAddr = "203.0.113.9:5555" // not from this computer: ignored
	if a := forwardedFor(r); a.IsValid() {
		t.Fatalf("trusted a remote header: %v", a)
	}
}

func TestProxyRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &Proxy{Addr: "127.0.0.1:0", Logger: slog.New(slog.DiscardHandler), Recheck: time.Hour, Settle: 300 * time.Millisecond, Retry: 50 * time.Millisecond}
	statuses := make(chan Status, 20)
	p.Watch(func(s Status) { statuses <- s })
	go p.Run(ctx, http.NotFoundHandler())
	wait := func(ph Phase) Status {
		t.Helper()
		for {
			select {
			case s := <-statuses:
				if s.Phase == ph {
					return s
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("never reached %s (now %+v)", ph, p.Status())
			}
		}
	}
	wait(PhaseNeedsURL)
	p.Client = &http.Client{Transport: rewrite{to: &url.URL{Scheme: "http", Host: "127.0.0.1:1"}}, Timeout: 2 * time.Second}
	p.SetURL("https://sesame.example.com")
	s := wait(PhaseUnreachable)
	if s.Probe != ProbeConnect || s.Origin != "https://sesame.example.com" || s.Route != RouteProxy {
		t.Fatalf("unreachable: %+v", s)
	}

	// Port already taken.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	q := &Proxy{Addr: ln.Addr().String(), Logger: slog.New(slog.DiscardHandler)}
	if err := q.Run(ctx, http.NotFoundHandler()); err == nil || q.Status().Probe != ProbeListen {
		t.Fatalf("port in use: %v %+v", err, q.Status())
	}
}

// A new address gets time to settle (a new Cloudflare tunnel fails its
// first checks for a few seconds), and one failed check while online
// doesn't flip the status.
func TestProxySettles(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &Proxy{Addr: "127.0.0.1:0", Logger: slog.New(slog.DiscardHandler), Recheck: 100 * time.Millisecond, Settle: 2 * time.Second, Retry: 50 * time.Millisecond}
	var mu sync.Mutex
	fail := 5 // the next checks that fail
	p.Client = &http.Client{Timeout: 2 * time.Second, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		f := fail > 0
		if f {
			fail--
		}
		mu.Unlock()
		if f {
			return &http.Response{StatusCode: 530, Header: http.Header{"Cf-Ray": {"x"}}, Body: io.NopCloser(strings.NewReader("error 1033")), Request: r}, nil
		}
		r2 := r.Clone(r.Context())
		r2.URL.Scheme, r2.URL.Host = "http", p.Status().Listen
		return http.DefaultTransport.RoundTrip(r2)
	})}
	var seenMu sync.Mutex
	var seen []Phase
	unreachable := func() bool { seenMu.Lock(); defer seenMu.Unlock(); return slices.Contains(seen, PhaseUnreachable) }
	statuses := make(chan Status, 100)
	p.Watch(func(s Status) {
		seenMu.Lock()
		if len(seen) == 0 || seen[len(seen)-1] != s.Phase {
			seen = append(seen, s.Phase)
		}
		seenMu.Unlock()
		statuses <- s
	})
	p.URL = "https://sesame.example.com"
	go p.Run(ctx, http.NotFoundHandler())
	waitFor := func(ph Phase) {
		t.Helper()
		for {
			select {
			case s := <-statuses:
				if s.Phase == ph {
					return
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("never reached %s", ph)
			}
		}
	}
	waitFor(PhaseReady)
	if unreachable() {
		t.Fatal("settling showed unreachable")
	}
	// A blip: one failed recheck, then fine again.
	mu.Lock()
	fail = 1
	mu.Unlock()
	time.Sleep(500 * time.Millisecond)
	if unreachable() {
		t.Fatal("a blip showed unreachable")
	}
	// A real outage does show, after the quiet retries.
	mu.Lock()
	fail = 1000
	mu.Unlock()
	waitFor(PhaseUnreachable)
	if s := p.Status(); s.Probe != ProbeUpstream || !s.Cloudflare {
		t.Fatalf("outage: %+v", s)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSwitch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a := &Proxy{Addr: "127.0.0.1:0", Logger: slog.New(slog.DiscardHandler), Recheck: time.Hour}
	sw := NewSwitch(a)
	seen := make(chan Status, 20)
	sw.Watch(func(s Status) { seen <- s })
	ran := make(chan error, 1)
	go func() { ran <- sw.Run(ctx, http.NotFoundHandler()) }()
	for s := range seen {
		if s.Phase == PhaseNeedsURL {
			break
		}
	}
	b := &Local{Addr: "127.0.0.1:0", Logger: slog.New(slog.DiscardHandler)}
	sw.Use(b)
	for s := range seen {
		if s.Phase == PhaseReady && s.Local {
			break
		}
	}
	if sw.Current() != Network(b) || sw.Status().Route == RouteProxy {
		t.Fatalf("switch: %+v", sw.Status())
	}
	cancel()
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return")
	}
}
