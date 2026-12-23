package oauth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/store"
)

// Client is an OAuth client: either identified by a Client ID Metadata
// Document URL (Kind "cimd", not stored) or registered dynamically (Kind
// "dcr", stored).
type Client struct {
	ID           string    `json:"client_id"`
	Name         string    `json:"client_name"`
	RedirectURIs []string  `json:"redirect_uris"`
	AuthMethod   string    `json:"token_endpoint_auth_method"`
	SecretHash   []byte    `json:"secret_hash,omitempty"` // confidential DCR clients only
	Kind         string    `json:"kind"`
	CreatedAt    time.Time `json:"created_at"`
}

// DisplayName is how the client is shown to the owner.
func (c Client) DisplayName() string {
	if h := c.host(); h != "" {
		return c.label() + " (" + h + ")"
	}
	return c.label()
}

// label is the client's name alone ("Claude"), for buttons and messages;
// DisplayName adds the verified domain.
func (c Client) label() string {
	if c.Name != "" {
		return c.Name
	}
	if len(c.RedirectURIs) > 0 {
		if u, err := url.Parse(c.RedirectURIs[0]); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	return "Unnamed client"
}

// host is the domain that vouches for a metadata-document client (its
// client_id URL's host), or "" for a registered one.
func (c Client) host() string {
	if c.Kind == "cimd" {
		if u, err := url.Parse(c.ID); err == nil {
			return u.Hostname()
		}
	}
	return ""
}

var errUnknownClient = errors.New("unknown client_id")

// resolveClient finds a registered client or fetches a metadata document.
func (s *Server) resolveClient(ctx context.Context, id string) (Client, error) {
	if strings.HasPrefix(id, "https://") {
		return s.fetchCIMD(ctx, id)
	}
	var c Client
	if err := s.opts.DB.Get(store.KindClient, id, &c); err != nil {
		return Client{}, errUnknownClient
	}
	return c, nil
}

// authenticateClient checks the client credentials of a token or
// revocation request. Public clients send only client_id.
func (s *Server) authenticateClient(r *http.Request) (Client, error) {
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id == "" {
		return Client{}, errors.New("client_id is missing")
	}
	c, err := s.resolveClient(r.Context(), id)
	if err != nil {
		return Client{}, err
	}
	switch {
	case len(c.SecretHash) == 0 && secret == "":
		return c, nil
	case len(c.SecretHash) == 0:
		return Client{}, errors.New("this client has no secret")
	default:
		h := hash(secret)
		if subtle.ConstantTimeCompare(h[:], c.SecretHash) != 1 {
			return Client{}, errors.New("wrong client secret")
		}
		return c, nil
	}
}

// ---- Client ID Metadata Documents ----

type cachedDoc struct {
	client  Client
	err     error
	expires time.Time
}

const (
	cimdTimeout  = 5 * time.Second
	cimdMaxBytes = 64 << 10
	cimdCacheTTL = 10 * time.Minute
)

func (s *Server) cimdHostAllowed(host string) bool {
	if len(s.opts.CIMDHosts) == 0 {
		return true
	}
	host = strings.ToLower(host)
	for _, h := range s.opts.CIMDHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

func (s *Server) fetchCIMD(ctx context.Context, id string) (Client, error) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Path == "" || u.Path == "/" {
		return Client{}, errors.New("client_id is not a valid client metadata URL")
	}
	if !s.cimdHostAllowed(u.Hostname()) {
		return Client{}, fmt.Errorf("client metadata from %s is not accepted", u.Hostname())
	}
	now := s.opts.Now()
	s.mu.Lock()
	if c, ok := s.cimd[id]; ok && now.Before(c.expires) {
		s.mu.Unlock()
		return c.client, c.err
	}
	s.mu.Unlock()

	c, err := s.downloadCIMD(ctx, id)
	s.mu.Lock()
	if len(s.cimd) > 100 {
		clear(s.cimd)
	}
	ttl := cimdCacheTTL
	if err != nil {
		ttl = time.Minute
	}
	s.cimd[id] = cachedDoc{client: c, err: err, expires: now.Add(ttl)}
	s.mu.Unlock()
	return c, err
}

func (s *Server) downloadCIMD(ctx context.Context, id string) (Client, error) {
	ctx, cancel := context.WithTimeout(ctx, cimdTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := s.opts.HTTPClient.Do(req)
	if err != nil {
		return Client{}, fmt.Errorf("fetching client metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Client{}, fmt.Errorf("fetching client metadata: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, cimdMaxBytes+1))
	if err != nil || len(body) > cimdMaxBytes {
		return Client{}, errors.New("client metadata document is too large or unreadable")
	}
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
		GrantTypes   []string `json:"grant_types"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return Client{}, errors.New("client metadata document is not valid JSON")
	}
	if doc.ClientID != id {
		return Client{}, errors.New("client metadata document's client_id does not match its URL")
	}
	if doc.AuthMethod != "" && doc.AuthMethod != "none" {
		return Client{}, fmt.Errorf("client authentication %q is not supported for metadata-document clients", doc.AuthMethod)
	}
	redirects, err := s.checkRedirects(doc.RedirectURIs)
	if err != nil {
		return Client{}, err
	}
	return Client{ID: id, Name: cleanName(doc.ClientName), RedirectURIs: redirects, AuthMethod: "none", Kind: "cimd"}, nil
}

// redirectAllowed checks whether raw is an acceptable OAuth 2.1 redirect URI.
// When Options.RedirectURIs is set, only exact matches are allowed; otherwise
// any https:// URI or loopback http:// URI (RFC 8252 §7.3) without userinfo
// or fragment is accepted.
func (s *Server) redirectAllowed(raw string) bool {
	if len(s.opts.RedirectURIs) > 0 {
		return slices.Contains(s.opts.RedirectURIs, raw)
	}
	return validRedirectURI(raw)
}

func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		h := strings.ToLower(u.Hostname())
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	default:
		return false
	}
}

// checkRedirects keeps the allowed redirect URIs and rejects the list if
// none is allowed.
func (s *Server) checkRedirects(uris []string) ([]string, error) {
	var ok []string
	for _, u := range uris {
		if s.redirectAllowed(u) {
			ok = append(ok, u)
		}
	}
	if len(ok) == 0 {
		if len(s.opts.RedirectURIs) > 0 {
			return nil, fmt.Errorf("redirect_uris must include %s", strings.Join(s.opts.RedirectURIs, " or "))
		}
		return nil, errors.New("redirect_uris must be https:// or loopback http:// URLs")
	}
	return ok, nil
}

func cleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80]) + "…"
	}
	return s
}

// publicOnlyClient fetches metadata documents but refuses to connect to
// loopback, private or link-local addresses, whatever DNS says.
func publicOnlyClient() *http.Client {
	d := &net.Dialer{
		Timeout: cimdTimeout,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			a, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			a = a.Unmap()
			if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified() || a.IsMulticast() ||
				netip.MustParsePrefix("100.64.0.0/10").Contains(a) {
				return fmt.Errorf("refusing to connect to %s", a)
			}
			return nil
		},
	}
	return &http.Client{
		Timeout:   cimdTimeout,
		Transport: &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: cimdTimeout, Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("client metadata must not redirect")
		},
	}
}

// ---- Dynamic Client Registration (RFC 7591) ----

const (
	maxClients      = 50
	maxRedirectURIs = 20
)

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !s.regLimit.Allow("") {
		w.Header().Set("Retry-After", "60")
		writeOAuthError(w, http.StatusTooManyRequests, "slow_down", "Too many client registrations. Try again later.")
		return
	}
	var req struct {
		RedirectURIs  []string `json:"redirect_uris"`
		ClientName    string   `json:"client_name"`
		AuthMethod    string   `json:"token_endpoint_auth_method"`
		GrantTypes    []string `json:"grant_types"`
		ResponseTypes []string `json:"response_types"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "The request body must be client metadata JSON.")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURIs {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Provide between 1 and 20 redirect_uris.")
		return
	}
	redirects, err := s.checkRedirects(req.RedirectURIs)
	if err != nil || len(redirects) != len(req.RedirectURIs) {
		msg := "Redirect URIs must be https:// or loopback http:// URLs."
		if len(s.opts.RedirectURIs) > 0 {
			msg = fmt.Sprintf("Only %s is allowed as a redirect URI.", strings.Join(s.opts.RedirectURIs, ", "))
		}
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", msg)
		return
	}
	for _, g := range req.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported grant type "+g+".")
			return
		}
	}
	for _, rt := range req.ResponseTypes {
		if rt != "code" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported response type "+rt+".")
			return
		}
	}
	method := req.AuthMethod
	if method == "" {
		method = "client_secret_basic" // RFC 7591 default
	}
	switch method {
	case "none", "client_secret_post", "client_secret_basic":
	default:
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported token_endpoint_auth_method "+method+".")
		return
	}

	now := s.opts.Now()
	c := Client{ID: randomToken("sgc_", 16), Name: cleanName(req.ClientName), RedirectURIs: redirects, AuthMethod: method, Kind: "dcr", CreatedAt: now}
	var secret string
	if method != "none" {
		secret = randomToken("sgcs_", 32)
		h := hash(secret)
		c.SecretHash = h[:]
	}
	if err := s.pruneClients(); err != nil {
		s.opts.Logger.Warn("pruning OAuth clients", "err", err)
	}
	if err := s.opts.DB.Put(store.KindClient, c.ID, c); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not save the client.")
		return
	}
	s.opts.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeOK, Source: clientip.String(clientip.FromRequest(r)),
		Summary: "OAuth client registered: " + c.DisplayName()})
	resp := map[string]any{
		"client_id":                  c.ID,
		"client_id_issued_at":        now.Unix(),
		"client_name":                c.Name,
		"redirect_uris":              c.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": method,
	}
	if secret != "" {
		resp["client_secret"] = secret
		resp["client_secret_expires_at"] = 0
	}
	writeJSON(w, http.StatusCreated, resp)
}

// pruneClients keeps the number of registered clients bounded, removing
// the oldest clients that no grant uses.
func (s *Server) pruneClients() error {
	clients, err := store.List[Client](s.opts.DB, store.KindClient)
	if err != nil || len(clients) < maxClients {
		return err
	}
	inUse := map[string]bool{}
	s.mu.Lock()
	for _, g := range s.grants {
		inUse[g.ClientID] = true
	}
	s.mu.Unlock()
	var candidates []Client
	for _, c := range clients {
		if !inUse[c.ID] {
			candidates = append(candidates, c)
		}
	}
	slices.SortFunc(candidates, func(a, b Client) int { return a.CreatedAt.Compare(b.CreatedAt) })
	for i := 0; i < len(candidates) && len(clients)-i >= maxClients; i++ {
		if err := s.opts.DB.Delete(store.KindClient, candidates[i].ID); err != nil {
			return err
		}
	}
	return nil
}
