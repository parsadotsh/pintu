package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/router"
	"github.com/parsadotsh/session-gate/internal/store"
)

// The test binary doubles as a small MCP server (PINTU_FAKE_MCP=1).
func TestMain(m *testing.M) {
	if os.Getenv("PINTU_FAKE_MCP") != "" {
		s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
		for _, name := range []string{"post_message", "list_channels"} {
			mcp.AddTool(s, &mcp.Tool{Name: name, Description: "Does " + name + "."},
				func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
				})
		}
		os.Stderr.WriteString("fake: token " + os.Getenv("FAKE_TOKEN") + "\n")
		s.Run(context.Background(), &mcp.StdioTransport{})
		return
	}
	os.Exit(m.Run())
}

const fakeSecret = "s3cret-value-123"

func TestManageServers(t *testing.T) {
	// Claude Desktop has two servers: one Pintu can run (with a secret),
	// one remote.
	home := t.TempDir()
	exe, _ := os.Executable()
	desktop := filepath.Join(home, "Library", "Application Support", "Claude")
	os.MkdirAll(desktop, 0o755)
	cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"chat-mcp": map[string]any{"command": exe, "env": map[string]string{"PINTU_FAKE_MCP": "1", "FAKE_TOKEN": fakeSecret}},
		"notion":   map[string]any{"url": "https://mcp.notion.com/mcp"},
	}})
	os.WriteFile(filepath.Join(desktop, "claude_desktop_config.json"), cfg, 0o600)
	prevHome := router.Home
	router.Home = func() string { return home }
	t.Cleanup(func() { router.Home = prevHome })
	if len(router.Sources()) == 0 || !strings.Contains(router.Sources()[0].Path, home) {
		t.Skip("Claude Desktop's config isn't looked for in the home folder on this OS")
	}

	db, err := store.Open(filepath.Join(t.TempDir(), "servers.db"), store.Keys{Master: store.NewKey(), TailscaleState: store.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	rt := router.New(router.Options{DB: db})
	if err := rt.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	e := newEnv(t, func(o *Options) { o.Router, o.Servers = rt, rt })
	cs := e.authed()

	// Locked: refused, like every Pintu tool.
	if out, isErr := call(t, cs, "mcp_servers", map[string]any{}); !isErr || !strings.Contains(out, "locked") {
		t.Fatalf("while locked: %q", out)
	}
	chat := e.startApproved(cs)
	c := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		args["pintu_chat"] = chat
		return call(t, cs, name, args)
	}

	out, isErr := c("mcp_servers", map[string]any{})
	if isErr || !strings.Contains(out, "Pintu doesn't run any MCP servers yet") || !strings.Contains(out, "• Chat, in Claude Desktop") ||
		!strings.Contains(out, "Notion, in Claude Desktop (a remote server") {
		t.Fatalf("empty list: %q", out)
	}

	// Copied from Claude Desktop: the secret never shows.
	out, isErr = c("add_mcp_server", map[string]any{"from": "chat-mcp"})
	if isErr || !strings.Contains(out, "Added “Chat” to Pintu, and it works: 2 tools (list_channels, post_message)") ||
		!strings.Contains(out, "FAKE_TOKEN") || !strings.Contains(out, "new chat") || strings.Contains(out, fakeSecret) {
		t.Fatalf("add from Claude Desktop: %q", out)
	}
	out, _ = c("mcp_servers", map[string]any{})
	if !strings.Contains(out, "Pintu runs 1 MCP server:\n• Chat: running, 2 tools") || strings.Contains(out, "• Chat, in Claude Desktop") {
		t.Fatalf("list: %q", out)
	}
	out, isErr = c("mcp_servers", map[string]any{"server": "CHAT"})
	if isErr || !strings.Contains(out, "Environment: FAKE_TOKEN, PINTU_FAKE_MCP (values hidden)") || !strings.Contains(out, "• post_message: Does post_message.") ||
		!strings.Contains(out, "from Claude Desktop") || !strings.Contains(out, "fake: token •••") || strings.Contains(out, fakeSecret) {
		t.Fatalf("details: %q", out)
	}

	// Refused: the same server again, a missing command, shell syntax,
	// two ways at once.
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"from": "Chat"}, "Pintu already runs Chat"},
		{map[string]any{"command": exe, "env": map[string]any{"PINTU_FAKE_MCP": "1", "FAKE_TOKEN": fakeSecret}}, "Pintu already runs this server, as “Chat”"},
		{map[string]any{"command": "no-such-mcp-server --stdio"}, "couldn't find “no-such-mcp-server”"},
		{map[string]any{"command": "npx server | tee log"}, "not in a shell"},
		{map[string]any{"command": "npx x", "url": "http://localhost:1/mcp"}, "exactly one of from, command or url"},
		{map[string]any{"url": "https://example.com/mcp"}, "only servers on this computer"},
		{map[string]any{"from": "notion"}, "can't be added to Pintu (a remote server"},
		{map[string]any{"from": "slack"}, "nothing called “slack” is set up in Claude Desktop, Claude Code or Cursor"},
		{map[string]any{"command": "/bin/sh -c true", "cwd": "~/no/such/folder"}, "there's no folder ~/no/such/folder"},
	} {
		out, isErr := c("add_mcp_server", tc.args)
		if !isErr || !strings.Contains(out, tc.want) || strings.Contains(out, fakeSecret) {
			t.Errorf("add %v: %q (want %q)", tc.args, out, tc.want)
		}
	}

	// A server that doesn't start isn't kept; its output is shown.
	out, isErr = c("add_mcp_server", map[string]any{"command": "/bin/sh -c 'echo broken: " + fakeSecret + " >&2; exit 3'", "name": "Broken",
		"env": map[string]any{"API_KEY": fakeSecret}})
	if !isErr || !strings.Contains(out, "Didn't add “Broken”: it didn't start.") || !strings.Contains(out, "broken: •••") ||
		!strings.Contains(out, "Nothing was saved.") || strings.Contains(out, fakeSecret) {
		t.Fatalf("broken server: %q", out)
	}
	if n := len(rt.Configs()); n != 1 {
		t.Fatalf("%d servers saved, want 1", n)
	}

	// Removed by a loose name.
	out, isErr = c("remove_mcp_server", map[string]any{"server": "chat"})
	if isErr || !strings.Contains(out, "Removed “Chat” from Pintu") || !strings.Contains(out, "2 tools are gone from new chats") {
		t.Fatalf("remove: %q", out)
	}
	if out, isErr := c("remove_mcp_server", map[string]any{"server": "chat"}); !isErr || !strings.Contains(out, "doesn't run any MCP servers") {
		t.Fatalf("remove again: %q", out)
	}

	// The activity log says what was added and run, never the secret.
	items, err := e.audit.Page(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(items)
	if strings.Contains(string(b), fakeSecret) {
		t.Fatalf("the secret is in the activity log: %s", b)
	}
	if !strings.Contains(string(b), `"Added MCP server Chat"`) || !strings.Contains(string(b), `"Removed MCP server Chat"`) || !strings.Contains(string(b), `"FAKE_TOKEN"`) {
		t.Fatalf("activity log: %s", b)
	}
}

