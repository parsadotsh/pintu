package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/parsadotsh/pintu/internal/localauth"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/clientip"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/qrcode"
	"github.com/parsadotsh/pintu/internal/webapp"
)

// Status of a connection request.
type Status string

const (
	StatusPending  Status = "pending"
	StatusApproved Status = "approved"
	StatusDenied   Status = "denied"
	StatusExpired  Status = "expired"
)

// Approval methods for connection requests.
const (
	ViaPasskey = "passkey"
	ViaLocal   = "local" // Touch ID on the computer
)

// Authorization is a connection request: an MCP client asking, through the
// owner's browser, to be allowed to use the connector.
type Authorization struct {
	ID           string `json:"id"`
	Code         string `json:"code"` // verification code shown on the consent page and in the menu bar
	ClientID     string `json:"client_id"`
	ClientName   string `json:"client_name"`
	ClientLabel  string `json:"client_label"`            // the name alone ("Claude", "Gemini", …)
	RedirectHost string `json:"redirect_host,omitempty"` // host the authorization code is sent back to
	Origin       string `json:"origin"`                  // source IP of the browser
	// Existing counts the connections this client has already (an earlier
	// copy of the connector, say). Replace, on by default, revokes them
	// once the new connection is made.
	Existing    int       `json:"existing"`
	Replace     bool      `json:"replace"`
	Status      Status    `json:"status"`
	ApprovedVia string    `json:"approved_via,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`

	redirectURI, state, challenge, resource string
	redirect                                string // final redirect (code or error), once decided
}

// Outcome describes a decided request for messages.
func (a Authorization) Outcome() string {
	switch a.Status {
	case StatusApproved:
		if a.ApprovedVia == ViaLocal {
			return "already approved on the computer (" + localauth.Name + ")"
		}
		return "already approved with a passkey"
	case StatusDenied:
		return "denied"
	case StatusExpired:
		return "expired"
	}
	return "still waiting for approval"
}

const (
	authzTTL      = 10 * time.Minute
	decidedTTL    = 2 * time.Minute // time for the browser to pick up the redirect
	maxPending    = 5
	actionConsent = "authorize" // passkey ceremony action
)

// Errors for Approve and Deny.
var (
	ErrUnknownAuthorization = errors.New("this connection request no longer exists")
	ErrNotPending           = errors.New("this connection request is no longer waiting for approval")
)

var challengeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// handleAuthorize validates an authorization request and sends the browser
// to the consent page. Problems with the client or redirect URI are shown
// as a page (never redirected); others are returned to the client.
func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c, err := s.resolveClient(r.Context(), q.Get("client_id"))
	if err != nil {
		s.errorPage(w, http.StatusBadRequest, "This connection link isn't valid", capitalize(err.Error())+".")
		return
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(c.RedirectURIs) == 1 {
		redirect = c.RedirectURIs[0]
	}
	if !slices.Contains(c.RedirectURIs, redirect) || !s.redirectAllowed(redirect) {
		s.errorPage(w, http.StatusBadRequest, "This connection link isn't valid", "The redirect address isn't one Pintu allows.")
		return
	}
	state := q.Get("state")
	fail := func(code, desc string) {
		http.Redirect(w, r, s.redirectURL(redirect, url.Values{"error": {code}, "error_description": {desc}}, state), http.StatusFound)
	}
	switch {
	case q.Get("response_type") != "code":
		fail("unsupported_response_type", "Only response_type=code is supported.")
		return
	case q.Get("code_challenge_method") != "S256" || !challengeRe.MatchString(q.Get("code_challenge")):
		fail("invalid_request", "PKCE with code_challenge_method=S256 is required.")
		return
	}
	resource := s.opts.Resource()
	if res := q.Get("resource"); res != "" && !sameResource(res, resource) {
		fail("invalid_target", "Unknown resource.")
		return
	}

	now := s.opts.Now()
	s.mu.Lock()
	s.sweepLocked(now)
	pending := 0
	for _, a := range s.authz {
		if a.Status == StatusPending {
			pending++
		}
	}
	if pending >= maxPending || !s.reqLimit.Allow("") {
		s.mu.Unlock()
		fail("temporarily_unavailable", "Too many connection requests are waiting. Try again later.")
		return
	}
	redirectHost := ""
	if u, err := url.Parse(redirect); err == nil {
		redirectHost = u.Host
	}
	a := &Authorization{
		ID: randomToken("auth_", 16), Code: gate.NewCode(), ClientID: c.ID, ClientName: c.DisplayName(), ClientLabel: c.label(), RedirectHost: redirectHost, Replace: true,
		Origin: clientip.String(clientip.FromRequest(r)), Status: StatusPending,
		CreatedAt: now, ExpiresAt: now.Add(authzTTL),
		redirectURI: redirect, state: state, challenge: q.Get("code_challenge"), resource: resource,
	}
	s.authz[a.ID] = a
	s.mu.Unlock()

	s.opts.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeOK, Source: a.Origin,
		Summary: fmt.Sprintf("Connection request %s from %s", a.Code, a.ClientName)})
	s.changed()
	http.Redirect(w, r, "/oauth/consent/"+a.ID, http.StatusSeeOther)
}

