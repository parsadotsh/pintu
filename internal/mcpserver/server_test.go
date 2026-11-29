package mcpserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/store"
	"github.com/parsadotsh/session-gate/internal/tools"
)

const (
	testSecret = "s3cr3t-path"
	testKey    = "sgk_test_key"
)

type fakeTOTP struct {
	enrolled bool
	good     string
	used     map[string]bool
}

func (f *fakeTOTP) Enrolled() bool { return f.enrolled }
func (f *fakeTOTP) Verify(code string) (bool, error) {
	if code == f.good && !f.used[code] {
		f.used[code] = true
		return true, nil
	}
	return false, nil
}

type env struct {
	t     *testing.T
	srv   *Server
	gate  *gate.Gate
	audit *audit.Log
	http  *httptest.Server
	home  string
	totp  *fakeTOTP
}

func newEnv(t *testing.T, mutate func(*Options)) *env {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "db"), store.Keys{Master: store.NewKey(), TailscaleState: store.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	home := filepath.Join(dir, "home")
	os.Mkdir(home, 0o755)
	tcfg := tools.DefaultConfig()
	tcfg.HomeDir = home
	tcfg.Shell = []string{"/bin/sh", "-c"}
	tcfg.OutputDir = filepath.Join(dir, "outputs")
	ft := &fakeTOTP{enrolled: true, good: "123456", used: map[string]bool{}}
	opts := Options{
		Gate:   gate.New(gate.DefaultConfig(), nil, nil, nil),
		Tools:  tools.New(tcfg),
		Audit:  audit.New(db, logger, 1000),
		TOTP:   ft,
		Logger: logger,
		Credentials: func() Credentials {
			return Credentials{PathSecret: testSecret, Key: testKey, Mode: ModeKey}
		},
		RequestURL:   func(id string) string { return "https://example.test/r/" + id },
		ApprovalWait: 50 * time.Millisecond,
		Version:      "test",
	}
	if mutate != nil {
		mutate(&opts)
	}
	s := New(opts)
	hs := httptest.NewServer(s)
	t.Cleanup(hs.Close)
	return &env{t: t, srv: s, gate: opts.Gate, audit: opts.Audit, http: hs, home: home, totp: ft}
}

type headerRT struct {
	h    http.Header
	next http.RoundTripper
}

func (rt headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range rt.h {
		r.Header[k] = v
	}
	return rt.next.RoundTrip(r)
}

func (e *env) client(headers map[string]string) *mcp.ClientSession {
	e.t.Helper()
	h := http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   e.http.URL + PathPrefix + testSecret,
		HTTPClient: &http.Client{Transport: headerRT{h, http.DefaultTransport}},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		e.t.Fatalf("connect: %v", err)
	}
	e.t.Cleanup(func() { cs.Close() })
	return cs
}

func (e *env) authed() *mcp.ClientSession {
	return e.client(map[string]string{"Authorization": "Bearer " + testKey})
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

var (
	reqIDRe = regexp.MustCompile(`request_id: (req_[a-z0-9]+)`)
	tokenRe = regexp.MustCompile(`session_token: (sgs_[a-z0-9]+)`)
)

func (e *env) startApproved(cs *mcp.ClientSession) string {
	e.t.Helper()
	out, isErr := call(e.t, cs, "start_session", map[string]any{"reason": "testing"})
	m := reqIDRe.FindStringSubmatch(out)
	if isErr || m == nil {
		e.t.Fatalf("start_session: %q", out)
	}
	if _, err := e.gate.Approve(m[1], gate.MethodPasskey); err != nil {
		e.t.Fatal(err)
	}
	out, isErr = call(e.t, cs, "start_session", map[string]any{"request_id": m[1]})
	tm := tokenRe.FindStringSubmatch(out)
	if isErr || tm == nil {
		e.t.Fatalf("claim: %q", out)
	}
	return tm[1]
}

func get(t *testing.T, url string, h map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// ---- HTTP layer ----

func TestWrongPathIs404(t *testing.T) {
	e := newEnv(t, nil)
	auth := map[string]string{"Authorization": "Bearer " + testKey}
	for _, p := range []string{"/", "/mcp", "/mcp/", "/mcp/wrong", "/mcp/" + testSecret + "x", "/mcp/" + testSecret + "/extra"} {
		if code := get(t, e.http.URL+p, auth); code != http.StatusNotFound {
			t.Errorf("%s: %d", p, code)
		}
	}
}

func TestConnectorKey(t *testing.T) {
	e := newEnv(t, nil)
	url := e.http.URL + PathPrefix + testSecret
	for name, h := range map[string]map[string]string{
		"missing":      {},
		"wrong bearer": {"Authorization": "Bearer nope"},
		"no scheme":    {"Authorization": testKey},
		"wrong x-api":  {"X-API-Key": "nope"},
	} {
		if code := get(t, url, h); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, code)
		}
	}
	for name, h := range map[string]map[string]string{
		"bearer":    {"Authorization": "Bearer " + testKey},
		"x-api-key": {"X-API-Key": testKey},
	} {
		if code := get(t, url, h); code == http.StatusForbidden || code == http.StatusNotFound {
			t.Errorf("%s: %d", name, code)
		}
	}
}

