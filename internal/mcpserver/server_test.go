package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"github.com/parsadotsh/pintu/internal/localauth"
	"github.com/parsadotsh/pintu/internal/screen"
	"image"
	"image/jpeg"
	"image/png"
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

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/store"
	"github.com/parsadotsh/pintu/internal/tools"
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
		Gate:   gate.New(testGateConfig(), nil, nil, nil),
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

// testGateConfig: the defaults, with the idle choices these tests were
// written for (15 minutes, an hour).
func testGateConfig() gate.Config {
	c := gate.DefaultConfig()
	c.IdlePresets = [2]time.Duration{15 * time.Minute, time.Hour}
	return c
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

var reqIDRe = regexp.MustCompile(`request_id: (req_[a-z0-9]+)`)

// startApproved asks to unlock, approves it with a passkey, and claims it.
// It returns the chat's ID (pintu_chat).
func (e *env) startApproved(cs *mcp.ClientSession) string {
	e.t.Helper()
	out, isErr := call(e.t, cs, "unlock", map[string]any{"reason": "testing"})
	m := reqIDRe.FindStringSubmatch(out)
	if isErr || m == nil {
		e.t.Fatalf("unlock: %q", out)
	}
	if _, err := e.gate.Approve(m[1], gate.MethodPasskey, 0); err != nil {
		e.t.Fatal(err)
	}
	out, isErr = call(e.t, cs, "unlock", map[string]any{"request_id": m[1]})
	c := chatRe.FindStringSubmatch(out)
	if isErr || !strings.Contains(out, "Pintu is unlocked for Claude") || c == nil {
		e.t.Fatalf("claim: %q", out)
	}
	return c[1]
}

var chatRe = regexp.MustCompile(`pintu_chat: (c[a-z2-7]+)`)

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
	if out, isErr := call(t, cs, "unlock", nil); isErr {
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
	call(t, cs, "unlock", nil)
	items, _ := e.audit.Page(0, 1)
	if items[0].Source != "127.0.0.1" {
		t.Fatalf("source = %q", items[0].Source)
	}
}

// ---- session flow ----

func TestToolsRequireUnlock(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	for tool, args := range map[string]map[string]any{
		"run_command": {"command": "id"},
		"read_file":   {"path": "x"},
		"write_file":  {"path": "x", "content": ""},
	} {
		out, isErr := call(t, cs, tool, args)
		if !isErr || out != "Pintu is locked for Claude. Call unlock with a short reason to ask the user to unlock their computer. Do not retry automatically." {
			t.Errorf("%s while locked: isErr=%v %q", tool, isErr, out)
		}
	}
	if n, _ := e.audit.Page(0, 100); len(n) != 3 {
		t.Fatalf("denied calls audited: %d, want 3", len(n))
	}
}

// Locked: unlock returns the link, the code and the chat's pintu_chat, and
// Claude stops. Once the user approves, Claude's next call simply works:
// no second unlock call.
func TestPendingFlow(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, isErr := call(t, cs, "unlock", map[string]any{"reason": "fix the build"})
	chat := chatRe.FindStringSubmatch(out)
	if isErr || !strings.Contains(out, "Verification code:") || !strings.Contains(out, "Unlock link: https://example.test/r/req_") ||
		chat == nil || !strings.Contains(out, "Then stop") || !strings.Contains(out, "Pintu's tools work as soon as they unlock") {
		t.Fatalf("%q", out)
	}
	id := reqIDRe.FindStringSubmatch(out)[1]
	r, _ := e.gate.Request(id)
	if r.Reason != "fix the build" || !strings.Contains(out, r.Code) {
		t.Fatalf("request %+v", r)
	}
	// No chat until the unlock succeeds.
	if _, ok := e.srv.opts.Chats.Get(chat[1]); ok {
		t.Fatal("a chat before the unlock")
	}

	// Too early ("done" before approving): the call points at the waiting
	// request, with the link again, instead of starting another.
	out, isErr = call(t, cs, "run_command", map[string]any{"pintu_chat": chat[1], "command": "echo hi"})
	if !isErr || !strings.Contains(out, "unlock request "+r.Code+" is waiting") || !strings.Contains(out, "https://example.test/r/"+id) || !strings.Contains(out, "Don't call unlock again") {
		t.Fatalf("call while waiting: %q", out)
	}
	if len(e.gate.Pending()) != 1 {
		t.Fatal("another request")
	}

	// Approved: the next call works, as that chat.
	if a, err := e.gate.Approve(id, gate.MethodPasskey, 0); err != nil || a.State != gate.StateClaimed {
		t.Fatalf("approve: %+v %v", a, err)
	}
	if out, isErr = call(t, cs, "run_command", map[string]any{"pintu_chat": chat[1], "command": "echo hi"}); isErr || !strings.Contains(out, "hi") {
		t.Fatalf("call after approval: %q", out)
	}
	if c, ok := e.srv.opts.Chats.Get(chat[1]); !ok || c.Title != "fix the build" {
		t.Fatalf("chat: %+v", c)
	}
	var logged bool
	entries, _ := e.audit.Page(0, 100)
	for _, x := range entries {
		if x.Summary == "Unlocked for Claude (approved with a passkey)" && x.Detail["chat"] == chat[1] && x.RequestID == id {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("unlock not in the log: %+v", entries)
	}

	// unlock(request_id) still works (a chat that calls it anyway).
	out, isErr = call(t, cs, "unlock", map[string]any{"request_id": id})
	if isErr || !strings.Contains(out, "Pintu is unlocked for Claude (approved with a passkey)") || !strings.Contains(out, chat[1]) || !strings.Contains(out, "after 15 minutes idle") {
		t.Fatalf("claim: %q", out)
	}
	// Asking again from another chat (no pintu_chat) gives it its own,
	// without a request.
	out, isErr = call(t, cs, "unlock", map[string]any{"reason": "more"})
	other := chatRe.FindStringSubmatch(out)
	if isErr || !strings.HasPrefix(out, "Pintu is already unlocked for Claude (locks after 15 minutes idle") || other == nil || other[1] == chat[1] {
		t.Fatalf("unlock while unlocked: %q", out)
	}
	if len(e.gate.Pending()) != 0 {
		t.Fatal("asking while unlocked made a request")
	}
}

func TestDeniedRequest(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "unlock", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	e.gate.Deny(id)
	out, isErr := call(t, cs, "unlock", map[string]any{"request_id": id})
	if !isErr || !strings.Contains(out, "denied") {
		t.Fatalf("%q", out)
	}
}

func TestTOTPApproval(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "unlock", nil)
	if !strings.Contains(out, "authenticator app") {
		t.Fatalf("TOTP hint missing: %q", out)
	}
	id := reqIDRe.FindStringSubmatch(out)[1]
	out, isErr := call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "000000"})
	if !isErr || !strings.Contains(out, "That code didn't work") {
		t.Fatalf("wrong code: %q", out)
	}
	out, isErr = call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "123456"})
	if isErr || !strings.Contains(out, "Pintu is unlocked for Claude (approved with an authenticator code)") {
		t.Fatalf("good code: %q", out)
	}
}