// redirectURL builds the client redirect with the RFC 9207 iss parameter.
func (s *Server) redirectURL(base string, v url.Values, state string) string {
	if state != "" {
		v.Set("state", state)
	}
	v.Set("iss", s.issuer())
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + v.Encode()
}

// Pending lists connection requests waiting for approval, oldest first.
func (s *Server) Pending() []Authorization {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(s.opts.Now())
	var out []Authorization
	for _, a := range s.authz {
		if a.Status == StatusPending {
			out = append(out, s.snapLocked(a))
		}
	}
	slices.SortFunc(out, func(x, y Authorization) int { return x.CreatedAt.Compare(y.CreatedAt) })
	return out
}

// Authorization returns a connection request by id.
func (s *Server) Authorization(id string) (Authorization, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(s.opts.Now())
	a, ok := s.authz[id]
	if !ok {
		return Authorization{}, false
	}
	return s.snapLocked(a), true
}

func (s *Server) snapLocked(a *Authorization) Authorization {
	snap := *a
	snap.Existing = 0
	for _, g := range s.grants {
		if g.ClientName == a.ClientName {
			snap.Existing++
		}
	}
	return snap
}

// SetReplace sets whether approving a pending connection request replaces
// the client's existing connections.
func (s *Server) SetReplace(id string, replace bool) (Authorization, error) {
	s.mu.Lock()
	s.sweepLocked(s.opts.Now())
	a, ok := s.authz[id]
	if !ok {
		s.mu.Unlock()
		return Authorization{}, ErrUnknownAuthorization
	}
	if a.Status != StatusPending {
		snap := s.snapLocked(a)
		s.mu.Unlock()
		return snap, ErrNotPending
	}
	a.Replace = replace
	snap := s.snapLocked(a)
	s.mu.Unlock()
	s.changed()
	return snap, nil
}

// Approve approves a pending connection request; the browser is then sent
// back to Claude with an authorization code. The first decision wins.
func (s *Server) Approve(id, via string) (Authorization, error) {
	return s.decide(id, true, via)
}

// Deny refuses a pending connection request.
func (s *Server) Deny(id string) (Authorization, error) {
	return s.decide(id, false, "")
}

func (s *Server) decide(id string, approve bool, via string) (Authorization, error) {
	now := s.opts.Now()
	s.mu.Lock()
	s.sweepLocked(now)
	a, ok := s.authz[id]
	if !ok {
		s.mu.Unlock()
		return Authorization{}, ErrUnknownAuthorization
	}
	if a.Status != StatusPending {
		snap := *a
		s.mu.Unlock()
		return snap, ErrNotPending
	}
	if approve {
		code := randomToken("sgac_", 32)
		s.codes[hash(code)] = &authCode{
			clientID: a.ClientID, clientName: a.ClientName, clientLabel: a.ClientLabel, redirectURI: a.redirectURI, challenge: a.challenge,
			resource: a.resource, approvedVia: via, expires: now.Add(codeTTL), replace: a.Replace,
		}
		a.Status, a.ApprovedVia = StatusApproved, via
		a.redirect = s.redirectURL(a.redirectURI, url.Values{"code": {code}}, a.state)
	} else {
		a.Status = StatusDenied
		a.redirect = s.redirectURL(a.redirectURI, url.Values{"error": {"access_denied"}, "error_description": {"The owner refused the connection."}}, a.state)
	}
	a.ExpiresAt = now.Add(decidedTTL)
	snap := s.snapLocked(a)
	s.mu.Unlock()

	outcome, verb := audit.OutcomeOK, "approved "+map[string]string{ViaPasskey: "with a passkey", ViaLocal: "with " + localauth.Name}[via]
	if !approve {
		outcome, verb = audit.OutcomeDenied, "denied"
	}
	s.opts.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: outcome,
		Summary: fmt.Sprintf("Connection request %s from %s %s", snap.Code, snap.ClientName, verb)})
	s.changed()
	return snap, nil
}

