package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"github.com/parsadotsh/pintu/internal/localauth"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/store"
	"github.com/parsadotsh/pintu/internal/webapp"
)

const (
	origin   = "https://sg.example.ts.net"
	resource = origin + "/mcp/s3cret"
)

type fakePasskeys struct {
	mu     sync.Mutex
	has    bool
	reject bool
	cer    map[string][2]string
}

func (f *fakePasskeys) BeginAssertion(action, target string) (any, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := randomToken("cer_", 8)
	f.cer[id] = [2]string{action, target}
	return map[string]any{"publicKey": map[string]any{"challenge": "x"}}, id, nil
}

func (f *fakePasskeys) FinishAssertion(r *http.Request, id, src string, allowed ...string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cer[id]
	delete(f.cer, id)
	if !ok {
		return "", "", webapp.ErrCeremonyExpired
	}
	if f.reject {
		return "", "", webapp.ErrPasskeyRejected
	}
	return c[0], c[1], nil
}

func (f *fakePasskeys) HasPasskeys() bool { return f.has }

type env struct {
	t        *testing.T
	s        *Server
	srv      *httptest.Server
	db       *store.DB
	now      time.Time
	resource string
	enabled  bool
	pk       *fakePasskeys
	opts     Options
}

func newEnv(t *testing.T, mutate func(*Options)) *env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "db"), store.Keys{Master: store.NewKey(), TailscaleState: store.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &env{t: t, db: db, now: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC), resource: resource, enabled: true,
		pk: &fakePasskeys{has: true, cer: map[string][2]string{}}}
	e.opts = Options{
		DB: db, Audit: audit.New(db, logger, 1000), Logger: logger,
		Origin: func() string { return origin }, Resource: func() string { return e.resource },
		Enabled: func() bool { return e.enabled }, Passkeys: e.pk, TouchID: func() bool { return true },
		Now: func() time.Time { return e.now },
	}
	if mutate != nil {
		mutate(&e.opts)
	}
	e.s, err = New(e.opts)
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(e.s)
	t.Cleanup(e.srv.Close)
	return e
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (e *env) get(path string) *http.Response {
	e.t.Helper()
	resp, err := noRedirect.Get(e.srv.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp
}

func (e *env) postJSON(path string, body any) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(e.srv.URL+path, "application/json", strings.NewReader(string(b)))
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) postForm(path string, v url.Values, basicUser, basicPass string) (int, map[string]any) {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basicUser != "" {
		req.SetBasicAuth(url.QueryEscape(basicUser), url.QueryEscape(basicPass))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) register(method string) (id, secret string) {
	e.t.Helper()
	code, out := e.postJSON("/oauth/register", map[string]any{
		"client_name": "Claude", "redirect_uris": []string{ClaudeRedirectURI}, "token_endpoint_auth_method": method,
	})
	if code != 201 {
		e.t.Fatalf("register: %d %v", code, out)
	}
	s, _ := out["client_secret"].(string)
	return out["client_id"].(string), s
}

type pkce struct{ verifier, challenge string }

func newPKCE() pkce {
	v := randomToken("", 32) // 52 chars of [a-z2-7]
	sum := sha256.Sum256([]byte(v))
	return pkce{v, base64.RawURLEncoding.EncodeToString(sum[:])}
}

func authorizeURL(clientID string, p pkce, extra url.Values) string {
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {ClaudeRedirectURI},
		"code_challenge": {p.challenge}, "code_challenge_method": {"S256"}, "state": {"st4te"}, "resource": {resource}, "scope": {"mcp"},
	}
	for k, v := range extra {
		q[k] = v
	}
	return "/oauth/authorize?" + q.Encode()
}

// authorize runs the authorization request and returns the consent id.
func (e *env) authorize(clientID string, p pkce) string {
	e.t.Helper()
	resp := e.get(authorizeURL(clientID, p, nil))
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/oauth/consent/") {
		e.t.Fatalf("authorize: %d %q", resp.StatusCode, loc)
	}
	return strings.TrimPrefix(loc, "/oauth/consent/")
}

