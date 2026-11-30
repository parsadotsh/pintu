package oauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/store"
)

const (
	codeTTL         = time.Minute
	usedCodeMemory  = 10 * time.Minute // remember redeemed codes to detect replays
	refreshGrace    = time.Minute      // a just-rotated refresh token may be retried once lost
	maxUsedRefresh  = 10
	lastUsedPersist = 5 * time.Minute
)

type authCode struct {
	clientID, clientName, clientLabel, redirectURI, challenge, resource, approvedVia string
	expires                                                                          time.Time
	used                                                                             bool
	replace                                                                          bool   // revoke the client's other connections once redeemed
	grantID                                                                          string // set once redeemed
}

type accessToken struct {
	grantID, resource string
	expires           time.Time
}

// Grant is a connection the owner approved: it holds the current refresh
// token's hash. Access tokens live in memory only.
type Grant struct {
	ID          string     `json:"id"`
	ClientID    string     `json:"client_id"`
	ClientName  string     `json:"client_name"`
	ClientLabel string     `json:"client_label,omitempty"` // the name alone; "" for grants made before it existed
	Resource    string     `json:"resource"`
	ApprovedVia string     `json:"approved_via"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  time.Time  `json:"last_used_at"`
	RefreshHash [32]byte   `json:"refresh_hash"`
	RotatedAt   time.Time  `json:"rotated_at"`
	Used        []usedHash `json:"used,omitempty"` // previous refresh tokens, for reuse detection
	persisted   time.Time
}

type usedHash struct {
	Hash [32]byte  `json:"hash"`
	At   time.Time `json:"at"`
}

// GrantInfo describes a connection for the setup page.
type GrantInfo struct {
	ID          string    `json:"id"`
	Client      string    `json:"client"` // with the verified domain: "Claude (claude.ai)"
	Name        string    `json:"name"`   // alone: "Claude"
	ApprovedVia string    `json:"approved_via"`
	CreatedAt   time.Time `json:"created_at"`
	LastUsedAt  time.Time `json:"last_used_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// label is the connection's name alone: "Claude" for "Claude (claude.ai)".
// Grants made before labels were stored drop a trailing " (domain)".
func (g *Grant) label() string {
	if g.ClientLabel != "" {
		return g.ClientLabel
	}
	if i := strings.LastIndex(g.ClientName, " ("); i > 0 && strings.HasSuffix(g.ClientName, ")") {
		if host := g.ClientName[i+2 : len(g.ClientName)-1]; strings.Contains(host, ".") && !strings.ContainsAny(host, " /") {
			return g.ClientName[:i]
		}
	}
	return g.ClientName
}

func (s *Server) expiry(g *Grant) time.Time {
	idle := g.LastUsedAt.Add(s.opts.RefreshIdle)
	max := g.CreatedAt.Add(s.opts.RefreshMax)
	if idle.Before(max) {
		return idle
	}
	return max
}

// ---- token endpoint ----

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

var verifierRe = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "The request body must be form-encoded.")
		return
	}
	if ok, retry := s.tokFail.Check("token"); !ok {
		w.Header().Set("Retry-After", fmt.Sprint(int(retry.Seconds())+1))
		writeOAuthError(w, http.StatusTooManyRequests, "slow_down", "Too many failed token requests.")
		return
	}
	c, err := s.authenticateClient(r)
	if err != nil {
		s.tokFail.Fail("token")
		if _, _, basic := r.BasicAuth(); basic {
			w.Header().Set("WWW-Authenticate", `Basic realm="Pintu"`)
		}
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", capitalize(err.Error())+".")
		return
	}
	var resp tokenResponse
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		resp, err = s.exchangeCode(r, c)
	case "refresh_token":
		resp, err = s.refresh(r, c)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "Use authorization_code or refresh_token.")
		return
	}
	var te *tokenError
	if errors.As(err, &te) {
		s.tokFail.Fail("token")
		writeOAuthError(w, http.StatusBadRequest, te.code, te.desc)
		return
	}
	if err != nil {
		s.opts.Logger.Error("token endpoint", "err", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Could not issue tokens.")
		return
	}
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, resp)
}

type tokenError struct{ code, desc string }

func (e *tokenError) Error() string { return e.code + ": " + e.desc }

func invalidGrant(desc string) error { return &tokenError{"invalid_grant", desc} }

