package netx

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"testing"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"

	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/store"
)

func TestStateStore(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "db"), store.Keys{Master: store.NewKey(), TailscaleState: store.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := stateStore{db}
	if _, err := s.ReadState("_machinekey"); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Fatalf("missing key: %v", err)
	}
	if err := s.WriteState("_machinekey", []byte("k")); err != nil {
		t.Fatal(err)
	}
	if b, err := s.ReadState("_machinekey"); err != nil || string(b) != "k" {
		t.Fatalf("%q %v", b, err)
	}
	s.WriteState("_machinekey", nil)
	if _, err := s.ReadState("_machinekey"); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Fatalf("after delete: %v", err)
	}
}

// The real client address of a Funnel connection must reach handlers; the
// relay's address (RemoteAddr) must not be mistaken for it.
func TestFunnelConnContext(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	src := netip.MustParseAddrPort("160.79.104.10:51234")
	fc := &ipn.FunnelConn{Conn: a, Src: src}
	ctx := funnelConnContext(context.Background(), tls.Server(fc, &tls.Config{}))
	r, _ := http.NewRequestWithContext(ctx, "GET", "/", nil)
	r.RemoteAddr = "100.100.1.1:443" // the relay
	if got := clientip.FromRequest(r); got != src.Addr() {
		t.Fatalf("client ip %v, want %v", got, src.Addr())
	}
	if clientip.RouteOf(r) != clientip.RouteFunnel {
		t.Fatalf("route %v", clientip.RouteOf(r))
	}

	// Tailnet connections (plain TLS) use RemoteAddr: the tailnet peer.
	ctx = funnelConnContext(context.Background(), tls.Server(a, &tls.Config{}))
	r, _ = http.NewRequestWithContext(ctx, "GET", "/", nil)
	r.RemoteAddr = "100.101.102.103:5000"
	if got := clientip.FromRequest(r); got.String() != "100.101.102.103" || clientip.RouteOf(r) != clientip.RouteTailnet {
		t.Fatalf("tailnet: ip %v route %v", got, clientip.RouteOf(r))
	}
}

func TestEvaluate(t *testing.T) {
	self := func(caps ...tailcfg.NodeCapability) *ipnstate.PeerStatus {
		cm := tailcfg.NodeCapMap{}
		for _, c := range caps {
			cm[c] = nil
		}
		return &ipnstate.PeerStatus{DNSName: "maple-4821.tail1234.ts.net.", UserID: 7, CapMap: cm}
	}
	running := func(magic bool, certs []string, ps *ipnstate.PeerStatus) *ipnstate.Status {
		return &ipnstate.Status{
			BackendState:   ipn.Running.String(),
			Self:           ps,
			CertDomains:    certs,
			CurrentTailnet: &ipnstate.TailnetStatus{MagicDNSEnabled: magic, MagicDNSSuffix: "tail1234.ts.net"},
			User:           map[tailcfg.UserID]tailcfg.UserProfile{7: {LoginName: "owner@example.com"}},
		}
	}
	funnelPorts := tailcfg.NodeCapability("https://tailscale.com/cap/funnel-ports?ports=443,8443,10000")
	certs := []string{"maple-4821.tail1234.ts.net"}

	cases := []struct {
		name  string
		st    *ipnstate.Status
		phase Phase
		ready bool
		check Checks
	}{
		{"nil", nil, PhaseStarting, false, Checks{}},
		{"login", &ipnstate.Status{BackendState: ipn.NeedsLogin.String(), AuthURL: "https://login.tailscale.com/a/x"}, PhaseNeedsLogin, false, Checks{}},
		{"login link not yet known", &ipnstate.Status{BackendState: ipn.NeedsLogin.String()}, PhaseStarting, false, Checks{}},
		{"machine auth", &ipnstate.Status{BackendState: ipn.NeedsMachineAuth.String()}, PhaseNeedsApproval, false, Checks{}},
		{"starting", &ipnstate.Status{BackendState: ipn.Starting.String()}, PhaseConnecting, false, Checks{}},
		// Everything missing at once: all of it is reported together.
		{"nothing enabled", running(false, nil, self()), PhaseNeedsFunnel, false, Checks{}},
		{"magicdns only", running(true, nil, self()), PhaseNeedsFunnel, false, Checks{MagicDNS: true}},
		{"https but no funnel", running(true, certs, self(tailcfg.CapabilityHTTPS)), PhaseNeedsFunnel, false, Checks{MagicDNS: true, HTTPS: true}},
		{"funnel attr but no https", running(true, nil, self(tailcfg.NodeAttrFunnel, funnelPorts)), PhaseNeedsFunnel, false, Checks{MagicDNS: true}},
		{"funnel without port 443", running(true, certs, self(tailcfg.CapabilityHTTPS, tailcfg.NodeAttrFunnel)), PhaseNeedsFunnel, false, Checks{MagicDNS: true, HTTPS: true}},
		{"all set", running(true, certs, self(tailcfg.CapabilityHTTPS, tailcfg.NodeAttrFunnel, funnelPorts)), PhaseCertificate, true, Checks{MagicDNS: true, HTTPS: true, Funnel: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, ready := Evaluate(c.st)
			if s.Phase != c.phase || ready != c.ready || s.Checks != c.check {
				t.Fatalf("got phase %s ready %v checks %+v; want %s %v %+v", s.Phase, ready, s.Checks, c.phase, c.ready, c.check)
			}
			if c.phase == PhaseNeedsLogin && s.LoginURL == "" {
				t.Fatal("login URL missing")
			}
			if s.Phase == PhaseNeedsFunnel || s.Phase == PhaseCertificate {
				if s.Account != "owner@example.com" || s.Machine != "maple-4821" || s.Tailnet != "tail1234.ts.net" {
					t.Fatalf("details: %+v", s)
				}
			}
			if ready && s.Origin != "https://maple-4821.tail1234.ts.net" {
				t.Fatalf("origin %q", s.Origin)
			}
		})
	}
}