// approveWithPasskey runs the consent page's passkey path and returns the code.
func (e *env) approveWithPasskey(id string) string {
	e.t.Helper()
	code, begin := e.postJSON("/oauth/consent/"+id+"/passkey/begin", map[string]any{})
	if code != 200 {
		e.t.Fatalf("passkey begin: %d %v", code, begin)
	}
	code, fin := e.postJSON("/oauth/consent/"+id+"/passkey/finish?ceremony="+begin["ceremony"].(string), map[string]any{})
	if code != 200 {
		e.t.Fatalf("passkey finish: %d %v", code, fin)
	}
	return codeFrom(e.t, fin["redirect"].(string))
}

func codeFrom(t *testing.T, redirect string) string {
	t.Helper()
	u, err := url.Parse(redirect)
	if err != nil || !strings.HasPrefix(redirect, ClaudeRedirectURI+"?") {
		t.Fatalf("redirect %q", redirect)
	}
	q := u.Query()
	if q.Get("state") != "st4te" || q.Get("iss") != origin || q.Get("code") == "" {
		t.Fatalf("redirect params %v", q)
	}
	return q.Get("code")
}

func (e *env) exchange(clientID, secret, code string, p pkce) (int, map[string]any) {
	return e.postForm("/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {ClaudeRedirectURI},
		"client_id": {clientID}, "client_secret": {secret}, "code_verifier": {p.verifier}, "resource": {resource},
	}, "", "")
}