func (s *Server) exchangeCode(r *http.Request, c Client) (tokenResponse, error) {
	f := r.PostForm
	now := s.opts.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ac := s.codes[hash(f.Get("code"))]
	switch {
	case ac == nil:
		return tokenResponse{}, invalidGrant("Unknown or expired authorization code.")
	case ac.used:
		// A replayed code: revoke what it produced (RFC 6749 §4.1.2).
		if ac.grantID != "" {
			s.revokeLocked(ac.grantID)
			s.opts.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeDenied, Source: clientip.String(clientip.FromRequest(r)),
				Summary: "Authorization code used twice; connection " + ac.clientName + " revoked"})
		}
		return tokenResponse{}, invalidGrant("Authorization code already used.")
	case now.After(ac.expires):
		return tokenResponse{}, invalidGrant("Authorization code expired.")
	case ac.clientID != c.ID:
		return tokenResponse{}, invalidGrant("Authorization code was issued to another client.")
	case f.Get("redirect_uri") != ac.redirectURI:
		return tokenResponse{}, invalidGrant("redirect_uri does not match the authorization request.")
	case !verifierMatches(f.Get("code_verifier"), ac.challenge):
		return tokenResponse{}, invalidGrant("PKCE verification failed.")
	case f.Get("resource") != "" && !sameResource(f.Get("resource"), ac.resource):
		return tokenResponse{}, &tokenError{"invalid_target", "Unknown resource."}
	}
	ac.used = true
	ac.expires = now.Add(usedCodeMemory)
	g := &Grant{
		ID: randomToken("grt_", 10), ClientID: c.ID, ClientName: ac.clientName, ClientLabel: ac.clientLabel, Resource: ac.resource,
		ApprovedVia: ac.approvedVia, CreatedAt: now, LastUsedAt: now,
	}
	refresh := s.rotateLocked(g, now)
	if err := s.persistLocked(g, now); err != nil {
		return tokenResponse{}, err
	}
	// The owner chose to replace the client's earlier connections (Claude
	// doesn't say when a connector is removed, so re-adding one leaves the
	// old connection behind).
	replaced := 0
	if ac.replace {
		for id, x := range s.grants {
			if x.ClientName == g.ClientName {
				s.revokeLocked(id)
				replaced++
			}
		}
	}
	s.grants[g.ID] = g
	ac.grantID = g.ID
	summary := connectedSummary(g.ClientName)
	if replaced > 0 {
		summary += fmt.Sprintf(" (replacing %d earlier connection%s)", replaced, map[bool]string{true: "s"}[replaced > 1])
	}
	s.opts.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeOK, Source: clientip.String(clientip.FromRequest(r)),
		Summary: summary})
	s.changed()
	return s.issueLocked(g, refresh, now), nil
}

func (s *Server) refresh(r *http.Request, c Client) (tokenResponse, error) {
	h := hash(r.PostForm.Get("refresh_token"))
	now := s.opts.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var g *Grant
	for _, x := range s.grants {
		if subtle.ConstantTimeCompare(x.RefreshHash[:], h[:]) == 1 {
			g = x
			break
		}
		for _, u := range x.Used {
			if u.Hash != h {
				continue
			}
			if now.Sub(u.At) <= refreshGrace && x.ClientID == c.ID {
				g = x // a retry of a refresh whose response was lost: allowed once more
				break
			}
			s.revokeLocked(x.ID)
			s.opts.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeDenied, Source: clientip.String(clientip.FromRequest(r)),
				Summary: "An old refresh token was reused; connection " + x.ClientName + " revoked"})
			s.changed()
			return tokenResponse{}, invalidGrant("Refresh token already used; the connection was revoked. Reconnect from Claude.")
		}
		if g != nil {
			break
		}
	}
	switch {
	case g == nil:
		return tokenResponse{}, invalidGrant("Unknown refresh token.")
	case g.ClientID != c.ID:
		return tokenResponse{}, invalidGrant("Refresh token was issued to another client.")
	case !now.Before(s.expiry(g)):
		s.revokeLocked(g.ID)
		s.changed()
		return tokenResponse{}, invalidGrant("The connection expired. Reconnect from Claude.")
	case !sameResource(g.Resource, s.opts.Resource()):
		s.revokeLocked(g.ID)
		s.changed()
		return tokenResponse{}, invalidGrant("The connector URL changed. Reconnect from Claude.")
	case r.PostForm.Get("resource") != "" && !sameResource(r.PostForm.Get("resource"), g.Resource):
		return tokenResponse{}, &tokenError{"invalid_target", "Unknown resource."}
	}
	g.LastUsedAt = now
	refresh := s.rotateLocked(g, now)
	if err := s.persistLocked(g, now); err != nil {
		return tokenResponse{}, err
	}
	return s.issueLocked(g, refresh, now), nil
}

// rotateLocked gives g a new refresh token, remembering the old one.
func (s *Server) rotateLocked(g *Grant, now time.Time) string {
	if g.RefreshHash != ([32]byte{}) {
		g.Used = append(g.Used, usedHash{Hash: g.RefreshHash, At: now})
		if len(g.Used) > maxUsedRefresh {
			g.Used = g.Used[len(g.Used)-maxUsedRefresh:]
		}
	}
	tok := randomToken("sgr_", 32)
	g.RefreshHash = hash(tok)
	g.RotatedAt = now
	return tok
}

func (s *Server) issueLocked(g *Grant, refresh string, now time.Time) tokenResponse {
	at := randomToken("sga_", 32)
	s.access[hash(at)] = &accessToken{grantID: g.ID, resource: g.Resource, expires: now.Add(s.opts.AccessTTL)}
	return tokenResponse{AccessToken: at, TokenType: "Bearer", ExpiresIn: int(s.opts.AccessTTL.Seconds()), RefreshToken: refresh, Scope: Scope}
}

