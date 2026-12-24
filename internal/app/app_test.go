package app

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"github.com/parsadotsh/pintu/internal/localauth"
	"github.com/parsadotsh/pintu/internal/localui"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/pintu/internal/netx"
	"github.com/parsadotsh/pintu/internal/oauth"
	"github.com/parsadotsh/pintu/internal/totp"
)

// TestEndToEnd runs the real wiring in local mode (no Tailscale, no
// keychain, Touch ID stubbed) and walks through onboarding and a session.
func TestEndToEnd(t *testing.T) {
	var ownerReasons []string
	touchIDStatus = func() (bool, string) { return true, "" }
	ownerCheck = func(ctx context.Context, reason string) error {
		ownerReasons = append(ownerReasons, reason)
		return nil
	}

	dir := t.TempDir()
	// A fixed port: OAuth tokens are bound to the MCP URL, which must stay
	// the same across the restart below (as the Funnel host name does).
	l, _ := net.Listen("tcp", "localhost:0")
	addr := l.Addr().String()
	l.Close()
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"mode": "local", "local_addr": "`+addr+`"}`), 0o600)
	opts := Options{DataDir: dir, Secrets: "file", Headless: true, Version: "test"}
	home := t.TempDir()
	t.Setenv("HOME", home)

	a := start(t, opts)

	// ---- setup page ----
	jar, _ := cookiejar.New(nil)
	setup := &http.Client{Jar: jar}
	launch := a.setup.LaunchURL()
	base := launch[:strings.Index(launch, "/launch/")]
	if resp, err := setup.Get(launch); err != nil || resp.StatusCode != 200 {
		t.Fatalf("launch: %v %v", resp, err)
	}
	var state struct {
		Network   netx.Status `json:"network"`
		Connector struct {
			URL  string `json:"url"`
			Mode string `json:"mode"`
		} `json:"connector"`
		TOTP struct {
			Enrolled bool `json:"enrolled"`
		} `json:"totp"`
		Pending []struct {
			ID string `json:"id"`
		} `json:"pending"`
	}
	getJSON(t, setup, base+"/api/state", &state)
	if state.Network.Phase != netx.PhaseReady || !strings.HasPrefix(state.Connector.URL, "http://localhost:") || state.Connector.Mode != "oauth" {
		t.Fatalf("state: %+v", state)
	}

	// Enrol an authenticator app. Confirm with the previous step's code so
	// that the current step's code is still fresh for unlock.
	waitForStepMiddle()
	var begin struct {
		URI string `json:"uri"`
	}
	postJSON(t, setup, base+"/api/totp/begin", nil, &begin)
	u, _ := url.Parse(begin.URI)
	secret, err := decodeSecret(u.Query().Get("secret"))
	if err != nil {
		t.Fatal(err)
	}
	now := totp.StepAt(time.Now())
	postJSON(t, setup, base+"/api/totp/confirm", map[string]string{"code": totp.CodeAt(secret, now-1)}, nil)
	getJSON(t, setup, base+"/api/state", &state)
	if !state.TOTP.Enrolled {
		t.Fatal("TOTP not enrolled")
	}

	// ---- Claude connects with OAuth (consent approved with stubbed Touch ID) ----
	access, refresh, clientID := oauthConnect(t, setup, base, state.Connector.URL)
	cs := connect(t, state.Connector.URL, access)

	// ---- Claude: pre-emptive code ----
	out := callTool(t, cs, "unlock", map[string]any{"reason": "e2e", "totp_code": totp.CodeAt(secret, now)})
	chatID := regexp.MustCompile(`pintu_chat: (c\w+)`).FindStringSubmatch(out)
	if !strings.Contains(out, "Pintu is unlocked for") || chatID == nil {
		t.Fatalf("pre-emptive code: %s", out)
	}
	chat := chatID[1]
	out = callTool(t, cs, "write_file", map[string]any{"pintu_chat": chat, "path": "e2e.txt", "content": "hi from claude"})
	if !strings.Contains(out, "Wrote 14 bytes") {
		t.Fatal(out)
	}
	out = callTool(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "cat e2e.txt"})
	if !strings.Contains(out, "Exit code 0") || !strings.Contains(out, "hi from claude") {
		t.Fatal(out)
	}

	// Large output is saved to a file, which disappears with the session.
	out = callTool(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "seq 1 30000"})
	saved := regexp.MustCompile(`stdout: (\S+\.stdout\.txt)`).FindStringSubmatch(out)
	if saved == nil || !strings.HasPrefix(saved[1], filepath.Join(dir, "command-output")) {
		t.Fatalf("no saved output path: %.400s", out)
	}
	if _, err := os.Stat(saved[1]); err != nil {
		t.Fatal(err)
	}
	callTool(t, cs, "lock", nil)
	if _, err := os.Stat(saved[1]); !os.IsNotExist(err) {
		t.Fatalf("saved output survived the lock: %v", err)
	}
	out = callTool(t, cs, "unlock", map[string]any{"totp_code": totp.CodeAt(secret, now)})
	if !strings.Contains(out, "already used") {
		t.Fatalf("reused code: %s", out)
	}

	// ---- Claude: pending request approved with (stubbed) Touch ID ----
	out = callTool(t, cs, "unlock", map[string]any{"reason": "second"})
	reqID := regexp.MustCompile(`request_id: (req_\w+)`).FindStringSubmatch(out)
	if reqID == nil || !strings.Contains(out, localauth.Their) || !strings.Contains(out, "authenticator app") {
		t.Fatalf("pending request: %s", out)
	}
	getJSON(t, setup, base+"/api/state", &state)
	if len(state.Pending) != 1 || state.Pending[0].ID != reqID[1] {
		t.Fatalf("setup page doesn't show the request: %+v", state.Pending)
	}
	postJSON(t, setup, base+"/api/requests/"+reqID[1]+"/approve", nil, nil)
	out = callTool(t, cs, "unlock", map[string]any{"request_id": reqID[1]})
	if !strings.Contains(out, "Pintu is unlocked for") || !strings.Contains(out, localauth.Name) {
		t.Fatalf("claim after Touch ID: %s", out)
	}
	if len(ownerReasons) < 2 || !strings.Contains(ownerReasons[len(ownerReasons)-1], "unlock this computer for") {
		t.Fatalf("owner prompts: %q", ownerReasons)
	}

	// ---- restart: the unlock survives, nothing else needed ----
	unlocks := a.gate.Sessions()
	a.stop()
	a = start(t, opts)
	if len(unlocks) != 1 || len(a.gate.Sessions()) != 1 || a.gate.Sessions()[0].ID != unlocks[0].ID {
		t.Fatalf("unlock lost across restart: %+v → %+v", unlocks, a.gate.Sessions())
	}
	if !a.totp.Enrolled() {
		t.Fatal("TOTP enrolment lost across restart")
	}
	items, _ := a.audit.Page(0, 100)
	var calls int
	for _, it := range items {
		if it.Event == "tool_call" {
			calls++
		}
	}
	if calls != 3 {
		t.Fatalf("audit has %d tool calls, want 3", calls)
	}

	// The OAuth connection survives the restart: refresh, then use the API.
	setup, base = setupClient(t, a)
	getJSON(t, setup, base+"/api/state", &state)
	tok3 := tokenRequest(t, oauthIssuer(state.Connector.URL)+"/oauth/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}})
	cs = connect(t, state.Connector.URL, tok3["access_token"].(string))
	// The same connection (grant), so still unlocked.
	if out := callTool(t, cs, "unlock", map[string]any{"reason": "after restart"}); !strings.Contains(out, "already unlocked") {
		t.Fatalf("after restart: %s", out)
	}

	// Disconnecting the app in Pintu locks it too (its tokens stop working,
	// and it mustn't show as unlocked).
	grants := a.oauth.Grants()
	if len(grants) != 1 || len(a.gate.Sessions()) != 1 {
		t.Fatalf("before disconnecting: %d connections, %d unlocks", len(grants), len(a.gate.Sessions()))
	}
	postJSON(t, setup, base+"/api/connections/"+grants[0].ID+"/revoke", nil, nil)
	if n := len(a.gate.Sessions()); n != 0 {
		t.Fatalf("still unlocked after disconnecting: %d", n)
	}

	// Switching to the static key: the key works, OAuth tokens no longer do.
	postJSON(t, setup, base+"/api/connector/mode", map[string]string{"mode": "key"}, nil)
	key := readSecretsFile(t, dir)["connector-key"]
	if code := mcpStatus(t, state.Connector.URL, key); code != 200 {
		t.Fatalf("key mode with key: %d", code)
	}
	if code := mcpStatus(t, state.Connector.URL, tok3["access_token"].(string)); code != 403 {
		t.Fatalf("key mode with OAuth token: %d", code)
	}
	if r, _ := http.Get(oauthIssuer(state.Connector.URL) + "/.well-known/oauth-authorization-server"); r.StatusCode != 404 {
		t.Fatalf("OAuth metadata served in key mode: %d", r.StatusCode)
	}
}

// oauthConnect plays Claude.ai's part of the OAuth flow, discovering
// everything from the 401, and approves the consent on the setup page.
func oauthConnect(t *testing.T, setup *http.Client, setupBase, mcpURL string) (access, refresh, clientID string) {
	t.Helper()
	resp, err := http.Post(mcpURL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	m := regexp.MustCompile(`resource_metadata="([^"]+)"`).FindStringSubmatch(resp.Header.Get("WWW-Authenticate"))
	if resp.StatusCode != 401 || m == nil {
		t.Fatalf("discovery: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	getJSON(t, http.DefaultClient, m[1], &prm)
	if prm.Resource != mcpURL {
		t.Fatalf("PRM resource %q", prm.Resource)
	}
	var md struct {
		Authorization string `json:"authorization_endpoint"`
		Token         string `json:"token_endpoint"`
		Registration  string `json:"registration_endpoint"`
	}
	getJSON(t, http.DefaultClient, prm.AuthorizationServers[0]+"/.well-known/oauth-authorization-server", &md)
	var reg struct {
		ClientID string `json:"client_id"`
	}
	b, _ := json.Marshal(map[string]any{"client_name": "Claude", "redirect_uris": []string{oauth.ClaudeRedirectURI}, "token_endpoint_auth_method": "none"})
	rr, err := http.Post(md.Registration, "application/json", strings.NewReader(string(b)))
	if err != nil || rr.StatusCode != 201 {
		t.Fatalf("register: %v %v", rr, err)
	}
	json.NewDecoder(rr.Body).Decode(&reg)
	rr.Body.Close()

	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {oauth.ClaudeRedirectURI},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"state": {"xyz"}, "resource": {mcpURL}}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ar, err := noFollow.Get(md.Authorization + "?" + q.Encode())
	if err != nil || ar.StatusCode != http.StatusSeeOther {
		t.Fatalf("authorize: %v %v", ar, err)
	}
	ar.Body.Close()
	id := strings.TrimPrefix(ar.Header.Get("Location"), "/oauth/consent/")

	// The owner sees the request on the setup page and approves with Touch ID.
	var st struct {
		ConnectRequests []struct {
			ID   string `json:"id"`
			Code string `json:"code"`
		} `json:"connect_requests"`
	}
	getJSON(t, setup, setupBase+"/api/state", &st)
	if len(st.ConnectRequests) != 1 || st.ConnectRequests[0].ID != id {
		t.Fatalf("connect requests on the setup page: %+v", st.ConnectRequests)
	}
	postJSON(t, setup, setupBase+"/api/requests/"+id+"/approve", nil, nil)

	// The consent page (polling) now has the redirect back to Claude.
	var info struct {
		Code     string `json:"code"`
		Redirect string `json:"redirect"`
	}
	getJSON(t, http.DefaultClient, oauthIssuer(mcpURL)+"/oauth/consent/"+id+"/info", &info)
	if info.Code != st.ConnectRequests[0].Code {
		t.Fatalf("consent page code %q, setup page %q", info.Code, st.ConnectRequests[0].Code)
	}
	ru, _ := url.Parse(info.Redirect)
	if !strings.HasPrefix(info.Redirect, oauth.ClaudeRedirectURI) || ru.Query().Get("state") != "xyz" {
		t.Fatalf("redirect %q", info.Redirect)
	}
	tok := tokenRequest(t, md.Token, url.Values{"grant_type": {"authorization_code"}, "code": {ru.Query().Get("code")},
		"redirect_uri": {oauth.ClaudeRedirectURI}, "client_id": {reg.ClientID}, "code_verifier": {verifier}, "resource": {mcpURL}})
	return tok["access_token"].(string), tok["refresh_token"].(string), reg.ClientID
}