func TestTOTPWrongCodesCancelRequest(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "unlock", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	for i := 0; i < 3; i++ {
		out, _ = call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "000000"})
	}
	if !strings.Contains(out, "was cancelled") {
		t.Fatalf("%q", out)
	}
	out, isErr := call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "123456"})
	if !isErr || strings.Contains(out, "unlocked") {
		t.Fatalf("cancelled request still approvable: %q", out)
	}
}

func TestTOTPGlobalLockout(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	// 5 failures across two requests (each request dies after 3).
	for i := 0; i < 2; i++ {
		out, _ := call(t, cs, "unlock", nil)
		id := reqIDRe.FindStringSubmatch(out)[1]
		for j := 0; j < 3 && i*3+j < 5; j++ {
			call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "000000"})
		}
	}
	out, _ := call(t, cs, "unlock", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	out, isErr := call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "123456"})
	if !isErr || !strings.Contains(out, "paused") {
		t.Fatalf("correct code during lockout: %q", out)
	}
}

func TestTOTPNotEnrolled(t *testing.T) {
	e := newEnv(t, nil)
	e.totp.enrolled = false
	cs := e.authed()
	out, _ := call(t, cs, "unlock", nil)
	if strings.Contains(out, "authenticator") {
		t.Fatalf("mentions TOTP although not enrolled: %q", out)
	}
	id := reqIDRe.FindStringSubmatch(out)[1]
	out, isErr := call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "123456"})
	if !isErr || !strings.Contains(out, "aren't set up") {
		t.Fatalf("%q", out)
	}
}

func TestRunCommandAndFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	e := newEnv(t, nil)
	cs := e.authed()
	chat := e.startApproved(cs)

	out, isErr := call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "echo hi; echo oops >&2; exit 2"})
	if isErr || !strings.Contains(out, "Exit code 2") || !strings.Contains(out, "stdout (3 bytes):\nhi\n") || !strings.Contains(out, "oops") {
		t.Fatalf("run_command: %q", out)
	}

	out, isErr = call(t, cs, "write_file", map[string]any{"pintu_chat": chat, "path": "notes/a.txt", "content": "hello", "create_dirs": true})
	if isErr || !strings.Contains(out, "Wrote 5 bytes") || !strings.Contains(out, "(new file)") {
		t.Fatalf("write_file: %q", out)
	}
	out, isErr = call(t, cs, "read_file", map[string]any{"pintu_chat": chat, "path": "~/notes/a.txt"})
	if isErr || !strings.HasSuffix(out, ":\nhello") {
		t.Fatalf("read_file: %q", out)
	}
	out, isErr = call(t, cs, "read_file", map[string]any{"pintu_chat": chat, "path": "missing"})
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

	out, _ = call(t, cs, "lock", nil)
	if out != "Pintu is now locked for Claude." {
		t.Fatalf("lock: %q", out)
	}
	if out, _ = call(t, cs, "lock", nil); out != "Pintu was already locked." {
		t.Fatalf("lock again: %q", out)
	}
	out, isErr = call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "id"})
	if !isErr || !strings.HasPrefix(out, "Pintu is locked for Claude.") {
		t.Fatalf("after lock: %q", out)
	}
}

func TestLockedByOwner(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	chat := e.startApproved(cs)
	e.gate.RevokeAll()
	out, isErr := call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "id"})
	if !isErr || !strings.HasPrefix(out, "Pintu is locked for Claude.") {
		t.Fatalf("%q", out)
	}
}

func TestStartSessionRateLimit(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	var last string
	for i := 0; i < 8; i++ {
		out, _ := call(t, cs, "unlock", nil)
		if id := reqIDRe.FindStringSubmatch(out); id != nil {
			e.gate.Deny(id[1]) // keep MaxPending from being the limit
		}
		last = out
	}
	if !strings.Contains(last, "Too many unlock requests") {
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
	want := "lock,read_file,run_command,unlock,write_file"
	if screen.Supported {
		want = "lock,read_file,run_command,screenshot,unlock,write_file"
	}
	if strings.Join(names, ",") != want {
		t.Fatalf("tools: %v", names)
	}
	if ir := cs.InitializeResult(); ir != nil && !strings.Contains(ir.Instructions, "Pintu stays locked until the user unlocks it for you") {
		t.Fatalf("instructions: %q", ir.Instructions)
	}
}

// unlock(request_id) waits for the decision and returns as soon as
// the user approves, so Claude carries on without being told.
func TestClaimWaitsForApproval(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.ApprovalWait = 10 * time.Second })
	cs := e.authed()
	out, _ := call(t, cs, "unlock", map[string]any{"reason": "wait test"})
	id := reqIDRe.FindStringSubmatch(out)[1]
	go func() {
		time.Sleep(300 * time.Millisecond)
		e.gate.Approve(id, gate.MethodPasskey, 0)
	}()
	start := time.Now()
	out, isErr := call(t, cs, "unlock", map[string]any{"request_id": id})
	if isErr || !strings.Contains(out, "Pintu is unlocked for Claude") {
		t.Fatalf("after approval: %q", out)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Fatalf("returned after %v; want right after the approval", d)
	}

	// A denial ends the wait too.
	call(t, cs, "lock", nil)
	out, _ = call(t, cs, "unlock", map[string]any{"reason": "deny test"})
	id = reqIDRe.FindStringSubmatch(out)[1]
	go func() {
		time.Sleep(200 * time.Millisecond)
		e.gate.Deny(id)
	}()
	start = time.Now()
	out, isErr = call(t, cs, "unlock", map[string]any{"request_id": id})
	if !isErr || !strings.Contains(out, "denied") || time.Since(start) > 3*time.Second {
		t.Fatalf("after denial: %q (%v)", out, time.Since(start))
	}
}