func TestConnectorKeyOptional(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.Credentials = func() Credentials { return Credentials{PathSecret: testSecret, Key: testKey, Mode: ModeURL} }
	})
	cs := e.client(nil)
	if out, isErr := call(t, cs, "start_session", nil); isErr {
		t.Fatalf("URL-only mode rejected: %s", out)
	}
}

func TestConnectorKeyLockout(t *testing.T) {
	e := newEnv(t, nil)
	url := e.http.URL + PathPrefix + testSecret
	for i := 0; i < 10; i++ {
		get(t, url, map[string]string{"X-API-Key": "wrong"})
	}
	if code := get(t, url, map[string]string{"X-API-Key": testKey}); code != http.StatusTooManyRequests {
		t.Fatalf("after 10 wrong keys even the right key should be locked out; got %d", code)
	}
	items, _ := e.audit.Page(0, 100)
	var lockouts int
	for _, it := range items {
		if it.Event == audit.EventLockout {
			lockouts++
		}
	}
	if lockouts == 0 {
		t.Fatal("lockout not audited")
	}
}

func TestAllowlist(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Allowlist = []netip.Prefix{netip.MustParsePrefix("160.79.104.0/21")} })
	// httptest connects from 127.0.0.1, which is not in the list.
	if code := get(t, e.http.URL+PathPrefix+testSecret, map[string]string{"X-API-Key": testKey}); code != http.StatusNotFound {
		t.Fatalf("got %d", code)
	}
	e2 := newEnv(t, func(o *Options) { o.Allowlist = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")} })
	if code := get(t, e2.http.URL+PathPrefix+testSecret, map[string]string{"X-API-Key": testKey}); code == http.StatusNotFound {
		t.Fatal("allowed source rejected")
	}
}

func TestSpoofedSourceHeaderIgnored(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.client(map[string]string{"Authorization": "Bearer " + testKey, sourceHeader: "160.79.104.1"})
	call(t, cs, "start_session", nil)
	items, _ := e.audit.Page(0, 1)
	if items[0].Source != "127.0.0.1" {
		t.Fatalf("source = %q", items[0].Source)
	}
}

// ---- session flow ----

func TestToolsRequireSession(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	for tool, args := range map[string]map[string]any{
		"run_command": {"command": "id"},
		"read_file":   {"path": "x"},
		"write_file":  {"path": "x", "content": ""},
	} {
		// The schema marks session_token as required.
		out, isErr := call(t, cs, tool, args)
		if !isErr || !strings.Contains(out, "session_token") {
			t.Errorf("%s without token: %q", tool, out)
		}
		for _, tok := range []string{"", "sgs_bogus"} {
			args["session_token"] = tok
			out, isErr = call(t, cs, tool, args)
			if !isErr || !strings.Contains(out, "start_session") || !strings.Contains(out, "Do not retry automatically") {
				t.Errorf("%s with token %q: isErr=%v %q", tool, tok, isErr, out)
			}
		}
	}
	if n, _ := e.audit.Page(0, 100); len(n) != 6 {
		t.Fatalf("denied calls audited: %d, want 6", len(n))
	}
}

func TestPendingFlow(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, isErr := call(t, cs, "start_session", map[string]any{"reason": "fix the build"})
	if isErr || !strings.Contains(out, "Verification code:") || !strings.Contains(out, "Then call start_session with request_id") || !strings.Contains(out, "Approval link: https://example.test/r/req_") {
		t.Fatalf("%q", out)
	}
	id := reqIDRe.FindStringSubmatch(out)[1]
	r, _ := e.gate.Request(id)
	if r.Reason != "fix the build" || !strings.Contains(out, r.Code) {
		t.Fatalf("request %+v", r)
	}

	out, isErr = call(t, cs, "start_session", map[string]any{"request_id": id})
	if isErr || !strings.Contains(out, "still waiting") || tokenRe.MatchString(out) {
		t.Fatalf("claim while pending: %q", out)
	}

	e.gate.Approve(id, gate.MethodPasskey)
	out, _ = call(t, cs, "start_session", map[string]any{"request_id": id})
	if !tokenRe.MatchString(out) || !strings.Contains(out, "approved with a passkey") {
		t.Fatalf("claim: %q", out)
	}
	out, isErr = call(t, cs, "start_session", map[string]any{"request_id": id})
	if !isErr || !strings.Contains(out, "already issued") {
		t.Fatalf("second claim: %q", out)
	}
}

func TestDeniedRequest(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "start_session", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	e.gate.Deny(id)
	out, isErr := call(t, cs, "start_session", map[string]any{"request_id": id})
	if !isErr || !strings.Contains(out, "denied") {
		t.Fatalf("%q", out)
	}
}

func TestTOTPApproval(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "start_session", nil)
	if !strings.Contains(out, "authenticator app") {
		t.Fatalf("TOTP hint missing: %q", out)
	}
	id := reqIDRe.FindStringSubmatch(out)[1]
	out, isErr := call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "000000"})
	if !isErr || !strings.Contains(out, "Wrong") {
		t.Fatalf("wrong code: %q", out)
	}
	out, isErr = call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "123456"})
	if isErr || !strings.Contains(out, "approved with an authenticator code") || !tokenRe.MatchString(out) {
		t.Fatalf("good code: %q", out)
	}
}

