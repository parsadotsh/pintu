package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/chats"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/router"
)

type fakeRouter struct {
	mu    sync.Mutex
	tools []router.Exposed
	got   map[string]any
	down  bool
}

func (f *fakeRouter) Exposed() []router.Exposed {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]router.Exposed(nil), f.tools...)
}

func (f *fakeRouter) Call(_ context.Context, name string, args map[string]any) (*mcp.CallToolResult, router.Exposed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.tools {
		if e.Name == name {
			if f.down {
				return nil, e, &router.ErrServerDown{Server: e.Server, Detail: "exit status 1"}
			}
			f.got = args
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "posted"}}}, e, nil
		}
	}
	return nil, router.Exposed{}, nil
}

func TestRoutedTools(t *testing.T) {
	fr := &fakeRouter{tools: []router.Exposed{{
		Name: "post_message", Upstream: "post_message", ServerID: "discord", Server: "Discord",
		Tool: &mcp.Tool{Name: "post_message", Description: "Post a message.", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{"channel": map[string]any{"type": "string"}, "text": map[string]any{"type": "string"}},
			"required": []any{"channel"},
		}, Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)}},
	}}}
	e := newEnv(t, func(o *Options) { o.Router = fr })
	cs := e.authed()
	if !e.srv.ToolsListedAt().IsZero() {
		t.Fatal("listed before any tools/list")
	}

	// Claude sees it with a title and its own schema, plus pintu_chat.
	var found *mcp.Tool
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "post_message" {
			found = tool
		}
	}
	if found == nil {
		t.Fatal("routed tool not listed")
	}
	if e.srv.ToolsListedAt().IsZero() {
		t.Fatal("tools/list not noticed")
	}
	b, _ := json.Marshal(found.InputSchema)
	if found.Title != "Discord: Post message" || !strings.Contains(string(b), `"required":["channel","pintu_chat"]`) || !strings.Contains(string(b), `"text":{"type":"string"}`) ||
		!strings.Contains(string(b), `"text"`) || !strings.Contains(found.Description, "From Discord") || found.Annotations.Title != "Discord: Post message" {
		t.Fatalf("tool: %+v %s", found, b)
	}

	// Locked: refused, and nothing reaches the server.
	out, isErr := call(t, cs, "post_message", map[string]any{"channel": "x"})
	if !isErr || !strings.HasPrefix(out, "Pintu is locked for Claude.") || fr.got != nil {
		t.Fatalf("while locked: %q", out)
	}

	// Unlocked: forwarded as is.
	chat := e.startApproved(cs)
	out, isErr = call(t, cs, "post_message", map[string]any{"pintu_chat": chat, "channel": "pintu", "text": "hi"})
	if isErr || out != "posted" {
		t.Fatalf("call: %q", out)
	}
	if len(fr.got) != 2 || fr.got["channel"] != "pintu" {
		t.Fatalf("forwarded args: %v", fr.got)
	}
	items, _ := e.audit.Page(0, 1)
	d := items[0].Detail
	if items[0].Tool != "post_message" || d["server"] != "Discord" || d["title"] != "Post message" || !strings.Contains(d["args"].(string), `channel="pintu"`) {
		t.Fatalf("audit: %+v", items[0])
	}

	// A server that's down: a plain error for Claude.
	fr.down = true
	out, isErr = call(t, cs, "post_message", map[string]any{"pintu_chat": chat, "channel": "x"})
	if !isErr || !strings.Contains(out, "The Discord MCP server isn't running (exit status 1)") {
		t.Fatalf("down: %q", out)
	}

	// Removed from the router: removed from the list.
	fr.mu.Lock()
	fr.tools = nil
	fr.mu.Unlock()
	e.srv.SyncRouted()
	for tool := range cs.Tools(context.Background(), nil) {
		if tool != nil && tool.Name == "post_message" {
			t.Fatal("removed tool still listed")
		}
	}
}

func TestRequestLimit(t *testing.T) {
	limit := time.Duration(0)
	e := newEnv(t, func(o *Options) {
		o.ApprovalWait = 2 * time.Minute
		o.RequestLimit = func() time.Duration { return limit }
	})
	if w := e.srv.approvalWait(); w != 2*time.Minute {
		t.Fatalf("no limit: %v", w)
	}
	// Without a limit, a command gets its default timeout: not "capped"
	// (which would blame Cloudflare for a timeout of 0 s).
	if c, d := e.srv.capTimeout(0), e.srv.opts.Tools.Config().DefaultTimeout; c != d || d == 0 {
		t.Fatalf("no limit, default timeout: %v, want %v", c, d)
	}
	limit = 100 * time.Second
	if w := e.srv.approvalWait(); w != 90*time.Second {
		t.Fatalf("Cloudflare: %v", w)
	}
	if c := e.srv.capTimeout(200 * time.Second); c != 90*time.Second {
		t.Fatalf("command cap: %v", c)
	}
	if c := e.srv.capTimeout(30 * time.Second); c != 30*time.Second {
		t.Fatalf("short command: %v", c)
	}

	// A command cut by the cap (not by its own timeout) says why, and what
	// to do instead.
	limit = 11 * time.Second // cap: 1 s
	cs := e.authed()
	chat := e.startApproved(cs)
	out, _ := call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "sleep 5", "timeout_seconds": 10})
	if !strings.Contains(out, "Timed out after 1.") || !strings.Contains(out, "Cloudflare, which ends any request at 11 s") || !strings.Contains(out, "in the background") {
		t.Fatalf("capped command: %q", out)
	}
	out, _ = call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "sleep 5", "timeout_seconds": 1})
	if strings.Contains(out, "Cloudflare") {
		t.Fatalf("own timeout mentions Cloudflare: %q", out)
	}
}

func TestHostCheck(t *testing.T) {
	origin := "https://pintu.example.com"
	e := newEnv(t, func(o *Options) { o.Origin = func() string { return origin } })
	// httptest listens on 127.0.0.1: a loopback listener, like a tunnel's target.
	for host, want := range map[string]int{
		"pintu.example.com": 404, // past the Host check (wrong path → 404)
		"localhost":         404,
		"127.0.0.1":         404,
		"evil.example.net":  403,
	} {
		req, _ := http.NewRequest("POST", e.http.URL+"/mcp/wrong", strings.NewReader("{}"))
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("Host %s: %d, want %d", host, resp.StatusCode, want)
		}
	}
}

// A call after a while without any (ResumeAfter) is passed to OnResumed,
// for the owner's "Claude resumed" notice; calls in quick succession aren't.
func TestResumeIsNoticed(t *testing.T) {
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	got := make(chan string, 4)
	e := newEnv(t, func(o *Options) {
		o.Gate = gate.New(gate.DefaultConfig(), clock, nil, nil)
		o.Now = clock
		o.OnResumed = func(app gate.App, _ gate.Session, idle time.Duration, action string, chat chats.Chat) {
			got <- fmt.Sprintf("%s · %v · %s · %s", app.Name, idle, action, chat.Title)
		}
	})
	cs := e.authed()
	chat := e.startApproved(cs)
	call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "true"})
	advance(4 * time.Minute)
	call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "true"})
	advance(6 * time.Minute)
	call(t, cs, "run_command", map[string]any{"pintu_chat": chat, "command": "echo hi"})
	select {
	case s := <-got:
		if s != "Claude · 6m0s · Ran echo hi · testing" {
			t.Fatalf("resumed: %q", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no resume noticed")
	}
	time.Sleep(100 * time.Millisecond)
	if len(got) != 0 {
		t.Fatalf("extra notices: %q", <-got)
	}
}