// ---- consent page ----

func (s *Server) handleConsent(w http.ResponseWriter, r *http.Request, rest string) {
	id, action, _ := strings.Cut(rest, "/")
	if action == "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		s.static.ServeHTTP(w, r2)
		return
	}
	if action == "info" && r.Method == http.MethodGet {
		s.consentInfo(w, id)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		src := clientip.String(clientip.FromRequest(r))
		switch action {
		case "passkey/begin":
			if a, ok := s.Authorization(id); !ok || a.Status != StatusPending {
				writeJSON(w, http.StatusConflict, map[string]string{"error": s.stateMessage(id)})
				return
			}
			opts, cer, err := s.opts.Passkeys.BeginAssertion(actionConsent, id)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": capitalize(err.Error()) + "."})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ceremony": cer, "options": opts})
		case "passkey/finish":
			_, target, err := s.opts.Passkeys.FinishAssertion(r, r.URL.Query().Get("ceremony"), src, actionConsent)
			if errors.Is(err, webapp.ErrPasskeyRejected) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "The passkey could not be verified."})
				return
			}
			if err != nil || target != id {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "This attempt timed out. Please try again."})
				return
			}
			a, err := s.Approve(id, ViaPasskey)
			if err != nil && a.redirect == "" {
				writeJSON(w, http.StatusConflict, map[string]string{"error": s.stateMessage(id)})
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"redirect": a.redirect})
		case "replace":
			var in struct {
				Replace bool `json:"replace"`
			}
			if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Bad request."})
				return
			}
			if _, err := s.SetReplace(id, in.Replace); err != nil {
				writeJSON(w, http.StatusConflict, map[string]string{"error": s.stateMessage(id)})
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"replace": in.Replace})
		case "deny":
			a, err := s.Deny(id)
			if err != nil && a.redirect == "" {
				writeJSON(w, http.StatusConflict, map[string]string{"error": s.stateMessage(id)})
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"redirect": a.redirect})
		default:
			http.NotFound(w, r)
		}
	})).ServeHTTP(w, r)
}

func (s *Server) stateMessage(id string) string {
	a, ok := s.Authorization(id)
	if !ok {
		return "This connection request has expired. Start again from the app."
	}
	return "This connection request was " + a.Outcome() + "."
}

func (s *Server) consentInfo(w http.ResponseWriter, id string) {
	a, ok := s.Authorization(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "This connection request has expired. Start again from the app."})
		return
	}
	redirectHost := ""
	if u, err := url.Parse(a.redirectURI); err == nil {
		redirectHost = u.Host
	}
	// "Approve on your phone": the same page, opened on the phone, approves
	// the request but leaves returning to Claude to the browser that
	// started it.
	elsewhere := s.issuer() + "/oauth/consent/" + a.ID + "?elsewhere=1"
	resp := map[string]any{
		"code": a.Code, "client_name": a.ClientName, "client_label": a.ClientLabel, "redirect_host": redirectHost, "status": a.Status,
		"existing": a.Existing, "replace": a.Replace,
		"approved_via": a.ApprovedVia, "expires_at": a.ExpiresAt,
		"host":     strings.TrimPrefix(strings.TrimPrefix(s.issuer(), "https://"), "http://"),
		"passkeys": s.opts.Passkeys.HasPasskeys(), "touch_id": s.opts.TouchID(),
		"qr":       qrcode.DataURL(elsewhere),
		"computer": s.opts.ComputerName, "os": runtime.GOOS,
	}
	if a.redirect != "" {
		resp["redirect"] = a.redirect
	}
	writeJSON(w, http.StatusOK, resp)
}

var errorTmpl = template.Must(template.New("e").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer"><title>Pintu</title><link rel="icon" type="image/png" href="/assets/icon-192.png"><link rel="stylesheet" href="/assets/app.css"></head>
<body class="narrow"><header class="top"><a class="wordmark"><img class="mark" src="/assets/icon-192.png" alt="" width="24" height="24">Pintu</a></header>
<main><section class="panel center"><h1>{{.Title}}</h1><p class="muted">{{.Detail}}</p><p class="faint">You can close this page.</p></section></main></body></html>`))

func (s *Server) errorPage(w http.ResponseWriter, code int, title, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	errorTmpl.Execute(w, map[string]string{"Title": title, "Detail": detail})
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func sameResource(a, b string) bool {
	norm := func(s string) string {
		u, err := url.Parse(s)
		if err != nil {
			return s
		}
		return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimSuffix(u.Path, "/")
	}
	return a != "" && b != "" && norm(a) == norm(b)
}