func TestTOTPWrongCodesCancelRequest(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "start_session", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	for i := 0; i < 3; i++ {
		out, _ = call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "000000"})
	}
	if !strings.Contains(out, "was cancelled") {
		t.Fatalf("%q", out)
	}
	out, isErr := call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "123456"})
	if !isErr || tokenRe.MatchString(out) {
		t.Fatalf("cancelled request still approvable: %q", out)
	}
}

func TestTOTPGlobalLockout(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	// 5 failures across two requests (each request dies after 3).
	for i := 0; i < 2; i++ {
		out, _ := call(t, cs, "start_session", nil)
		id := reqIDRe.FindStringSubmatch(out)[1]
		for j := 0; j < 3 && i*3+j < 5; j++ {
			call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "000000"})
		}
	}
	out, _ := call(t, cs, "start_session", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	out, isErr := call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "123456"})
	if !isErr || !strings.Contains(out, "locked") {
		t.Fatalf("correct code during lockout: %q", out)
	}
}

func TestTOTPNotEnrolled(t *testing.T) {
	e := newEnv(t, nil)
	e.totp.enrolled = false
	cs := e.authed()
	out, _ := call(t, cs, "start_session", nil)
	if strings.Contains(out, "authenticator") {
		t.Fatalf("mentions TOTP although not enrolled: %q", out)
	}
	id := reqIDRe.FindStringSubmatch(out)[1]
	out, isErr := call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "123456"})
	if !isErr || !strings.Contains(out, "not set up") {
		t.Fatalf("%q", out)
	}
}

func TestRunCommandAndFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	e := newEnv(t, nil)
	cs := e.authed()
	tok := e.startApproved(cs)

	out, isErr := call(t, cs, "run_command", map[string]any{"session_token": tok, "command": "echo hi; echo oops >&2; exit 2"})
	if isErr || !strings.Contains(out, "Exit code 2") || !strings.Contains(out, "stdout (3 bytes):\nhi\n") || !strings.Contains(out, "oops") {
		t.Fatalf("run_command: %q", out)
	}

	out, isErr = call(t, cs, "write_file", map[string]any{"session_token": tok, "path": "notes/a.txt", "content": "hello", "create_dirs": true})
	if isErr || !strings.Contains(out, "Wrote 5 bytes") || !strings.Contains(out, "(new file)") {
		t.Fatalf("write_file: %q", out)
	}
	out, isErr = call(t, cs, "read_file", map[string]any{"session_token": tok, "path": "~/notes/a.txt"})
	if isErr || !strings.HasSuffix(out, ":\nhello") {
		t.Fatalf("read_file: %q", out)
	}
	out, isErr = call(t, cs, "read_file", map[string]any{"session_token": tok, "path": "missing"})
	if !isErr || !strings.Contains(out, "no such file") {
		t.Fatalf("read missing: %q", out)
	}

	// Every call is in the audit log, with the session id.
	items, _ := e.audit.Page(0, 100)
	var calls int
	for _, it := range items {
		if it.Event == audit.EventToolCall && it.SessionID != "" {
			calls++
		}
	}
	if calls != 4 {
		t.Fatalf("audited %d tool calls, want 4", calls)
	}

	out, _ = call(t, cs, "end_session", map[string]any{"session_token": tok})
	if out != "Session ended." {
		t.Fatalf("end_session: %q", out)
	}
	out, isErr = call(t, cs, "run_command", map[string]any{"session_token": tok, "command": "id"})
	if !isErr || !strings.Contains(out, "ended by Claude") {
		t.Fatalf("after end: %q", out)
	}
}

func TestRevokedSessionMessage(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	tok := e.startApproved(cs)
	e.gate.RevokeAll()
	out, isErr := call(t, cs, "run_command", map[string]any{"session_token": tok, "command": "id"})
	if !isErr || !strings.Contains(out, "revoked by the owner") {
		t.Fatalf("%q", out)
	}
}

func TestTokenLockout(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	tok := e.startApproved(cs)
	for i := 0; i < 20; i++ {
		call(t, cs, "read_file", map[string]any{"session_token": "sgs_guess", "path": "x"})
	}
	out, isErr := call(t, cs, "read_file", map[string]any{"session_token": tok, "path": "x"})
	if !isErr || !strings.Contains(out, "Too many invalid session tokens") {
		t.Fatalf("%q", out)
	}
}

func TestStartSessionRateLimit(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	var last string
	for i := 0; i < 8; i++ {
		out, _ := call(t, cs, "start_session", nil)
		if id := reqIDRe.FindStringSubmatch(out); id != nil {
			e.gate.Deny(id[1]) // keep MaxPending from being the limit
		}
		last = out
	}
	if !strings.Contains(last, "Too many session requests") {
		t.Fatalf("%q", last)
	}
}

func TestToolListAndInstructions(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "end_session,read_file,run_command,start_session,write_file" {
		t.Fatalf("tools: %v", names)
	}
	if ir := cs.InitializeResult(); ir != nil && !strings.Contains(ir.Instructions, "that call waits until the user approves") {
		t.Fatalf("instructions: %q", ir.Instructions)
	}
}

// start_session(request_id) waits for the decision and returns as soon as
// the user approves, so Claude carries on without being told.
func TestClaimWaitsForApproval(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.ApprovalWait = 10 * time.Second })
	cs := e.authed()
	out, _ := call(t, cs, "start_session", map[string]any{"reason": "wait test"})
	id := reqIDRe.FindStringSubmatch(out)[1]
	go func() {
		time.Sleep(300 * time.Millisecond)
		e.gate.Approve(id, gate.MethodPasskey)
	}()
	start := time.Now()
	out, isErr := call(t, cs, "start_session", map[string]any{"request_id": id})
	if isErr || !tokenRe.MatchString(out) {
		t.Fatalf("after approval: %q", out)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Fatalf("returned after %v; want right after the approval", d)
	}

	// A denial ends the wait too.
	out, _ = call(t, cs, "start_session", map[string]any{"reason": "deny test"})
	id = reqIDRe.FindStringSubmatch(out)[1]
	go func() {
		time.Sleep(200 * time.Millisecond)
		e.gate.Deny(id)
	}()
	start = time.Now()
	out, isErr = call(t, cs, "start_session", map[string]any{"request_id": id})
	if !isErr || !strings.Contains(out, "denied") || time.Since(start) > 3*time.Second {
		t.Fatalf("after denial: %q (%v)", out, time.Since(start))
	}
}