func TestPreemptiveCodeUnlocksImmediately(t *testing.T) {
	e := newEnv(t, nil)
	var created int
	e.gate.OnEvent = func(ev gate.Event) {
		if ev.Kind == gate.EventRequestCreated {
			created++
		}
	}
	cs := e.authed()
	out, isErr := call(t, cs, "unlock", map[string]any{"reason": "voice chat", "totp_code": "123456"})
	chat := chatRe.FindStringSubmatch(out)
	if isErr || !strings.Contains(out, "Pintu is unlocked for Claude (approved with an authenticator code)") || chat == nil {
		t.Fatalf("%q", out)
	}
	if created != 0 || len(e.gate.Pending()) != 0 {
		t.Fatal("a pre-emptive code must not create a pending request (or send a push)")
	}
	if out, isErr := call(t, cs, "read_file", map[string]any{"pintu_chat": chat[1], "path": "nope"}); !isErr || !strings.Contains(out, "no such file") {
		t.Fatalf("still locked: %q", out)
	}
	// Replay: the same code again is rejected (the fake verifier tracks use).
	call(t, cs, "lock", nil)
	out, isErr = call(t, cs, "unlock", map[string]any{"totp_code": "123456"})
	if !isErr || strings.Contains(out, "unlocked") || !strings.Contains(out, "already used") {
		t.Fatalf("replayed code: %q", out)
	}
}

func TestPreemptiveWrongCode(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, isErr := call(t, cs, "unlock", map[string]any{"totp_code": "000000"})
	if !isErr || !strings.Contains(out, "Don't retry automatically") || !strings.Contains(out, "without totp_code") {
		t.Fatalf("%q", out)
	}
	if len(e.gate.Pending()) != 0 {
		t.Fatal("wrong code must not fall back to a pending request by itself")
	}
	// Lockout after 5 failures, even for the right code.
	for i := 0; i < 4; i++ {
		call(t, cs, "unlock", map[string]any{"totp_code": "000000"})
	}
	out, isErr = call(t, cs, "unlock", map[string]any{"totp_code": "123456"})
	if !isErr || !strings.Contains(out, "paused") {
		t.Fatalf("during lockout: %q", out)
	}
	// Push approval still works while code entry is locked.
	out, _ = call(t, cs, "unlock", nil)
	if !reqIDRe.MatchString(out) {
		t.Fatalf("fallback request: %q", out)
	}
}

func TestPreemptiveCodeNotEnrolled(t *testing.T) {
	e := newEnv(t, nil)
	e.totp.enrolled = false
	cs := e.authed()
	out, isErr := call(t, cs, "unlock", map[string]any{"totp_code": "123456"})
	if !isErr || !strings.Contains(out, "aren't set up") {
		t.Fatalf("%q", out)
	}
}

func TestCodeAfterAnotherMethodApproved(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "unlock", nil)
	id := reqIDRe.FindStringSubmatch(out)[1]
	e.gate.Approve(id, gate.MethodLocal, 0) // Touch ID wins the race
	out, isErr := call(t, cs, "unlock", map[string]any{"request_id": id, "totp_code": "000000"})
	if isErr || !strings.Contains(out, "approved on the computer ("+localauth.Name+")") {
		t.Fatalf("first approval should win regardless of the code: %q", out)
	}
}