func (e *env) refresh(clientID, refresh string) (int, map[string]any) {
	return e.postForm("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}, "", "")
}

// connect runs the whole flow and returns the token response.
func (e *env) connect() (clientID string, tok map[string]any) {
	e.t.Helper()
	id, _ := e.register("none")
	p := newPKCE()
	code := e.approveWithPasskey(e.authorize(id, p))
	status, tok := e.exchange(id, "", code, p)
	if status != 200 {
		e.t.Fatalf("token: %d %v", status, tok)
	}
	return id, tok
}

// ---- tests ----

func TestMetadata(t *testing.T) {
	e := newEnv(t, nil)
	resp := e.get("/.well-known/oauth-authorization-server")
	var md map[string]any
	json.NewDecoder(resp.Body).Decode(&md)
	resp.Body.Close()
	if md["issuer"] != origin || md["token_endpoint"] != origin+"/oauth/token" || md["client_id_metadata_document_supported"] != true {
		t.Fatalf("AS metadata %v", md)
	}
	if m := md["code_challenge_methods_supported"].([]any); len(m) != 1 || m[0] != "S256" {
		t.Fatalf("PKCE methods %v", m)
	}

	if want := origin + "/.well-known/oauth-protected-resource/mcp/s3cret"; e.s.ResourceMetadataURL() != want {
		t.Fatalf("PRM URL %s", e.s.ResourceMetadataURL())
	}
	resp = e.get("/.well-known/oauth-protected-resource/mcp/s3cret")
	var prm map[string]any
	json.NewDecoder(resp.Body).Decode(&prm)
	resp.Body.Close()
	if prm["resource"] != resource || prm["authorization_servers"].([]any)[0] != origin {
		t.Fatalf("PRM %v", prm)
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp/wrong", "/.well-known/oauth-protected-resource", "/oauth/nope"} {
		if r := e.get(p); r.StatusCode != 404 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
	if !strings.Contains(e.s.Challenge(false), `resource_metadata="`+origin+`/.well-known/oauth-protected-resource/mcp/s3cret"`) {
		t.Fatalf("challenge %s", e.s.Challenge(false))
	}

	e.enabled = false // another connector mode selected
	for _, p := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/mcp/s3cret", "/oauth/authorize"} {
		if r := e.get(p); r.StatusCode != 404 {
			t.Errorf("disabled %s: %d", p, r.StatusCode)
		}
	}
}

func TestRegister(t *testing.T) {
	e := newEnv(t, nil)
	id, secret := e.register("none")
	if !strings.HasPrefix(id, "sgc_") || secret != "" {
		t.Fatalf("public client: %s %q", id, secret)
	}
	if _, secret = e.register("client_secret_post"); !strings.HasPrefix(secret, "sgcs_") {
		t.Fatal("confidential client without a secret")
	}
	// Other standard MCP clients: HTTPS (e.g. Google/Gemini with multiple callbacks) and loopback HTTP.
	for name, body := range map[string]map[string]any{
		"google multi": {"client_name": "Gemini", "redirect_uris": []string{
			"https://oauth-redirect.googleusercontent.com/r/abc",
			"https://oauth-redirect-sandbox.googleusercontent.com/r/abc",
			"https://vertexaisearch.cloud.google.com/oauth-redirect",
		}},
		"loopback localhost": {"client_name": "CLI", "redirect_uris": []string{"http://localhost:7777/oauth/callback"}},
		"loopback ipv4":      {"client_name": "CLI", "redirect_uris": []string{"http://127.0.0.1:8080/cb"}},
		"loopback ipv6":      {"client_name": "CLI", "redirect_uris": []string{"http://[::1]:8080/cb"}},
	} {
		if code, out := e.postJSON("/oauth/register", body); code != 201 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	// Invalid redirect URIs and metadata are rejected.
	e.now = e.now.Add(2 * time.Hour)
	for name, body := range map[string]map[string]any{
		"plain http":       {"redirect_uris": []string{"http://evil.example/cb"}},
		"mixed plain http": {"redirect_uris": []string{ClaudeRedirectURI, "http://evil.example/cb"}},
		"javascript uri":   {"redirect_uris": []string{"javascript:alert(1)"}},
		"fragment":         {"redirect_uris": []string{"https://example.com/cb#frag"}},
		"userinfo":         {"redirect_uris": []string{"https://user:pass@example.com/cb"}},
		"no redirect":      {"client_name": "x"},
		"bad grant":        {"redirect_uris": []string{ClaudeRedirectURI}, "grant_types": []string{"password"}},
		"bad method":       {"redirect_uris": []string{ClaudeRedirectURI}, "token_endpoint_auth_method": "private_key_jwt"},
	} {
		if code, out := e.postJSON("/oauth/register", body); code != 400 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}

	// An explicit RedirectURIs allowlist restricts strictly to those URIs.
	restricted := newEnv(t, func(o *Options) { o.RedirectURIs = []string{ClaudeRedirectURI} })
	if code, out := restricted.postJSON("/oauth/register", map[string]any{"redirect_uris": []string{"https://other.example/cb"}}); code != 400 {
		t.Errorf("restricted other redirect: %d %v", code, out)
	}
	if code, out := restricted.postJSON("/oauth/register", map[string]any{"redirect_uris": []string{ClaudeRedirectURI, "https://other.example/cb"}}); code != 400 {
		t.Errorf("restricted mixed redirect: %d %v", code, out)
	}
}

func TestRegisterRateLimited(t *testing.T) {
	e := newEnv(t, nil)
	var last int
	for i := 0; i < 12; i++ {
		last, _ = e.postJSON("/oauth/register", map[string]any{"redirect_uris": []string{ClaudeRedirectURI}})
	}
	if last != 429 {
		t.Fatalf("12th registration: %d", last)
	}
}

func TestAuthorizeValidation(t *testing.T) {
	e := newEnv(t, nil)
	id, _ := e.register("none")
	p := newPKCE()
	// Problems with the client or redirect: an error page, never a redirect.
	for name, u := range map[string]string{
		"unknown client": authorizeURL("sgc_nope", p, nil),
		"other redirect": authorizeURL(id, p, url.Values{"redirect_uri": {"https://evil.example/cb"}}),
	} {
		r := e.get(u)
		if r.StatusCode != 400 || r.Header.Get("Location") != "" {
			t.Errorf("%s: %d %q", name, r.StatusCode, r.Header.Get("Location"))
		}
	}
	// Other problems go back to the client as OAuth errors.
	for name, tc := range map[string]struct {
		extra url.Values
		want  string
	}{
		"no PKCE":      {url.Values{"code_challenge": {""}}, "invalid_request"},
		"plain PKCE":   {url.Values{"code_challenge_method": {"plain"}}, "invalid_request"},
		"wrong type":   {url.Values{"response_type": {"token"}}, "unsupported_response_type"},
		"wrong target": {url.Values{"resource": {origin + "/mcp/other"}}, "invalid_target"},
	} {
		r := e.get(authorizeURL(id, p, tc.extra))
		loc, _ := url.Parse(r.Header.Get("Location"))
		if r.StatusCode != 302 || loc.Query().Get("error") != tc.want || loc.Query().Get("state") != "st4te" || loc.Query().Get("iss") != origin {
			t.Errorf("%s: %d %s", name, r.StatusCode, r.Header.Get("Location"))
		}
	}
	if len(e.s.Pending()) != 0 {
		t.Fatal("invalid requests left pending connection requests")
	}
}

func TestFullFlowAndRefreshRotation(t *testing.T) {
	e := newEnv(t, nil)
	id, tok := e.connect()
	at, rt := tok["access_token"].(string), tok["refresh_token"].(string)
	if tok["token_type"] != "Bearer" || tok["expires_in"].(float64) != 3600 || !strings.HasPrefix(at, "sga_") || !strings.HasPrefix(rt, "sgr_") {
		t.Fatalf("token response %v", tok)
	}
	info, err := e.s.VerifyAccessToken(at)
	if err != nil || info.Client != "Claude" || info.ApprovedVia != ViaPasskey {
		t.Fatalf("verify: %+v %v", info, err)
	}
	if g := e.s.Grants(); len(g) != 1 {
		t.Fatalf("grants: %+v", g)
	}

	// Refresh rotates the refresh token.
	status, tok2 := e.refresh(id, rt)
	if status != 200 || tok2["refresh_token"] == rt {
		t.Fatalf("refresh: %d %v", status, tok2)
	}
	if _, err := e.s.VerifyAccessToken(tok2["access_token"].(string)); err != nil {
		t.Fatal(err)
	}
	// A lost response may be retried within a minute...
	if status, tok3 := e.refresh(id, rt); status != 200 {
		t.Fatalf("retry within grace: %d %v", status, tok3)
	} else {
		tok2 = tok3
	}
	// ...but reusing an old refresh token later revokes the whole connection.
	e.now = e.now.Add(2 * time.Minute)
	if status, out := e.refresh(id, rt); status != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("reuse: %d %v", status, out)
	}
	if _, err := e.s.VerifyAccessToken(tok2["access_token"].(string)); err == nil {
		t.Fatal("access token survived refresh token reuse")
	}
	if status, _ := e.refresh(id, tok2["refresh_token"].(string)); status != 400 {
		t.Fatal("successor refresh token survived reuse detection")
	}
	if len(e.s.Grants()) != 0 {
		t.Fatal("grant not revoked")
	}
}

func TestTouchIDApprovalAndFirstWins(t *testing.T) {
	e := newEnv(t, nil)
	id, _ := e.register("none")
	p := newPKCE()
	cid := e.authorize(id, p)
	pend := e.s.Pending()
	if len(pend) != 1 || pend[0].ID != cid || pend[0].ClientName != "Claude" || pend[0].RedirectHost != "claude.ai" {
		t.Fatalf("pending %+v", pend)
	}
	// The browser is mid-way through the passkey ceremony...
	_, begin := e.postJSON("/oauth/consent/"+cid+"/passkey/begin", map[string]any{})
	// ...when the owner approves with Touch ID in the menu bar.
	if _, err := e.s.Approve(cid, ViaLocal); err != nil {
		t.Fatal(err)
	}
	if a, err := e.s.Deny(cid); err != ErrNotPending || a.Outcome() != "already approved on the computer ("+localauth.Name+")" {
		t.Fatalf("deny after approval: %v %q", err, a.Outcome())
	}
	// The consent page picks up the redirect by polling...
	resp := e.get("/oauth/consent/" + cid + "/info")
	var info map[string]any
	json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	code := codeFrom(t, info["redirect"].(string))
	// ...and the passkey path, finishing late, gets the same outcome.
	_, fin := e.postJSON("/oauth/consent/"+cid+"/passkey/finish?ceremony="+begin["ceremony"].(string), map[string]any{})
	if fin["redirect"] != info["redirect"] {
		t.Fatalf("late passkey: %v", fin)
	}
	status, tok := e.exchange(id, "", code, p)
	if status != 200 {
		t.Fatalf("%d %v", status, tok)
	}
	if g := e.s.Grants(); g[0].ApprovedVia != ViaLocal {
		t.Fatalf("approved via %q", g[0].ApprovedVia)
	}
}

func TestDeny(t *testing.T) {
	e := newEnv(t, nil)
	id, _ := e.register("none")
	cid := e.authorize(id, newPKCE())
	_, out := e.postJSON("/oauth/consent/"+cid+"/deny", map[string]any{})
	u, _ := url.Parse(out["redirect"].(string))
	if u.Query().Get("error") != "access_denied" || u.Query().Get("code") != "" {
		t.Fatalf("deny redirect %v", out)
	}
}

func TestPasskeyRejected(t *testing.T) {
	e := newEnv(t, nil)
	e.pk.reject = true
	id, _ := e.register("none")
	cid := e.authorize(id, newPKCE())
	_, begin := e.postJSON("/oauth/consent/"+cid+"/passkey/begin", map[string]any{})
	code, _ := e.postJSON("/oauth/consent/"+cid+"/passkey/finish?ceremony="+begin["ceremony"].(string), map[string]any{})
	if code != 403 {
		t.Fatalf("rejected passkey: %d", code)
	}
	if a, _ := e.s.Authorization(cid); a.Status != StatusPending {
		t.Fatal("request decided by a rejected passkey")
	}
}

func TestCodeChecks(t *testing.T) {
	e := newEnv(t, nil)
	id, _ := e.register("none")
	other, _ := e.register("none")
	p := newPKCE()
	code := e.approveWithPasskey(e.authorize(id, p))

	if s, out := e.exchange(id, "", code, newPKCE()); s != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", s, out)
	}
	if s, _ := e.exchange(other, "", code, p); s != 400 {
		t.Fatalf("other client: %d", s)
	}
	s, _ := e.postForm("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"https://claude.ai/other"},
		"client_id": {id}, "code_verifier": {p.verifier}}, "", "")
	if s != 400 {
		t.Fatalf("other redirect: %d", s)
	}
	// None of those consumed the code.
	s, tok := e.exchange(id, "", code, p)
	if s != 200 {
		t.Fatalf("valid exchange: %d %v", s, tok)
	}
	// Replaying it fails and revokes what it produced.
	if s, _ := e.exchange(id, "", code, p); s != 400 {
		t.Fatalf("replayed code: %d", s)
	}
	if _, err := e.s.VerifyAccessToken(tok["access_token"].(string)); err == nil {
		t.Fatal("tokens survived a replayed code")
	}
}

