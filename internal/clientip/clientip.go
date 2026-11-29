// Package clientip carries the real client address of an HTTP request and
// the route it arrived by.
//
// Behind Tailscale Funnel, http.Request.RemoteAddr is the Funnel relay; the
// listener stores the original client address (ipn.FunnelConn.Src) in the
// connection context with WithAddr, and the route with WithRoute.
package clientip

import (
	"context"
	"net"
	"net/http"
	"net/netip"
)

type ctxKey struct{}

type routeKey struct{}

// Route is how a connection reached Session Gate.
type Route string

const (
	RouteLocal   Route = "local"   // local development listener (default)
	RouteFunnel  Route = "funnel"  // from the public internet via Tailscale Funnel
	RouteTailnet Route = "tailnet" // from a device on the owner's tailnet
	RoutePublic  Route = "public"  // from the internet via the owner's own tunnel or proxy
)

// WithRoute returns ctx carrying the connection's route.
func WithRoute(ctx context.Context, r Route) context.Context {
	return context.WithValue(ctx, routeKey{}, r)
}

// RouteOf returns the route r arrived by.
func RouteOf(r *http.Request) Route {
	if v, ok := r.Context().Value(routeKey{}).(Route); ok {
		return v
	}
	return RouteLocal
}

// WithAddr returns ctx carrying addr as the client address.
func WithAddr(ctx context.Context, addr netip.Addr) context.Context {
	return context.WithValue(ctx, ctxKey{}, addr)
}

// FromRequest returns the client address of r: the one stored with WithAddr
// if any, otherwise the address from RemoteAddr. It returns the zero Addr if
// neither is known.
func FromRequest(r *http.Request) netip.Addr {
	if a, ok := r.Context().Value(ctxKey{}).(netip.Addr); ok {
		return a
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, _ := netip.ParseAddr(host)
	return a.Unmap()
}

// String formats a for logs ("unknown" if invalid).
func String(a netip.Addr) string {
	if !a.IsValid() {
		return "unknown"
	}
	return a.String()
}
