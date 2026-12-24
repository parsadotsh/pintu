package webapp

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"github.com/parsadotsh/pintu/internal/localauth"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/clientip"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/store"
)

const (
	testSecret = "appsecret"
	testOrigin = "https://sg.example.ts.net"
)

var b64 = base64.RawURLEncoding

// ---- a minimal software authenticator (ES256, "none" attestation) ----

type authenticator struct {
	key    *ecdsa.PrivateKey
	credID []byte
	rpID   string
	origin string
	count  uint32
	noUV   bool // simulate an authenticator that skipped user verification
}

func newAuthenticator(rpID, origin string) *authenticator {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id := make([]byte, 16)
	rand.Read(id)
	return &authenticator{key: k, credID: id, rpID: rpID, origin: origin}
}

func (a *authenticator) authData(attested bool) []byte {
	var b bytes.Buffer
	h := sha256.Sum256([]byte(a.rpID))
	b.Write(h[:])
	flags := byte(0x01 | 0x04) // UP | UV
	if a.noUV {
		flags = 0x01
	}
	if attested {
		flags |= 0x40
	}
	b.WriteByte(flags)
	a.count++
	binary.Write(&b, binary.BigEndian, a.count)
	if attested {
		b.Write(make([]byte, 16)) // AAGUID
		binary.Write(&b, binary.BigEndian, uint16(len(a.credID)))
		b.Write(a.credID)
		pub, _ := a.key.PublicKey.ECDH()
		raw := pub.Bytes() // 0x04 || X || Y
		cose, _ := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: raw[1:33], -3: raw[33:]})
		b.Write(cose)
	}
	return b.Bytes()
}

func (a *authenticator) clientData(typ, challenge string) []byte {
	cd, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": a.origin, "crossOrigin": false})
	return cd
}

func (a *authenticator) register(options json.RawMessage) map[string]any {
	var o struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	json.Unmarshal(options, &o)
	att, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": a.authData(true)})
	return map[string]any{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(a.clientData("webauthn.create", o.PublicKey.Challenge)),
			"attestationObject": b64.EncodeToString(att),
		},
		"clientExtensionResults": map[string]any{},
	}
}

func (a *authenticator) assert(options json.RawMessage) map[string]any {
	var o struct {
		PublicKey struct {
			Challenge string `json:"challenge"`
		} `json:"publicKey"`
	}
	json.Unmarshal(options, &o)
	ad := a.authData(false)
	cd := a.clientData("webauthn.get", o.PublicKey.Challenge)
	cdh := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), cdh[:]...))
	sig, _ := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	return map[string]any{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(cd),
			"authenticatorData": b64.EncodeToString(ad),
			"signature":         b64.EncodeToString(sig),
		},
		"clientExtensionResults": map[string]any{},
	}
}

// ---- harness ----

type env struct {
	t    *testing.T
	app  *App
	gate *gate.Gate
	srv  *httptest.Server
	auth *authenticator
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "db"), store.Keys{Master: store.NewKey(), TailscaleState: store.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	g := gate.New(gate.DefaultConfig(), nil, nil, nil)
	app := New(Options{Gate: g, Audit: audit.New(db, logger, 1000), DB: db, Logger: logger, PathSecret: testSecret})
	if err := app.SetOrigin(testOrigin); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)
	return &env{t: t, app: app, gate: g, srv: srv, auth: newAuthenticator("sg.example.ts.net", testOrigin)}
}

func (e *env) do(method, path string, body any, token string) (int, map[string]json.RawMessage) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+PathPrefix+testSecret+"/"+path, r)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]json.RawMessage
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func str(m map[string]json.RawMessage, k string) string {
	var s string
	json.Unmarshal(m[k], &s)
	return s
}

func (e *env) enroll() string {
	e.t.Helper()
	link, _, err := e.app.MintEnrollment()
	if err != nil {
		e.t.Fatal(err)
	}
	tok := link[strings.Index(link, "#enroll=")+len("#enroll="):]
	code, begin := e.do("POST", "api/enroll/begin", map[string]string{"token": tok}, "")
	if code != 200 {
		e.t.Fatalf("enroll/begin: %d %s", code, begin["error"])
	}
	code, fin := e.do("POST", "api/enroll/finish?ceremony="+str(begin, "ceremony"), e.auth.register(begin["options"]), "")
	if code != 200 {
		e.t.Fatalf("enroll/finish: %d %s", code, fin["error"])
	}
	return str(fin, "ui_token")
}

func (e *env) approve(id string) (int, map[string]json.RawMessage) {
	e.t.Helper()
	code, begin := e.do("POST", "api/auth/begin", map[string]string{"action": "approve", "target": id}, "")
	if code != 200 {
		return code, begin
	}
	return e.do("POST", "api/auth/finish?ceremony="+str(begin, "ceremony"), e.auth.assert(begin["options"]), "")
}

// ---- tests ----