func TestCodeExpires(t *testing.T) {
	e := newEnv(t, nil)
	id, _ := e.register("none")
	p := newPKCE()
	code := e.approveWithPasskey(e.authorize(id, p))
	e.now = e.now.Add(2 * time.Minute)
	if s, _ := e.exchange(id, "", code, p); s != 400 {
		t.Fatalf("expired code: %d", s)
	}
}

func TestConfidentialClient(t *testing.T) {
	e := newEnv(t, nil)
	id, secret := e.register("client_secret_basic")
	p := newPKCE()
	code := e.approveWithPasskey(e.authorize(id, p))
	if s, out := e.exchange(id, "", code, p); s != 401 || out["error"] != "invalid_client" {
		t.Fatalf("missing secret: %d %v", s, out)
	}
	s, _ := e.postForm("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {ClaudeRedirectURI},
		"code_verifier": {p.verifier}}, id, secret)
	if s != 200 {
		t.Fatalf("basic auth: %d", s)
	}
}

func TestAccessTokenLifetimeAndResource(t *testing.T) {
	e := newEnv(t, nil)
	id, tok := e.connect()
	at := tok["access_token"].(string)
	e.now = e.now.Add(time.Hour)
	if _, err := e.s.VerifyAccessToken(at); err == nil {
		t.Fatal("access token outlived its hour")
	}
	_, tok = e.refresh(id, tok["refresh_token"].(string))
	if _, err := e.s.VerifyAccessToken(tok["access_token"].(string)); err != nil {
		t.Fatal(err)
	}
	// "Replace URL and key": the resource changes, old tokens stop working.
	e.resource = origin + "/mcp/new"
	if _, err := e.s.VerifyAccessToken(tok["access_token"].(string)); err == nil {
		t.Fatal("token valid for a different resource")
	}
	if s, out := e.refresh(id, tok["refresh_token"].(string)); s != 400 || !strings.Contains(out["error_description"].(string), "URL changed") {
		t.Fatalf("refresh after URL change: %d %v", s, out)
	}
}

