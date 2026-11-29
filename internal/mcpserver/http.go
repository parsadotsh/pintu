package mcpserver

import (
	"crypto/subtle"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/clientip"
)

// sourceHeader carries the verified client address from the HTTP layer to
// tool handlers (via mcp.RequestExtra.Header). Any client-supplied value is
// removed first.
const sourceHeader = "X-Session-Gate-Source"

// PathPrefix is where the MCP endpoint lives: PathPrefix + <secret>.
const PathPrefix = "/mcp/"

// ServeHTTP applies, in order: IP allowlist, secret path, rate limits,
// connector key; then hands the request to the MCP handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	src := clientip.FromRequest(r)
	if s.opts.Allowlist != nil && !allowed(s.opts.Allowlist, src) {
		s.opts.Logger.Debug("mcp: source not in allowlist", "source", clientip.String(src))
		http.NotFound(w, r)
		return
	}
	creds := s.opts.Credentials()
	if !pathOK(r.URL.Path, creds.PathSecret) {
		http.NotFound(w, r)
		return
	}
	s.opts.Logger.Debug("mcp request", "source", clientip.String(src), "relay", r.RemoteAddr, "method", r.Method)

	ipKey := clientip.String(src)
	if !s.globalLimit.Allow("") || !s.ipLimit.Allow(ipKey) {
		tooMany(w, time.Second)
		return
	}

	switch creds.Mode {
	case ModeURL:
		// The secret path is the only connector credential.
	case ModeOAuth:
		if !s.checkLockout(w, ipKey) {
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(tok) == "" {
			// Not a failure: this is how Claude discovers that it must sign in.
			w.Header().Set("WWW-Authenticate", s.opts.OAuth.Challenge(false))
			http.Error(w, "Session Gate: sign-in required.", http.StatusUnauthorized)
			return
		}
		if _, err := s.opts.OAuth.Verify(strings.TrimSpace(tok)); err != nil {
			s.authFailed(ipKey, "MCP request with an invalid or expired OAuth access token")
			w.Header().Set("WWW-Authenticate", s.opts.OAuth.Challenge(true))
			http.Error(w, "Session Gate: the access token is invalid or expired.", http.StatusUnauthorized)
			return
		}
		s.keyLockout.Succeed("ip:" + ipKey)
	default: // ModeKey
		if !s.checkLockout(w, ipKey) {
			return
		}
		if !keyMatches(r, creds.Key) {
			s.authFailed(ipKey, "MCP request with a missing or wrong connector key")
			// 403 rather than 401: in key mode a 401 would make Claude.ai
			// start an OAuth sign-in that can't succeed.
			http.Error(w, "Session Gate: missing or wrong connector key. Check the connector's request header against the key shown in Session Gate's setup page.", http.StatusForbidden)
			return
		}
		s.keyLockout.Succeed("ip:" + ipKey)
	}

	s.lastSeen.Store(s.opts.Now().UnixNano())
	r.Header.Del(sourceHeader)
	r.Header.Set(sourceHeader, ipKey)
	s.mcpHandler.ServeHTTP(w, r)
}

// checkLockout rejects requests from a source (or everyone) locked out after
// too many authentication failures.
func (s *Server) checkLockout(w http.ResponseWriter, ipKey string) bool {
	for _, k := range []string{"ip:" + ipKey, "global"} {
		if ok, retry := s.keyLockout.Check(k); !ok {
			tooMany(w, retry)
			return false
		}
	}
	return true
}

func (s *Server) authFailed(ipKey, summary string) {
	locked := s.keyLockout.Fail("ip:" + ipKey)
	locked = s.keyLockout.Fail("global") || locked
	s.opts.Audit.Record(audit.Entry{Event: audit.EventAuthFailed, Outcome: audit.OutcomeDenied, Source: ipKey, Summary: summary})
	if locked {
		s.opts.Audit.Record(audit.Entry{Event: audit.EventLockout, Outcome: audit.OutcomeDenied, Source: ipKey,
			Summary: "Too many failed connector authentications; MCP access temporarily locked"})
	}
}

func pathOK(p, secret string) bool {
	rest, ok := strings.CutPrefix(p, PathPrefix)
	if !ok || secret == "" {
		return false
	}
	rest = strings.TrimSuffix(rest, "/")
	return subtle.ConstantTimeCompare([]byte(rest), []byte(secret)) == 1
}

// keyMatches accepts "Authorization: Bearer <key>" or "X-API-Key: <key>"
// (the header names Claude.ai's custom connector dialog allows).
func keyMatches(r *http.Request, key string) bool {
	var got string
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		got = v
	} else {
		got = r.Header.Get("X-API-Key")
	}
	got = strings.TrimSpace(got)
	return key != "" && subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}

func allowed(list []netip.Prefix, a netip.Addr) bool {
	if !a.IsValid() {
		return false
	}
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func tooMany(w http.ResponseWriter, retry time.Duration) {
	w.Header().Set("Retry-After", fmt.Sprint(int(math.Ceil(retry.Seconds()))))
	http.Error(w, "Session Gate: too many requests, slow down.", http.StatusTooManyRequests)
}