func TestPreemptiveCodeStartsSessionImmediately(t *testing.T) {
	e := newEnv(t, nil)
	var created int
	e.gate.OnEvent = func(ev gate.Event) {
		if ev.Kind == gate.EventRequestCreated {
			created++
		}
	}
	cs := e.authed()
	out, isErr := call(t, cs, "start_session", map[string]any{"reason": "voice chat", "totp_code": "123456"})
	m := tokenRe.FindStringSubmatch(out)
	if isErr || m == nil || !strings.Contains(out, "approved with an authenticator code") {
		t.Fatalf("%q", out)
	}
	if created != 0 || len(e.gate.Pending()) != 0 {
		t.Fatal("a pre-emptive code must not create a pending request (or send a push)")
	}
	if out, isErr := call(t, cs, "read_file", map[string]any{"session_token": m[1], "path": "nope"}); !isErr || !strings.Contains(out, "no such file") {
		t.Fatalf("token unusable: %q", out)
	}
	// Replay: the same code again is rejected (the fake verifier tracks use).
	out, isErr = call(t, cs, "start_session", map[string]any{"totp_code": "123456"})
	if !isErr || tokenRe.MatchString(out) || !strings.Contains(out, "already-used") {
		t.Fatalf("replayed code: %q", out)
	}
}

func TestPreemptiveWrongCode(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, isErr := call(t, cs, "start_session", map[string]any{"totp_code": "000000"})
	if !isErr || !strings.Contains(out, "Do not retry automatically") || !strings.Contains(out, "without totp_code") {
		t.Fatalf("%q", out)
	}
	if len(e.gate.Pending()) != 0 {
		t.Fatal("wrong code must not fall back to a pending request by itself")
	}
	// Lockout after 5 failures, even for the right code.
	for i := 0; i < 4; i++ {
		call(t, cs, "start_session", map[string]any{"totp_code": "000000"})
	}
	out, isErr = call(t, cs, "start_session", map[string]any{"totp_code": "123456"})
	if !isErr || !strings.Contains(out, "locked") {
		t.Fatalf("during lockout: %q", out)
	}
	// Push approval still works while code entry is locked.
	out, _ = call(t, cs, "start_session", nil)
	if !reqIDRe.MatchString(out) {
		t.Fatalf("fallback request: %q", out)
	}
}

func TestPreemptiveCodeNotEnrolled(t *testing.T) {
	e := newEnv(t, nil)
	e.totp.enrolled = false
	cs := e.authed()
	out, isErr := call(t, cs, "start_session", map[string]any{"totp_code": "123456"})
	if !isErr || !strings.Contains(out, "not set up") {
		t.Fatalf("%q", out)
	}
}

func TestCodeAfterAnotherMethodApproved(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "start_session", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	e.gate.Approve(id, gate.MethodLocal) // Touch ID wins the race
	out, isErr := call(t, cs, "start_session", map[string]any{"request_id": id, "totp_code": "000000"})
	if isErr || !strings.Contains(out, "Touch ID") || !tokenRe.MatchString(out) {
		t.Fatalf("first approval should win regardless of the code: %q", out)
	}
}

func TestApprovalWaysInMessage(t *testing.T) {
	var ap Approvers
	e := newEnv(t, func(o *Options) { o.Approvers = func() Approvers { return ap } })
	e.totp.enrolled = false
	cs := e.authed()

	// Nothing set up: no request is created; Claude is told what to do.
	out, isErr := call(t, cs, "start_session", nil)
	if !isErr || !strings.Contains(out, "no way to approve") || len(e.gate.Pending()) != 0 {
		t.Fatalf("nothing set up: %q", out)
	}

	ap = Approvers{TouchID: true}
	out, _ = call(t, cs, "start_session", nil)
	if !strings.Contains(out, "with Touch ID from the Sesame icon") || strings.Contains(out, "link") {
		t.Fatalf("Touch ID only: %q", out)
	}

	ap = Approvers{Passkeys: 1, TouchID: true}
	e.totp.enrolled = true
	out, _ = call(t, cs, "start_session", nil)
	if !strings.Contains(out, "by opening the link (on their phone or computer) and confirming with their passkey, with Touch ID from the Sesame icon in their computer's menu bar, or by telling you the 6-digit code") {
		t.Fatalf("all methods: %q", out)
	}
	if !strings.Contains(out, "Approval link: https://example.test/r/req_") {
		t.Fatalf("link: %q", out)
	}
}

