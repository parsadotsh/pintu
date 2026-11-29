// Package oauth makes Session Gate its own OAuth 2.1 authorization server
// for the Claude.ai connector, following the MCP authorization spec:
//
//   - discovery: protected resource metadata (RFC 9728) at the secret MCP
//     path, authorization server metadata (RFC 8414) at the origin root;
//   - clients: Client ID Metadata Documents first, Dynamic Client
//     Registration (RFC 7591) as a fallback; redirects only to Claude;
//   - authorization code flow with PKCE (S256 only) and the resource
//     indicator (RFC 8707);
//   - consent: the owner approves with a passkey in the browser, or with
//     Touch ID from the menu bar / setup page on the computer;
//   - short-lived opaque access tokens (memory only) bound to the MCP
//     resource, and rotating refresh tokens stored as hashes, with reuse
//     detection.
//
// OAuth only authenticates the connector. Every session still needs its
// own approval (package gate).
package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base32"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/icon"
	"github.com/parsadotsh/session-gate/internal/ratelimit"
	"github.com/parsadotsh/session-gate/internal/store"
	"github.com/parsadotsh/session-gate/internal/webapp"
)

//go:embed static
var staticFS embed.FS

// Scope is the only scope: access to the Session Gate MCP endpoint.
const Scope = "mcp"

// ClaudeRedirectURI is where Claude.ai receives authorization codes. No
// other redirect URI is accepted, so a code can only ever go to Claude.
const ClaudeRedirectURI = "https://claude.ai/api/mcp/auth_callback"

// DefaultCIMDHosts are the hosts allowed to serve Client ID Metadata
// Documents (subdomains included).
var DefaultCIMDHosts = []string{"claude.ai", "claude.com", "anthropic.com"}

// Passkeys runs passkey ceremonies (implemented by webapp.App).
type Passkeys interface {
	BeginAssertion(action, target string) (options any, ceremony string, err error)
	FinishAssertion(r *http.Request, ceremony, src string, allowed ...string) (action, target string, err error)
	HasPasskeys() bool
}

// Options configures the server.
type Options struct {
	DB     *store.DB
	Audit  *audit.Log
	Logger *slog.Logger
	// Origin is the public origin ("https://host"), "" while offline. It is
	// also the issuer.
	Origin func() string
	// Resource is the MCP endpoint URL (with its secret path), "" while
	// offline. Tokens are bound to it.
	Resource func() string
	// Enabled reports whether OAuth is the selected connector mode. When
	// it isn't, every OAuth endpoint answers 404.
	Enabled  func() bool
	Passkeys Passkeys
	// TouchID reports whether the owner can approve on the computer.
	TouchID func() bool

	RedirectURIs []string     // allowed redirect URIs (default: Claude's)
	CIMDHosts    []string     // allowed metadata document hosts (default: Claude/Anthropic)
	HTTPClient   *http.Client // fetches metadata documents (default: public addresses only)

	AccessTTL   time.Duration // access token lifetime (default 1 h)
	RefreshIdle time.Duration // a grant unused this long expires (default 30 days)
	RefreshMax  time.Duration // a grant expires this long after consent (default 90 days)

	Now      func() time.Time
	OnChange func() // pending requests or grants changed (tray, setup page)
}

// Server is the authorization server. It implements http.Handler for the
// paths in Paths.
type Server struct {
	opts Options

	mu       sync.Mutex
	authz    map[string]*Authorization // pending consent, by id
	codes    map[[32]byte]*authCode
	access   map[[32]byte]*accessToken
	grants   map[string]*Grant
	cimd     map[string]cachedDoc
	regLimit *ratelimit.Limiter
	reqLimit *ratelimit.Limiter
	ipLimit  *ratelimit.Limiter
	tokFail  *ratelimit.Lockout

	static http.Handler
	shared http.Handler
}

// Paths are the URL prefixes the server handles.
var Paths = []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/", "/oauth/"}

// New returns a server, loading persisted grants.
func New(opts Options) (*Server, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if len(opts.RedirectURIs) == 0 {
		opts.RedirectURIs = []string{ClaudeRedirectURI}
	}
	if opts.CIMDHosts == nil {
		opts.CIMDHosts = DefaultCIMDHosts
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = publicOnlyClient()
	}
	if opts.AccessTTL == 0 {
		opts.AccessTTL = time.Hour
	}
	if opts.RefreshIdle == 0 {
		opts.RefreshIdle = 30 * 24 * time.Hour
	}
	if opts.RefreshMax == 0 {
		opts.RefreshMax = 90 * 24 * time.Hour
	}
	if opts.TouchID == nil {
		opts.TouchID = func() bool { return false }
	}
	sub, _ := fs.Sub(staticFS, "static")
	s := &Server{
		opts:     opts,
		authz:    map[string]*Authorization{},
		codes:    map[[32]byte]*authCode{},
		access:   map[[32]byte]*accessToken{},
		grants:   map[string]*Grant{},
		cimd:     map[string]cachedDoc{},
		regLimit: ratelimit.NewLimiter(10.0/3600, 10, opts.Now),
		reqLimit: ratelimit.NewLimiter(20.0/3600, 10, opts.Now),
		ipLimit:  ratelimit.NewLimiter(5, 30, opts.Now),
		tokFail: ratelimit.NewLockout(ratelimit.LockoutPolicy{
			MaxFailures: 20, Window: 10 * time.Minute, BaseLock: time.Minute, MaxLock: time.Hour,
		}, opts.Now),
		static: http.FileServerFS(sub),
		shared: http.FileServerFS(webapp.Static()),
	}
	grants, err := store.List[Grant](opts.DB, store.KindGrant)
	if err != nil {
		return nil, err
	}
	for id, g := range grants {
		g := g
		s.grants[id] = &g
	}
	return s, nil
}