func TestEnrollAndApprove(t *testing.T) {
	e := newEnv(t)
	if tok := e.enroll(); tok == "" {
		t.Fatal("no UI token after enrolment")
	}
	keys, _ := e.app.Passkeys()
	if len(keys) != 1 {
		t.Fatalf("%d passkeys", len(keys))
	}
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "deploy", "160.79.104.1")
	code, out := e.approve(r.ID)
	if code != 200 {
		t.Fatalf("approve: %d %s", code, out["error"])
	}
	got, _ := e.gate.Request(r.ID)
	// Approving unlocks the app right away.
	if got.State != gate.StateClaimed || got.ApprovedVia != gate.MethodPasskey {
		t.Fatalf("request after approval: %+v", got)
	}
	if _, ok := e.gate.Unlocked("grant_1"); !ok {
		t.Fatal("approval didn't unlock the app")
	}
	if str(out, "ui_token") == "" {
		t.Fatal("approval should also unlock the page")
	}
}

func TestEnrollmentTokenSingleUse(t *testing.T) {
	e := newEnv(t)
	link, _, _ := e.app.MintEnrollment()
	tok := link[strings.Index(link, "#enroll=")+8:]
	_, begin := e.do("POST", "api/enroll/begin", map[string]string{"token": tok}, "")
	e.do("POST", "api/enroll/finish?ceremony="+str(begin, "ceremony"), e.auth.register(begin["options"]), "")
	if code, _ := e.do("POST", "api/enroll/begin", map[string]string{"token": tok}, ""); code != 403 {
		t.Fatalf("reused enrolment token: %d", code)
	}
	if code, _ := e.do("POST", "api/enroll/begin", map[string]string{"token": "guess"}, ""); code != 403 {
		t.Fatalf("made-up token: %d", code)
	}
}

func TestAssertionBoundToAction(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	a, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "a", "")
	b, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "b", "")
	// Begin an approval for A, then try to finish it with a signature over B's challenge.
	_, beginA := e.do("POST", "api/auth/begin", map[string]string{"action": "approve", "target": a.ID}, "")
	_, beginB := e.do("POST", "api/auth/begin", map[string]string{"action": "approve", "target": b.ID}, "")
	code, _ := e.do("POST", "api/auth/finish?ceremony="+str(beginA, "ceremony"), e.auth.assert(beginB["options"]), "")
	if code != 403 {
		t.Fatalf("signature for B accepted for A: %d", code)
	}
	if ra, _ := e.gate.Request(a.ID); ra.State != gate.StatePending {
		t.Fatal("A was approved by a mismatched signature")
	}
	if rb, _ := e.gate.Request(b.ID); rb.State != gate.StatePending {
		t.Fatal("B was approved")
	}
}

func TestCeremonySingleUse(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	_, begin := e.do("POST", "api/auth/begin", map[string]string{"action": "sign_in"}, "")
	assertion := e.auth.assert(begin["options"])
	if code, _ := e.do("POST", "api/auth/finish?ceremony="+str(begin, "ceremony"), assertion, ""); code != 200 {
		t.Fatal("first use failed")
	}
	if code, _ := e.do("POST", "api/auth/finish?ceremony="+str(begin, "ceremony"), assertion, ""); code == 200 {
		t.Fatal("replayed assertion accepted")
	}
	_ = r
}

func TestUserVerificationRequired(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	e.auth.noUV = true
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	if code, _ := e.approve(r.ID); code != 403 {
		t.Fatalf("assertion without user verification: %d", code)
	}
}

func TestWrongOriginRejected(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	e.auth.origin = "https://phish.example"
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	if code, _ := e.approve(r.ID); code != 403 {
		t.Fatalf("assertion from another origin: %d", code)
	}
}

func TestUnknownCredentialRejected(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	e.auth = newAuthenticator("sg.example.ts.net", testOrigin) // never enrolled
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	if code, _ := e.approve(r.ID); code != 403 {
		t.Fatalf("unenrolled authenticator: %d", code)
	}
}

func TestFirstApprovalWinsAcrossMethods(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	_, begin := e.do("POST", "api/auth/begin", map[string]string{"action": "approve", "target": r.ID}, "")
	e.gate.Approve(r.ID, gate.MethodLocal, 0) // Touch ID approves while the phone is mid-ceremony
	code, out := e.do("POST", "api/auth/finish?ceremony="+str(begin, "ceremony"), e.auth.assert(begin["options"]), "")
	if code != 409 || !strings.Contains(str(out, "error"), "already approved on the computer ("+localauth.Name+")") {
		t.Fatalf("%d %s", code, out["error"])
	}
	got, _ := e.gate.Request(r.ID)
	if got.ApprovedVia != gate.MethodLocal {
		t.Fatalf("approval method overwritten: %+v", got)
	}
}