func TestMatchServer(t *testing.T) {
	views := []router.View{{ID: "github", Name: "GitHub"}, {ID: "paseo-local", Name: "Paseo (local)"}, {ID: "paseo", Name: "Paseo"}}
	for q, want := range map[string]string{"github": "GitHub", "Git Hub": "GitHub", "git": "GitHub", "PASEO": "Paseo", "paseo local": "Paseo (local)"} {
		if v, err := matchServer(views, q); err != nil || v.Name != want {
			t.Errorf("%q: %v %v, want %s", q, v.Name, err, want)
		}
	}
	if _, err := matchServer(views, "slack"); err == nil || !strings.Contains(err.Error(), "It has: GitHub, Paseo (local), Paseo") {
		t.Errorf("unknown: %v", err)
	}
	views = append(views, router.View{ID: "gitlab", Name: "GitLab"})
	if _, err := matchServer(views, "git"); err == nil || !strings.Contains(err.Error(), "could be GitHub or GitLab") {
		t.Errorf("ambiguous: %v", err)
	}
}

func TestCommandLine(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		args []string
		want string
	}{
		{"npx", []string{"-y", "@modelcontextprotocol/server-github"}, "npx -y @modelcontextprotocol/server-github"},
		{"bun", []string{"run", "~/src/paseo/mcp.ts"}, "bun run ~/src/paseo/mcp.ts"},
		{"/bin/sh", []string{"-c", "echo hi; exit 3"}, "/bin/sh -c 'echo hi; exit 3'"},
		{"node", []string{"it's.js"}, `node 'it'\''s.js'`},
	} {
		if got := commandLine(tc.cmd, tc.args); got != tc.want {
			t.Errorf("%s %v: %s, want %s", tc.cmd, tc.args, got, tc.want)
		}
	}
}
