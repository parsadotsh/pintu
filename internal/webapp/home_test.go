package webapp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/gate"
)

// raw calls any path on the test server (do() is for the phone page's own).
func (e *env) raw(method, path string, body any, h map[string]string) (int, map[string]json.RawMessage) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, r)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range h {
		req.Header.Set(k, v)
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

func (e *env) homeLink() string {
	e.t.Helper()
	link, exp, err := e.app.MintHomeLink()
	if err != nil {
		e.t.Fatal(err)
	}
	if left := exp.Sub(e.app.opts.Now()); !strings.HasPrefix(link, testOrigin+HomePrefix) || left > homeLinkTTL || left < homeLinkTTL-time.Second {
		e.t.Fatalf("link %q, expires %v", link, exp)
	}
	return strings.TrimPrefix(link, testOrigin)
}

// openHome signs in through a /h/ link with the passkey.
func (e *env) openHome(path string) (int, map[string]json.RawMessage) {
	e.t.Helper()
	code, begin := e.raw("POST", path+"/passkey/begin", map[string]any{}, nil)
	if code != 200 {
		return code, begin
	}
	return e.raw("POST", path+"/passkey/finish?ceremony="+str(begin, "ceremony"), e.auth.assert(begin["options"]), nil)
}

// A /h/ link opens the phone page after a passkey, more than once, for 15
// minutes; it never shows the page's address before that.
func TestHomeLink(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	e.app.opts.Now = func() time.Time { return now }
	e.enroll()
	path := e.homeLink()

	code, info := e.raw("GET", path+"/info", nil, nil)
	if code != 200 || string(info["passkeys"]) != "true" || !strings.HasPrefix(str(info, "qr"), "data:image/") {
		t.Fatalf("info: %d %v", code, info)
	}
	if bytes.Contains(info["qr"], []byte(testSecret)) || strings.Contains(string(mustJSON(info)), testSecret) {
		t.Fatal("the link's info reveals the page's address")
	}
	// Twice: the Claude app's browser, then Safari.
	for i := range 2 {
		code, out := e.openHome(path)
		if code != 200 || str(out, "url") != e.app.URL() || str(out, "ui_token") == "" {
			t.Fatalf("open %d: %d %v", i, code, out)
		}
		if c, _ := e.do("GET", "api/overview", nil, str(out, "ui_token")); c != 200 {
			t.Fatalf("signed in through the link, but overview says %d", c)
		}
	}
	now = now.Add(homeLinkTTL + time.Second)
	if code, out := e.raw("GET", path+"/info", nil, nil); code != 404 || !strings.Contains(str(out, "error"), "expired") {
		t.Fatalf("expired link info: %d %v", code, out)
	}
	if code, _ := e.raw("POST", path+"/passkey/begin", map[string]any{}, nil); code != 404 {
		t.Fatalf("expired link begin: %d", code)
	}
	// The page itself still loads (and says so); bad tokens get a bare 404.
	for p, want := range map[string]int{path: 200, HomePrefix + "AAAAAAAAAAAAAAAAAAAAAA": 200, HomePrefix + "short": 404, HomePrefix + "AAAAAAAAAAAAAAAAAAAAAA/nope": 404} {
		resp, err := http.Get(e.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", p, resp.StatusCode, want)
		}
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// A passkey ceremony is bound to its link: one begun for another link, or
// for the phone page's own sign-in, doesn't open it.
func TestHomeLinkCeremonyBound(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	a, b := e.homeLink(), e.homeLink()
	_, beginA := e.raw("POST", a+"/passkey/begin", map[string]any{}, nil)
	if code, _ := e.raw("POST", b+"/passkey/finish?ceremony="+str(beginA, "ceremony"), e.auth.assert(beginA["options"]), nil); code != 400 {
		t.Fatalf("link A's ceremony opened link B: %d", code)
	}
	_, signIn := e.do("POST", "api/auth/begin", map[string]string{"action": "sign_in"}, "")
	if code, _ := e.raw("POST", a+"/passkey/finish?ceremony="+str(signIn, "ceremony"), e.auth.assert(signIn["options"]), nil); code != 400 {
		t.Fatalf("the phone page's sign-in opened a link: %d", code)
	}
	// Approving a request needs its own ceremony too.
	r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	_, begin := e.raw("POST", a+"/passkey/begin", map[string]any{}, nil)
	if code, _ := e.raw("POST", RequestPrefix+r.ID+"/passkey/finish?ceremony="+str(begin, "ceremony"), e.auth.assert(begin["options"]), nil); code == 200 {
		t.Fatal("a link's ceremony approved a request")
	}
}

// No passkey, no page: the link says so (and never offers to add one).
func TestHomeLinkWithoutPasskey(t *testing.T) {
	e := newEnv(t)
	path := e.homeLink()
	if code, info := e.raw("GET", path+"/info", nil, nil); code != 200 || string(info["passkeys"]) != "false" {
		t.Fatalf("info: %d %v", code, info)
	}
	if code, _ := e.raw("POST", path+"/passkey/begin", map[string]any{}, nil); code == 200 {
		t.Fatal("a ceremony began with no passkey")
	}
	if code, _ := e.raw("POST", path+"/enroll/begin", map[string]any{}, nil); code != 404 {
		t.Fatalf("enrolment through a link: %d", code)
	}
}

// After approving with a passkey on the request page, the owner can go on
// to the phone page once, without a second passkey; not once a phone runs
// Pintu from its Home Screen.
func TestRequestPageHandoff(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	approve := func() (string, map[string]json.RawMessage) {
		r, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
		_, begin := e.raw("POST", RequestPrefix+r.ID+"/passkey/begin", map[string]any{}, nil)
		code, out := e.raw("POST", RequestPrefix+r.ID+"/passkey/finish?ceremony="+str(begin, "ceremony"), e.auth.assert(begin["options"]), nil)
		if code != 200 {
			t.Fatalf("approve: %d %v", code, out)
		}
		e.gate.RevokeAll()
		return r.ID, out
	}
	id, out := approve()
	handoff := str(out, "handoff")
	if handoff == "" {
		t.Fatal("no handoff after approving")
	}
	other, _ := e.gate.CreateRequest(gate.App{ID: "grant_1", Name: "Claude"}, "", "")
	if code, _ := e.raw("POST", RequestPrefix+other.ID+"/home", map[string]string{"handoff": handoff}, nil); code != 403 {
		t.Fatalf("handoff used for another request: %d", code)
	}
	// That spent it (single use, whatever the outcome).
	id, out = approve()
	handoff = str(out, "handoff")
	code, home := e.raw("POST", RequestPrefix+id+"/home", map[string]string{"handoff": handoff}, nil)
	if code != 200 || str(home, "url") != e.app.URL() || str(home, "ui_token") == "" {
		t.Fatalf("handoff: %d %v", code, home)
	}
	if code, _ := e.raw("POST", RequestPrefix+id+"/home", map[string]string{"handoff": handoff}, nil); code != 403 {
		t.Fatalf("handoff reused: %d", code)
	}
	if code, _ := e.raw("POST", RequestPrefix+id+"/home", map[string]string{"handoff": ""}, nil); code != 403 {
		t.Fatalf("empty handoff: %d", code)
	}
	// The phone page, opened from the Home Screen, says so: no more offers.
	if c, _ := e.do("GET", "api/overview", nil, str(home, "ui_token")); c != 200 || e.app.HomeScreens() != 0 {
		t.Fatalf("a browser sign-in counted as the Home Screen: %d", e.app.HomeScreens())
	}
	req, _ := http.NewRequest("GET", e.srv.URL+PathPrefix+testSecret+"/api/overview", nil)
	req.Header.Set("Authorization", "Bearer "+str(home, "ui_token"))
	req.Header.Set("X-Pintu-Home", "1")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Fatalf("overview from the Home Screen: %v", err)
	}
	if e.app.HomeScreens() != 1 {
		t.Fatalf("HomeScreens = %d", e.app.HomeScreens())
	}
	if _, out := approve(); str(out, "handoff") != "" {
		t.Fatal("offered the Home Screen again")
	}
	// Kept across a restart; gone when the phone signs out.
	again := New(Options{Gate: e.gate, DB: e.app.opts.DB, Logger: e.app.opts.Logger, PathSecret: testSecret})
	if again.HomeScreens() != 1 {
		t.Fatal("the Home Screen sign-in was forgotten by a restart")
	}
	e.do("POST", "api/lock", map[string]any{}, str(home, "ui_token"))
	if e.app.HomeScreens() != 0 {
		t.Fatal("still counted after signing out")
	}
}

func TestHomeLinkTailnetOnly(t *testing.T) {
	e := newEnv(t)
	e.enroll()
	path := e.homeLink()
	e.app.opts.TailnetOnly = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := clientip.Route(r.Header.Get("X-Test-Route"))
		e.app.ServeHTTP(w, r.WithContext(clientip.WithRoute(r.Context(), route)))
	}))
	defer srv.Close()
	for route, want := range map[clientip.Route]int{clientip.RouteFunnel: 404, clientip.RouteTailnet: 200} {
		req, _ := http.NewRequest("GET", srv.URL+path+"/info", nil)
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