func TestLockedEndpointsNeedUIToken(t *testing.T) {
	e := newEnv(t)
	tok := e.enroll()
	for _, p := range []string{"api/overview", "api/audit"} {
		if code, _ := e.do("GET", p, nil, ""); code != 401 {
			t.Errorf("%s without token: %d", p, code)
		}
		if code, _ := e.do("GET", p, nil, "bogus"); code != 401 {
			t.Errorf("%s with bogus token: %d", p, code)
		}
		if code, _ := e.do("GET", p, nil, tok); code != 200 {
			t.Errorf("%s with token: %d", p, code)
		}
	}
	if code, _ := e.do("POST", "api/sessions/revoke-all", map[string]any{}, ""); code != 401 {
		t.Errorf("revoke-all without token: %d", code)
	}
	e.do("POST", "api/lock", map[string]any{}, tok)
	if code, _ := e.do("GET", "api/overview", nil, tok); code != 401 {
		t.Error("token still valid after lock")
	}
}

func TestDenyWithRequestID(t *testing.T) {
	e := newEnv(t)
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	if code, _ := e.do("POST", "api/requests/"+r.ID+"/deny", map[string]any{}, ""); code != 200 {
		t.Fatalf("deny: %d", code)
	}
	if got, _ := e.gate.Request(r.ID); got.State != gate.StateDenied {
		t.Fatal("not denied")
	}
	code, out := e.do("POST", "api/requests/"+r.ID+"/deny", map[string]any{}, "")
	if code != 409 || !strings.Contains(str(out, "error"), "denied") {
		t.Fatalf("second deny: %d %s", code, out["error"])
	}
}

func TestWrongSecretPath(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/", "/app/", "/app/nope/", "/app/nope/api/status", "/app/" + testSecret + "x/"} {
		resp, err := http.Get(e.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
}

func TestStaticAndHeaders(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{
		PathPrefix + testSecret + "/", PathPrefix + testSecret + "/app.js", PathPrefix + testSecret + "/manifest.webmanifest",
		AssetPrefix + "app.css", AssetPrefix + "webauthn.js", AssetPrefix + "ui.js", AssetPrefix + "request.js", AssetPrefix + "icon-180.png",
		RequestPrefix + "req_aaaaaaaaaaaaaaaaaaaaaaaaaa",
	} {
		resp, err := http.Get(e.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%q: %d", p, resp.StatusCode)
		}
		if resp.Header.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
			t.Errorf("%q: missing security headers", p)
		}
	}
}

func TestCrossSiteRequestsRejected(t *testing.T) {
	e := newEnv(t)
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	req, _ := http.NewRequest("POST", e.srv.URL+PathPrefix+testSecret+"/api/requests/"+r.ID+"/deny", strings.NewReader("{}"))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("cross-site POST: %d", resp.StatusCode)
	}
}

func TestDeviceName(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1": "iPhone · Safari",
		"Mozilla/5.0 (Linux; Android 15) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Mobile Safari/537.36":                                "Android · Chrome",
		"": "Unknown device",
	} {
		if got := deviceName(ua); got != want {
			t.Errorf("%q → %q, want %q", ua, got, want)
		}
	}
}

func TestTailnetOnly(t *testing.T) {
	e := newEnv(t)
	e.app.opts.TailnetOnly = true
	// Tag each request with a route, as the Funnel listener does.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := clientip.Route(r.Header.Get("X-Test-Route"))
		e.app.ServeHTTP(w, r.WithContext(clientip.WithRoute(r.Context(), route)))
	}))
	defer srv.Close()
	for route, want := range map[clientip.Route]int{clientip.RouteFunnel: 404, clientip.RouteTailnet: 200, clientip.RouteLocal: 200} {
		req, _ := http.NewRequest("GET", srv.URL+PathPrefix+testSecret+"/api/status", nil)
		req.Header.Set("X-Test-Route", string(route))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", route, resp.StatusCode, want)
		}
	}
}

// The phone page's sign-in lasts like an app's (it only shows things and
// locks; unlocking asks for the passkey again): 30 days without use, kept
// across a restart, and ended everywhere when a passkey is removed.
func TestPhoneSignInLasts(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	e.app.opts.Now = func() time.Time { return now }
	tok := e.app.issueUIToken()
	ok := func(a *App) bool {
		req, _ := http.NewRequest("GET", "/", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		return a.checkUIToken(req)
	}
	now = now.Add(29 * 24 * time.Hour)
	if !ok(e.app) {
		t.Fatal("signed out within 30 days of use")
	}
	// A restart: the same database, a new App.
	again := New(Options{Gate: e.gate, DB: e.app.opts.DB, Logger: e.app.opts.Logger, PathSecret: testSecret, Now: e.app.opts.Now})
	if !ok(again) {
		t.Fatal("signed out by a restart")
	}
	now = now.Add(31 * 24 * time.Hour)
	if ok(again) {
		t.Fatal("still signed in after 31 days unused")
	}
	tok = again.issueUIToken()
	if err := again.DeletePasskey("nope"); err != nil {
		t.Fatal(err)
	}
	if ok(again) {
		t.Fatal("still signed in after a passkey was removed")
	}
}