func TestApprovalWaysInMessage(t *testing.T) {
	var ap Approvers
	e := newEnv(t, func(o *Options) { o.Approvers = func() Approvers { return ap } })
	e.totp.enrolled = false
	cs := e.authed()

	// Nothing set up: no request is created; Claude is told what to do.
	out, isErr := call(t, cs, "unlock", nil)
	if !isErr || !strings.Contains(out, "no unlock method set up") || len(e.gate.Pending()) != 0 {
		t.Fatalf("nothing set up: %q", out)
	}

	ap = Approvers{TouchID: true}
	out, _ = call(t, cs, "unlock", nil)
	if !strings.Contains(out, "with "+localauth.Their+" "+localWhere()) || strings.Contains(out, "link") {
		t.Fatalf("Touch ID only: %q", out)
	}

	ap = Approvers{Passkeys: 1, TouchID: true}
	e.totp.enrolled = true
	out, _ = call(t, cs, "unlock", nil)
	if !strings.Contains(out, "by opening the link and confirming with their passkey, with "+localauth.Their+" "+localWhere()+", or by giving you the 6-digit code") {
		t.Fatalf("all methods: %q", out)
	}
	if !strings.Contains(out, "Unlock link: https://example.test/r/req_") {
		t.Fatalf("link: %q", out)
	}
}

func TestErrorMessagesArePunctuated(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "run_command", map[string]any{"command": "id"})
	if !strings.Contains(out, "unlock their computer. Do not retry") {
		t.Fatalf("%q", out)
	}
}

func TestLargeOutputIsSavedAndReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	e := newEnv(t, nil)
	cs := e.authed()
	chat := e.startApproved(cs)
	out, isErr := call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "seq 1 30000"})
	m := regexp.MustCompile(`stdout: (\S+\.stdout\.txt)`).FindStringSubmatch(out)
	if isErr || m == nil || !strings.Contains(out, "only the start and end are shown") || !strings.Contains(out, "\n30000\n") {
		t.Fatalf("%.600s", out)
	}
	if len(out) > 45_000 {
		t.Fatalf("inline output too large: %d bytes", len(out))
	}
	// Claude can page through the saved file and grep it.
	out, isErr = call(t, cs, "read_file", map[string]any{"pintu_chat": chat, "path": m[1], "offset": 0, "max_bytes": 20})
	if isErr || !strings.Contains(out, ":\n1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n") || !strings.Contains(out, "offset=20") {
		t.Fatalf("read_file on saved output: %q", out)
	}
	out, _ = call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "grep -c . " + m[1]})
	if !strings.Contains(out, "30000\n") {
		t.Fatalf("grep on saved output: %q", out)
	}
}

// fakeOAuth accepts the tokens it knows; each is a different connected app.
type fakeOAuth map[string]gate.App

func (f fakeOAuth) Verify(tok string) (gate.App, error) {
	if a, ok := f[tok]; ok {
		return a, nil
	}
	return gate.App{}, errors.New("invalid")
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
		o.OAuth = fakeOAuth{"sga_good": {ID: "grant_1", Name: "Claude"}}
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

	// Connecting doesn't unlock anything.
	e2 := newEnv(t, func(o *Options) {
		o.Credentials = func() Credentials { return Credentials{PathSecret: testSecret, Mode: ModeOAuth} }
		o.OAuth = fakeOAuth{"sga_good": {ID: "grant_1", Name: "Claude"}}
	})
	cs := e2.client(map[string]string{"Authorization": "Bearer sga_good"})
	out, _ := call(t, cs, "unlock", nil)
	if !strings.Contains(out, "Unlock needed") || len(e2.gate.Pending()) != 1 {
		t.Fatalf("OAuth must not skip unlocking: %q", out)
	}
}

