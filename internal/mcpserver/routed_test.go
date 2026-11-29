package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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

	// Claude sees it with a title, its own schema and a required session_token.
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
	if found.Title != "Discord: Post message" || !strings.Contains(string(b), `"required":["channel","session_token"]`) ||
		!strings.Contains(string(b), `"text"`) || !strings.Contains(found.Description, "From Discord") || found.Annotations.Title != "Discord: Post message" {
		t.Fatalf("tool: %+v %s", found, b)
	}

	// No session: refused, and nothing reaches the server.
	out, isErr := call(t, cs, "post_message", map[string]any{"channel": "x"})
	if !isErr || !strings.Contains(out, "start_session") || fr.got != nil {
		t.Fatalf("without a session: %q", out)
	}

	// With a session: forwarded without the token.
	tok := e.startApproved(cs)
	out, isErr = call(t, cs, "post_message", map[string]any{"session_token": tok, "channel": "sesame", "text": "hi"})
	if isErr || out != "posted" {
		t.Fatalf("call: %q", out)
	}
	if _, ok := fr.got["session_token"]; ok || fr.got["channel"] != "sesame" {
		t.Fatalf("forwarded args: %v", fr.got)
	}
	items, _ := e.audit.Page(0, 1)
	d := items[0].Detail
	if items[0].Tool != "post_message" || d["server"] != "Discord" || d["title"] != "Post message" || !strings.Contains(d["args"].(string), `channel="sesame"`) {
		t.Fatalf("audit: %+v", items[0])
	}

	// A server that's down: a plain error for Claude.
	fr.down = true
	out, isErr = call(t, cs, "post_message", map[string]any{"session_token": tok, "channel": "x"})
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
}