func TestGrantIdleExpiryAndPersistence(t *testing.T) {
	e := newEnv(t, nil)
	id, tok := e.connect()
	// A restart keeps the connection: the refresh token still works.
	s2, err := New(e.opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.Grants()) != 1 {
		t.Fatal("grant not persisted")
	}
	e.s = s2
	srv := httptest.NewServer(s2)
	defer srv.Close()
	e.srv = srv
	s, tok := e.refresh(id, tok["refresh_token"].(string))
	if s != 200 {
		t.Fatalf("refresh after restart: %d %v", s, tok)
	}
	e.now = e.now.Add(31 * 24 * time.Hour)
	if s, _ := e.refresh(id, tok["refresh_token"].(string)); s != 400 {
		t.Fatal("refresh after 31 idle days")
	}
	if len(e.s.Grants()) != 0 {
		t.Fatal("idle grant not removed")
	}
}

func TestRevoke(t *testing.T) {
	e := newEnv(t, nil)
	id, tok := e.connect()
	if s, _ := e.postForm("/oauth/revoke", url.Values{"token": {tok["refresh_token"].(string)}, "client_id": {id}}, "", ""); s != 200 {
		t.Fatalf("revoke: %d", s)
	}
	if _, err := e.s.VerifyAccessToken(tok["access_token"].(string)); err == nil || len(e.s.Grants()) != 0 {
		t.Fatal("revocation did not end the connection")
	}
	// From the setup page.
	_, tok = e.connect()
	g := e.s.Grants()
	if err := e.s.RevokeGrant(g[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.VerifyAccessToken(tok["access_token"].(string)); err == nil {
		t.Fatal("RevokeGrant left the access token valid")
	}
}

// Re-adding the connector in Claude makes a new connection and leaves the
// old one behind (Claude doesn't revoke it). Approving the new one replaces
// the app's earlier connections, unless the owner unchecks that (a second
// account).
func TestReplaceExistingConnection(t *testing.T) {
	e := newEnv(t, nil)
	_, first := e.connect()
	if g := e.s.Grants(); len(g) != 1 || g[0].Name != "Claude" || g[0].Client != "Claude" {
		t.Fatalf("first: %+v", g)
	}

	// A second account: replace unchecked, both stay.
	id, _ := e.register("none")
	p := newPKCE()
	cid := e.authorize(id, p)
	if a, _ := e.s.Authorization(cid); a.Existing != 1 || !a.Replace || a.ClientLabel != "Claude" {
		t.Fatalf("request: %+v", a)
	}
	if code, out := e.postJSON("/oauth/consent/"+cid+"/replace", map[string]any{"replace": false}); code != 200 || out["replace"] != false {
		t.Fatalf("uncheck: %d %v", code, out)
	}
	if status, tok := e.exchange(id, "", e.approveWithPasskey(cid), p); status != 200 || len(e.s.Grants()) != 2 {
		t.Fatalf("second account: %d %v, %d connections", status, tok, len(e.s.Grants()))
	}
	if _, err := e.s.VerifyAccessToken(first["access_token"].(string)); err != nil {
		t.Fatal("the first connection was revoked")
	}

	// Re-added (the default): only the new one remains.
	_, third := e.connect()
	if g := e.s.Grants(); len(g) != 1 {
		t.Fatalf("after replacing: %d connections", len(g))
	}
	if _, err := e.s.VerifyAccessToken(first["access_token"].(string)); err == nil {
		t.Fatal("a replaced connection's token still works")
	}
	if _, err := e.s.VerifyAccessToken(third["access_token"].(string)); err != nil {
		t.Fatal(err)
	}
	// Too late to change once decided.
	if code, _ := e.postJSON("/oauth/consent/"+cid+"/replace", map[string]any{"replace": true}); code != 409 {
		t.Fatalf("after the decision: %d", code)
	}
}

// Labels: the name alone, also for connections stored before labels were.
func TestGrantLabel(t *testing.T) {
	for in, want := range map[string]string{
		"Claude (claude.ai)": "Claude", "Claude": "Claude", "My App (beta)": "My App (beta)", "X (a b.c)": "X (a b.c)",
	} {
		if got := (&Grant{ClientName: in}).label(); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := (&Grant{ClientName: "Claude (claude.ai)", ClientLabel: "Claude"}).label(); got != "Claude" {
		t.Errorf("stored label: %q", got)
	}
}

func TestPendingLimit(t *testing.T) {
	e := newEnv(t, nil)
	id, _ := e.register("none")
	for i := 0; i < maxPending; i++ {
		e.authorize(id, newPKCE())
	}
	r := e.get(authorizeURL(id, newPKCE(), nil))
	loc, _ := url.Parse(r.Header.Get("Location"))
	if loc.Query().Get("error") != "temporarily_unavailable" {
		t.Fatalf("over the limit: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	e.now = e.now.Add(authzTTL + time.Second)
	if len(e.s.Pending()) != 0 {
		t.Fatal("pending requests did not expire")
	}
}

// ---- Client ID Metadata Documents ----

func TestCIMD(t *testing.T) {
	var doc map[string]any
	docSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(doc)
	}))
	defer docSrv.Close()
	clientID := docSrv.URL + "/oauth/claude-client.json"
	e := newEnv(t, func(o *Options) {
		o.CIMDHosts = []string{"127.0.0.1"}
		o.HTTPClient = docSrv.Client()
	})
	doc = map[string]any{"client_id": clientID, "client_name": "Claude", "redirect_uris": []string{ClaudeRedirectURI}, "token_endpoint_auth_method": "none"}

	p := newPKCE()
	cid := e.authorize(clientID, p)
	a, _ := e.s.Authorization(cid)
	if a.ClientName != "Claude (127.0.0.1)" {
		t.Fatalf("display name %q", a.ClientName)
	}
	code := e.approveWithPasskey(cid)
	if s, out := e.exchange(clientID, "", code, p); s != 200 {
		t.Fatalf("CIMD token: %d %v", s, out)
	}

	// Mismatched client_id in the document (fresh URL to bypass the cache).
	other := docSrv.URL + "/other.json"
	if r := e.get(authorizeURL(other, newPKCE(), nil)); r.StatusCode != 400 {
		t.Fatalf("mismatched document: %d", r.StatusCode)
	}
	// Hosts outside the allowlist are never fetched.
	if r := e.get(authorizeURL("https://evil.example/client.json", newPKCE(), nil)); r.StatusCode != 400 {
		t.Fatalf("foreign host: %d", r.StatusCode)
	}
}

func TestPublicOnlyClientRefusesLocalAddresses(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, err := publicOnlyClient().Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "refusing to connect") {
		t.Fatalf("got %v", err)
	}
}