// Each connected app (OAuth grant) is locked and unlocked on its own: an
// unlock for Claude is not one for ChatGPT, and one app can't wait on or
// claim another's request. The app comes from the verified token, never
// from anything the client says.
func TestUnlockIsPerApp(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.Credentials = func() Credentials { return Credentials{PathSecret: testSecret, Mode: ModeOAuth} }
		o.OAuth = fakeOAuth{"sga_claude": {ID: "grant_claude", Name: "Claude"}, "sga_gpt": {ID: "grant_gpt", Name: "ChatGPT"}}
	})
	claude := e.client(map[string]string{"Authorization": "Bearer sga_claude"})
	// A client claiming to be another app in the headers changes nothing.
	gpt := e.client(map[string]string{"Authorization": "Bearer sga_gpt", appHeader: "grant_claude", appNameHeader: "Claude"})

	out, _ := call(t, claude, "unlock", map[string]any{"reason": "fix the build"})
	id := reqIDRe.FindStringSubmatch(out)[1]
	if r, _ := e.gate.Request(id); r.App.ID != "grant_claude" || r.App.Name != "Claude" {
		t.Fatalf("request app: %+v", r.App)
	}
	if out, isErr := call(t, gpt, "unlock", map[string]any{"request_id": id}); !isErr || !strings.Contains(out, "Unknown request_id") {
		t.Fatalf("ChatGPT waiting on Claude's request: %q", out)
	}
	e.gate.Approve(id, gate.MethodPasskey, 0)
	if out, isErr := call(t, gpt, "unlock", map[string]any{"request_id": id}); !isErr || strings.Contains(out, "unlocked") {
		t.Fatalf("ChatGPT claiming Claude's request: %q", out)
	}
	if out, isErr := call(t, claude, "unlock", map[string]any{"request_id": id}); isErr || !strings.Contains(out, "Pintu is unlocked for Claude") {
		t.Fatalf("Claude: %q", out)
	}
	if out, isErr := call(t, gpt, "read_file", map[string]any{"path": "x"}); !isErr || !strings.HasPrefix(out, "Pintu is locked for ChatGPT.") {
		t.Fatalf("ChatGPT while Claude is unlocked: %q", out)
	}
	if out, _ := call(t, gpt, "lock", nil); out != "Pintu was already locked." {
		t.Fatalf("ChatGPT locking: %q", out)
	}
	if _, ok := e.gate.Unlocked("grant_claude"); !ok {
		t.Fatal("ChatGPT's lock locked Claude")
	}
}

// Every tool needs the chat's ID (pintu_chat), which only unlock gives out:
// it groups the activity log. It isn't a key: access is per app.
func TestChatIDs(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.Credentials = func() Credentials { return Credentials{PathSecret: testSecret, Mode: ModeOAuth} }
		o.OAuth = fakeOAuth{"sga_claude": {ID: "grant_claude", Name: "Claude"}, "sga_gpt": {ID: "grant_gpt", Name: "ChatGPT"}}
	})
	cs := e.client(map[string]string{"Authorization": "Bearer sga_claude"})
	gpt := e.client(map[string]string{"Authorization": "Bearer sga_gpt"})

	// Locked: being locked is what Claude hears about, chat or not.
	if out, _ := call(t, cs, "run_command", map[string]any{"command": "id"}); !strings.HasPrefix(out, "Pintu is locked for Claude.") {
		t.Fatalf("locked without a chat: %q", out)
	}
	chat := e.startApproved(cs)

	// Unlocked, without an ID or with one Pintu never gave: told to ask.
	if out, isErr := call(t, cs, "run_command", map[string]any{"command": "id"}); !isErr || !strings.HasPrefix(out, "This tool needs pintu_chat") {
		t.Fatalf("no chat: %q", out)
	}
	if out, isErr := call(t, cs, "run_command", map[string]any{"pintu_chat": "cmadeup12", "command": "id"}); !isErr || !strings.HasPrefix(out, "Unknown pintu_chat.") {
		t.Fatalf("made-up chat: %q", out)
	}
	// Another app can't file its calls under Claude's chat.
	call(t, gpt, "unlock", map[string]any{"totp_code": "123456"})
	if out, isErr := call(t, gpt, "run_command", map[string]any{"pintu_chat": chat, "command": "id"}); !isErr || !strings.HasPrefix(out, "Unknown pintu_chat.") {
		t.Fatalf("ChatGPT with Claude's chat: %q", out)
	}
	// With its own: it runs, and the log says which chat.
	if out, isErr := call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "echo hi"}); isErr {
		t.Fatalf("with the chat: %q", out)
	}
	items, _ := e.audit.Page(0, 1)
	if items[0].Tool != "run_command" || items[0].Detail["chat"] != chat {
		t.Fatalf("audit: %+v", items[0])
	}
	// The chat keeps its ID across a lock and a new unlock.
	call(t, cs, "lock", map[string]any{"pintu_chat": chat})
	out, _ := call(t, cs, "unlock", map[string]any{"pintu_chat": chat, "reason": "again"})
	id := reqIDRe.FindStringSubmatch(out)[1]
	e.gate.Approve(id, gate.MethodPasskey, 0)
	out, _ = call(t, cs, "unlock", map[string]any{"request_id": id})
	if c := chatRe.FindStringSubmatch(out); c == nil || c[1] != chat {
		t.Fatalf("same chat after unlocking again: %q", out)
	}
}