func (s *Server) persistLocked(g *Grant, now time.Time) error {
	if err := s.opts.DB.Put(store.KindGrant, g.ID, g); err != nil {
		return err
	}
	g.persisted = now
	return nil
}

func verifierMatches(verifier, challenge string) bool {
	if !verifierRe.MatchString(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

// ---- resource server side ----

// ErrInvalidToken means an access token is unknown, expired, revoked or for
// another resource.
var ErrInvalidToken = errors.New("invalid access token")

// VerifyAccessToken checks a bearer token presented to the MCP endpoint and
// returns the connection it belongs to.
func (s *Server) VerifyAccessToken(token string) (GrantInfo, error) {
	h := hash(token)
	now := s.opts.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.access[h]
	if !ok {
		return GrantInfo{}, ErrInvalidToken
	}
	g, ok := s.grants[at.grantID]
	if !ok || !now.Before(at.expires) || !sameResource(at.resource, s.opts.Resource()) {
		delete(s.access, h)
		return GrantInfo{}, ErrInvalidToken
	}
	g.LastUsedAt = now
	if now.Sub(g.persisted) > lastUsedPersist {
		s.persistLocked(g, now) // best effort: only affects idle expiry
	}
	return s.infoLocked(g), nil
}

// ---- revocation (RFC 7009) and management ----

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "The request body must be form-encoded.")
		return
	}
	c, err := s.authenticateClient(r)
	if err != nil {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", capitalize(err.Error())+".")
		return
	}
	h := hash(r.PostForm.Get("token"))
	s.mu.Lock()
	if at, ok := s.access[h]; ok {
		if g := s.grants[at.grantID]; g != nil && g.ClientID == c.ID {
			delete(s.access, h)
		}
	}
	for id, g := range s.grants {
		if g.RefreshHash == h && g.ClientID == c.ID {
			s.revokeLocked(id)
			s.opts.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeOK,
				Summary: "Connection revoked by the client: " + g.ClientName})
		}
	}
	s.mu.Unlock()
	s.changed()
	w.WriteHeader(http.StatusOK) // RFC 7009: success even for unknown tokens
}

// Grants lists active connections, newest first.
func (s *Server) Grants() []GrantInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(s.opts.Now())
	out := make([]GrantInfo, 0, len(s.grants))
	for _, g := range s.grants {
		out = append(out, s.infoLocked(g))
	}
	slices.SortFunc(out, func(a, b GrantInfo) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out
}

func (s *Server) infoLocked(g *Grant) GrantInfo {
	return GrantInfo{ID: g.ID, Client: g.ClientName, Name: g.label(), ApprovedVia: g.ApprovedVia, CreatedAt: g.CreatedAt, LastUsedAt: g.LastUsedAt, ExpiresAt: s.expiry(g)}
}

// RevokeGrant disconnects one connection: its refresh token and access
// tokens stop working immediately.
func (s *Server) RevokeGrant(id string) error {
	s.mu.Lock()
	_, ok := s.grants[id]
	if ok {
		s.revokeLocked(id)
	}
	s.mu.Unlock()
	if !ok {
		return errors.New("no such connection")
	}
	s.changed()
	return nil
}

// RevokeAll disconnects every connection and cancels pending requests.
func (s *Server) RevokeAll() int {
	s.mu.Lock()
	n := len(s.grants)
	for id := range s.grants {
		s.revokeLocked(id)
	}
	for _, a := range s.authz {
		if a.Status == StatusPending {
			a.Status = StatusDenied
		}
	}
	s.mu.Unlock()
	s.changed()
	return n
}

func (s *Server) revokeLocked(id string) {
	delete(s.grants, id)
	for h, at := range s.access {
		if at.grantID == id {
			delete(s.access, h)
		}
	}
	if err := s.opts.DB.Delete(store.KindGrant, id); err != nil {
		s.opts.Logger.Error("deleting OAuth grant", "err", err)
	}
}

// Sweep drops expired requests, codes, tokens and connections. Call it
// periodically.
func (s *Server) Sweep() {
	s.mu.Lock()
	changed := s.sweepLocked(s.opts.Now())
	s.mu.Unlock()
	if changed {
		s.changed()
	}
}

func (s *Server) sweepLocked(now time.Time) (changed bool) {
	for id, a := range s.authz {
		if now.After(a.ExpiresAt) {
			if a.Status == StatusPending {
				changed = true
			}
			delete(s.authz, id)
		}
	}
	for h, c := range s.codes {
		if now.After(c.expires) {
			delete(s.codes, h)
		}
	}
	for h, at := range s.access {
		if now.After(at.expires) {
			delete(s.access, h)
		}
	}
	for id, g := range s.grants {
		if !now.Before(s.expiry(g)) {
			s.revokeLocked(id)
			changed = true
		}
	}
	return changed
}

func connectedSummary(client string) string {
	if client == "" || client == "Claude" {
		return "Claude connected"
	}
	return "Claude connected (" + client + ")"
}