func TestErrorMessagesArePunctuated(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "run_command", map[string]any{"session_token": "sgs_x", "command": "id"})
	if !strings.Contains(out, "new session. Do not retry") {
		t.Fatalf("%q", out)
	}
}

func TestLargeOutputIsSavedAndReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	e := newEnv(t, nil)
	cs := e.authed()
	tok := e.startApproved(cs)
	out, isErr := call(t, cs, "run_command", map[string]any{"session_token": tok, "command": "seq 1 30000"})
	m := regexp.MustCompile(`stdout: (\S+\.stdout\.txt)`).FindStringSubmatch(out)
	if isErr || m == nil || !strings.Contains(out, "only the start and end are shown") || !strings.Contains(out, "\n30000\n") {
		t.Fatalf("%.600s", out)
	}
	if len(out) > 45_000 {
		t.Fatalf("inline output too large: %d bytes", len(out))
	}
	// Claude can page through the saved file and grep it.
	out, isErr = call(t, cs, "read_file", map[string]any{"session_token": tok, "path": m[1], "offset": 0, "max_bytes": 20})
	if isErr || !strings.Contains(out, ":\n1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n") || !strings.Contains(out, "offset=20") {
		t.Fatalf("read_file on saved output: %q", out)
	}
	out, _ = call(t, cs, "run_command", map[string]any{"session_token": tok, "command": "grep -c . " + m[1]})
	if !strings.Contains(out, "30000\n") {
		t.Fatalf("grep on saved output: %q", out)
	}
}

type fakeOAuth struct{ good string }

func (f fakeOAuth) Verify(tok string) (string, error) {
	if tok == f.good {
		return "Claude", nil
	}
	return "", errors.New("invalid")
}

func (f fakeOAuth) Challenge(invalid bool) string {
	if invalid {
		return `Bearer resource_metadata="https://x/.well-known/oauth-protected-resource/mcp/s", error="invalid_token"`
	}
	return `Bearer resource_metadata="https://x/.well-known/oauth-protected-resource/mcp/s"`
}

func TestOAuthMode(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.Credentials = func() Credentials { return Credentials{PathSecret: testSecret, Key: testKey, Mode: ModeOAuth} }
		o.OAuth = fakeOAuth{good: "sga_good"}
	})
	url := e.http.URL + PathPrefix + testSecret
	check := func(name string, h map[string]string, wantCode int, wantHeader string) {
		t.Helper()
		req, _ := http.NewRequest("POST", url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range h {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != wantCode || !strings.Contains(resp.Header.Get("WWW-Authenticate"), wantHeader) {
			t.Errorf("%s: %d %q", name, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
	check("no token", nil, 401, `resource_metadata="https://x/.well-known/oauth-protected-resource/mcp/s"`)
	check("static key is not enough", map[string]string{"Authorization": "Bearer " + testKey}, 401, `error="invalid_token"`)
	check("good token", map[string]string{"Authorization": "Bearer sga_good"}, 200, "")
	// Wrong path stays 404, not a sign-in prompt.
	if code := get(t, e.http.URL+PathPrefix+"wrong", nil); code != 404 {
		t.Fatalf("wrong path: %d", code)
	}

	// Discovery (no token) doesn't count as a failure; bad tokens do.
	for i := 0; i < 15; i++ {
		check("discovery", nil, 401, "resource_metadata")
	}
	check("still fine", map[string]string{"Authorization": "Bearer sga_good"}, 200, "")
	// 9 more failures (the static key above was the first) reach the limit of 10.
	for i := 0; i < 9; i++ {
		check("bad", map[string]string{"Authorization": "Bearer sga_bad"}, 401, "invalid_token")
	}
	check("locked out", map[string]string{"Authorization": "Bearer sga_good"}, 429, "")

	// A session still needs approval.
	e2 := newEnv(t, func(o *Options) {
		o.Credentials = func() Credentials { return Credentials{PathSecret: testSecret, Mode: ModeOAuth} }
		o.OAuth = fakeOAuth{good: "sga_good"}
	})
	cs := e2.client(map[string]string{"Authorization": "Bearer sga_good"})
	out, _ := call(t, cs, "start_session", nil)
	if !strings.Contains(out, "Approval needed") || len(e2.gate.Pending()) != 1 {
		t.Fatalf("OAuth must not skip session approval: %q", out)
	}
}