// A chat becomes a chat once its unlock succeeds: a denied request leaves
// no empty chat behind, and an approved one keeps the ID its request was
// logged with.
func TestChatOnlyOnceUnlocked(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	out, _ := call(t, cs, "unlock", map[string]any{"reason": "Something you'll deny"})
	id := reqIDRe.FindStringSubmatch(out)[1]
	e.gate.Deny(id)
	call(t, cs, "unlock", map[string]any{"request_id": id})
	if l := e.srv.opts.Chats.List(time.Time{}); len(l) != 0 {
		t.Fatalf("a denied request made a chat: %+v", l)
	}

	out, _ = call(t, cs, "unlock", map[string]any{"reason": "Fix the build"})
	id = reqIDRe.FindStringSubmatch(out)[1]
	items, _ := e.audit.Page(0, 1)
	reserved, _ := items[0].Detail["chat"].(string)
	e.gate.Approve(id, gate.MethodPasskey, 0)
	out, _ = call(t, cs, "unlock", map[string]any{"request_id": id})
	c := chatRe.FindStringSubmatch(out)
	if c == nil || c[1] != reserved {
		t.Fatalf("chat %v, request logged with %q", c, reserved)
	}
	if l := e.srv.opts.Chats.List(time.Time{}); len(l) != 1 || l[0].Title != "Fix the build" {
		t.Fatalf("chats: %+v", l)
	}
}

// Claude shows the connector with Pintu's own icon (inline), not the
// favicon of the address's domain (ts.net → Tailscale's logo).
func TestServerIcon(t *testing.T) {
	e := newEnv(t, nil)
	ir := e.authed().InitializeResult()
	if ir == nil || ir.ServerInfo == nil || len(ir.ServerInfo.Icons) == 0 {
		t.Fatal("no server icons")
	}
	ic := ir.ServerInfo.Icons[0]
	if !strings.HasPrefix(ic.Source, "data:image/png;base64,iVBOR") || ic.MIMEType != "image/png" || ir.ServerInfo.Title != "Pintu" {
		t.Fatalf("icon: %+v %q", ic, ir.ServerInfo.Title)
	}
}

// read_file returns an image as one: scaled to 1568 px by default, or a
// region at full resolution, with a line saying what it shows. Other files
// read as before.
func TestReadImage(t *testing.T) {
	e := newEnv(t, nil)
	cs := e.authed()
	chat := e.startApproved(cs)
	img := image.NewNRGBA(image.Rect(0, 0, 3000, 2000))
	for i := range img.Pix {
		img.Pix[i] = 200
		if i%4 == 3 {
			img.Pix[i] = 255 // opaque, like a screenshot
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	path := filepath.Join(t.TempDir(), "screen.png")
	os.WriteFile(path, buf.Bytes(), 0o600)

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"pintu_chat": chat, "path": path}})
	if err != nil || res.IsError || len(res.Content) != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	line, _ := res.Content[0].(*mcp.TextContent)
	im, _ := res.Content[1].(*mcp.ImageContent)
	if line == nil || im == nil || im.MIMEType != "image/jpeg" || !strings.Contains(line.Text, "3000×2000 px") || !strings.Contains(line.Text, "shown at 1568×1045") {
		t.Fatalf("image result: %+v %v", line, im != nil && im.MIMEType == "image/jpeg")
	}
	got, err := jpeg.Decode(bytes.NewReader(im.Data))
	if err != nil || got.Bounds().Dx() != 1568 {
		t.Fatalf("decoded: %v %v", got.Bounds(), err)
	}
	// A region at full resolution.
	res, _ = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"pintu_chat": chat, "path": path,
		"crop": map[string]any{"x": 100, "y": 100, "width": 400, "height": 300}}})
	line, _ = res.Content[0].(*mcp.TextContent)
	if res.IsError || !strings.Contains(line.Text, "region x=100 y=100 400×300") || !strings.Contains(line.Text, "full resolution") {
		t.Fatalf("crop: %+v", res.Content[0])
	}
	// Text stays text.
	txt := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(txt, []byte("hello"), 0o600)
	if out, isErr := call(t, cs, "read_file", map[string]any{"pintu_chat": chat, "path": txt}); isErr || !strings.Contains(out, "hello") {
		t.Fatalf("text: %q", out)
	}
}