func tokenRequest(t *testing.T, endpoint string, v url.Values) map[string]any {
	t.Helper()
	resp, err := http.PostForm(endpoint, v)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 {
		t.Fatalf("token endpoint: %d %v", resp.StatusCode, out)
	}
	return out
}

func oauthIssuer(mcpURL string) string { return mcpURL[:strings.Index(mcpURL, "/mcp/")] }

func mcpStatus(t *testing.T, mcpURL, bearer string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", mcpURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func setupClient(t *testing.T, a *running) (*http.Client, string) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	launch := a.setup.LaunchURL()
	if resp, err := c.Get(launch); err != nil || resp.StatusCode != 200 {
		t.Fatalf("launch: %v %v", resp, err)
	}
	return c, launch[:strings.Index(launch, "/launch/")]
}

// ---- helpers ----

type running struct {
	*App
	setup  *localui.Server
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *running) stop() {
	r.cancel()
	<-r.done
	r.setup.Close()
	r.db.Close()
}

func start(t *testing.T, opts Options) *running {
	t.Helper()
	a, err := build(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	setup, err := localui.Start(a.uiDeps())
	if err != nil {
		t.Fatal(err)
	}
	r := &running{App: a, setup: setup, cancel: cancel, done: make(chan struct{})}
	go func() { a.network.Run(ctx, a.router()); close(r.done) }()
	t.Cleanup(func() {
		select {
		case <-r.done:
		default:
			r.stop()
		}
	})
	for i := 0; i < 100 && a.network.Status().Phase != netx.PhaseReady; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if a.network.Status().Phase != netx.PhaseReady {
		t.Fatalf("network: %+v", a.network.Status())
	}
	return r
}

func getJSON(t *testing.T, c *http.Client, u string, v any) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s: %d %s", u, resp.StatusCode, b)
	}
	json.NewDecoder(resp.Body).Decode(v)
}

func postJSON(t *testing.T, c *http.Client, u string, body, v any) {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := c.Post(u, "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		rb, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST %s: %d %s", u, resp.StatusCode, rb)
	}
	if v != nil {
		json.NewDecoder(resp.Body).Decode(v)
	}
}

func readSecretsFile(t *testing.T, dir string) map[string]string {
	b, err := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	json.Unmarshal(b, &m)
	return m
}

type keyRT struct{ key string }

func (k keyRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+k.key)
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, endpoint, key string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: &http.Client{Transport: keyRT{key}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// waitForStepMiddle avoids starting near a TOTP step boundary.
func waitForStepMiddle() {
	for {
		into := time.Now().Unix() % int64(totp.Step/time.Second)
		if into >= 2 && into <= 25 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func decodeSecret(s string) ([]byte, error) {
	return b32NoPad.DecodeString(s)
}

var b32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)