func (s *Server) changed() {
	if s.opts.OnChange != nil {
		go s.opts.OnChange()
	}
}

func (s *Server) issuer() string { return strings.TrimSuffix(s.opts.Origin(), "/") }

// ResourceMetadataURL is the RFC 9728 metadata URL for the MCP resource.
func (s *Server) ResourceMetadataURL() string {
	res := s.opts.Resource()
	u, err := url.Parse(res)
	if err != nil || res == "" {
		return ""
	}
	return s.issuer() + "/.well-known/oauth-protected-resource" + u.Path
}

// Challenge returns the WWW-Authenticate value for an unauthenticated (or,
// with invalid set, wrongly authenticated) request to the MCP endpoint.
func (s *Server) Challenge(invalid bool) string {
	v := `Bearer resource_metadata="` + s.ResourceMetadataURL() + `", scope="` + Scope + `"`
	if invalid {
		v += `, error="invalid_token", error_description="The access token is invalid or expired."`
	}
	return v
}

// ServeHTTP routes the OAuth endpoints.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.opts.Enabled() {
		http.NotFound(w, r)
		return
	}
	setSecurityHeaders(w.Header())
	if s.opts.Origin() == "" || s.opts.Resource() == "" {
		writeOAuthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Session Gate is not online yet.")
		return
	}
	if !s.ipLimit.Allow(clientip.String(clientip.FromRequest(r))) {
		w.Header().Set("Retry-After", "2")
		writeOAuthError(w, http.StatusTooManyRequests, "slow_down", "Too many requests.")
		return
	}
	p := r.URL.Path
	switch {
	case p == "/.well-known/oauth-authorization-server":
		s.serveASMetadata(w, r)
	case strings.HasPrefix(p, "/.well-known/oauth-protected-resource/"):
		s.servePRM(w, r)
	case p == "/oauth/register" && r.Method == http.MethodPost:
		s.handleRegister(w, r)
	case p == "/oauth/authorize" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		s.handleAuthorize(w, r)
	case p == "/oauth/token" && r.Method == http.MethodPost:
		s.handleToken(w, r)
	case p == "/oauth/revoke" && r.Method == http.MethodPost:
		s.handleRevoke(w, r)
	case strings.HasPrefix(p, "/oauth/consent/"):
		s.handleConsent(w, r, strings.TrimPrefix(p, "/oauth/consent/"))
	case p == "/oauth/consent.js" || p == "/oauth/webauthn.js" || p == "/oauth/app.css" || p == "/oauth/icon.png":
		s.serveAsset(w, r, strings.TrimPrefix(p, "/oauth/"))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveASMetadata(w http.ResponseWriter, r *http.Request) {
	iss := s.issuer()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/oauth/authorize",
		"token_endpoint":                                 iss + "/oauth/token",
		"registration_endpoint":                          iss + "/oauth/register",
		"revocation_endpoint":                            iss + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none", "client_secret_post", "client_secret_basic"},
		"revocation_endpoint_auth_methods_supported":     []string{"none", "client_secret_post", "client_secret_basic"},
		"scopes_supported":                               []string{Scope},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// servePRM serves protected resource metadata, only at the path derived
// from the secret MCP path (so the secret isn't disclosed anywhere else).
func (s *Server) servePRM(w http.ResponseWriter, r *http.Request) {
	want := s.ResourceMetadataURL()
	u, _ := url.Parse(want)
	if u == nil || r.URL.Path != u.Path {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.opts.Resource(),
		"authorization_servers":    []string{s.issuer()},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{Scope},
		"resource_name":            "Session Gate",
	})
}

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, name string) {
	w.Header().Set("Cache-Control", "no-cache")
	switch name {
	case "icon.png":
		w.Header().Set("Content-Type", "image/png")
		w.Write(icon.AppPNG(128))
	case "app.css", "webauthn.js":
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + name
		s.shared.ServeHTTP(w, r2)
	default:
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + name
		s.static.ServeHTTP(w, r2)
	}
}

// ---- helpers ----

func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
		"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// writeOAuthError writes an RFC 6749 §5.2 error response.
func writeOAuthError(w http.ResponseWriter, code int, errCode, desc string) {
	writeJSON(w, code, map[string]string{"error": errCode, "error_description": desc})
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func randomToken(prefix string, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + strings.ToLower(b32.EncodeToString(b))
}

func hash(s string) [32]byte { return sha256.Sum256([]byte(s)) }