// phone_link: a short-lived link to Pintu's phone page, for the Home
// Screen. It works while locked (the page asks for the passkey).
func TestPhoneLink(t *testing.T) {
	ap := Approvers{Passkeys: 1}
	page := PhonePage{URL: "https://example.test/h/AAAAAAAAAAAAAAAAAAAAAA", Expires: time.Now().Add(15 * time.Minute)}
	e := newEnv(t, func(o *Options) {
		o.Approvers = func() Approvers { return ap }
		o.PhoneLink = func() (PhonePage, error) { return page, nil }
	})
	cs := e.authed()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var found *mcp.Tool
	for _, tl := range res.Tools {
		if tl.Name == "phone_link" {
			found = tl
		}
	}
	if found == nil || !found.Annotations.ReadOnlyHint {
		t.Fatalf("phone_link: %+v", found)
	}
	if ir := cs.InitializeResult(); ir == nil || !strings.Contains(ir.Instructions, "call phone_link") {
		t.Fatal("the instructions don't mention phone_link")
	}
	if ir := cs.InitializeResult(); !strings.Contains(ir.Instructions, `"unlock my `+computer()+`, 603501"`) || strings.Contains(ir.Instructions, "%!") {
		t.Fatalf("instructions: %q", ir.Instructions)
	}
	out, isErr := call(t, cs, "phone_link", nil)
	if isErr || !strings.Contains(out, "[Open Pintu on your phone](https://example.test/h/AAAAAAAAAAAAAAAAAAAAAA)") ||
		!strings.Contains(out, "works for 15 minutes") || strings.Contains(out, "Tailscale") {
		t.Fatalf("locked: %q", out)
	}
	if _, ok := e.gate.Unlocked(connectorApp.ID); ok {
		t.Fatal("phone_link unlocked something")
	}
	page.TailnetOnly = true
	if out, _ = call(t, cs, "phone_link", nil); !strings.Contains(out, "needs Tailscale connected") {
		t.Fatalf("tailnet only: %q", out)
	}
	ap = Approvers{TouchID: true}
	if out, isErr = call(t, cs, "phone_link", nil); !isErr || !strings.Contains(out, "Connect a phone") || strings.Contains(out, "example.test") {
		t.Fatalf("no passkey: %q", out)
	}
	items, _ := e.audit.Page(0, 10)
	n := 0
	for _, it := range items {
		if strings.Contains(it.Summary, "asked for a link to Pintu's phone page") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d phone links in the activity log, want 2", n)
	}
}

// Once a phone runs Pintu from its Home Screen, Claude mentions it first.
func TestApprovalWaysHomeScreen(t *testing.T) {
	e := newEnv(t, func(o *Options) {
		o.Approvers = func() Approvers { return Approvers{Passkeys: 1, HomeScreen: true} }
	})
	e.totp.enrolled = false
	out, _ := call(t, e.authed(), "unlock", nil)
	if !strings.Contains(out, "they can unlock from Pintu on their phone's Home Screen, or by opening the link and confirming with their passkey") {
		t.Fatalf("%q", out)
	}
}
