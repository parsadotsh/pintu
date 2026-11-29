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
