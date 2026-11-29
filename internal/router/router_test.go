package router

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/store"
)

// The test binary doubles as an MCP server (stdio) when SESAME_FAKE_MCP is
// set: tools echo, read_file (clashes with Sesame's) and crash.
func TestMain(m *testing.M) {
	if os.Getenv("SESAME_FAKE_MCP") != "" {
		fakeServer()
		return
	}
	os.Exit(m.Run())
}

type echoIn struct {
	Text string `json:"text"`
}

func fakeServer() {
	s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: "Echoes text.\nMore lines.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + in.Text}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "read_file", Description: "Clashes with Sesame."},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fake read"}}}, nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "crash", Description: "Exits."},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			os.Stderr.WriteString("crashing now\n")
			os.Exit(3)
			return nil, nil, nil
		})
	os.Stderr.WriteString("fake server ready\n")
	s.Run(context.Background(), &mcp.StdioTransport{})
}

func testDB(t *testing.T) *store.DB {
	t.Helper()
	k := make([]byte, 32)
	db, err := store.Open(filepath.Join(t.TempDir(), "db.sqlite"), store.Keys{Master: k, TailscaleState: k})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func fake(name string) Server {
	exe, _ := os.Executable()
	return Server{Name: name, Transport: TransportStdio, Command: exe, Env: map[string]string{"SESAME_FAKE_MCP": "1"}}
}

func waitStatus(t *testing.T, r *Router, id string, want ...string) View {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, v := range r.Views() {
			if v.ID == id {
				for _, w := range want {
					if v.Status == w {
						return v
					}
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("server %s never reached %v: %+v", id, want, r.Views())
	return View{}
}

func TestRouter(t *testing.T) {
	db := testDB(t)
	changes := make(chan struct{}, 100)
	r := New(Options{DB: db, OnChange: func() { changes <- struct{}{} }})
	defer r.Close()

	a, err := r.Add(fake("Alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "alpha" {
		t.Fatalf("id %q", a.ID)
	}
	v := waitStatus(t, r, "alpha", StatusReady)
	if len(v.Tools) != 3 || v.EnvKeys[0] != "SESAME_FAKE_MCP" {
		t.Fatalf("view: %+v", v)
	}
	// read_file clashes with Sesame's own tool, so it gets a prefix.
	names := map[string]string{}
	for _, e := range r.Exposed() {
		names[e.Upstream] = e.Name
	}
	if names["echo"] != "echo" || names["read_file"] != "alpha__read_file" {
		t.Fatalf("exposed names: %v", names)
	}
	for _, tv := range v.Tools {
		if tv.Name == "read_file" && (tv.ClashWith != "Sesame" || tv.Exposed != "alpha__read_file") {
			t.Fatalf("clash note: %+v", tv)
		}
		if tv.Name == "echo" && (!tv.ReadOnly || tv.Description != "Echoes text." || tv.Title != "Echo") {
			t.Fatalf("echo view: %+v", tv)
		}
	}
	if r.ChangedAt().IsZero() {
		t.Fatal("tools appeared but ChangedAt is zero")
	}

	// Call through.
	res, ex, err := r.Call(context.Background(), "echo", map[string]any{"text": "hi"})
	if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "echo: hi" || ex.Server != "Alpha" {
		t.Fatalf("call: %v %+v", err, res)
	}

	// A second server with the same tools: the newer one gets prefixes.
	if _, err := r.Add(fake("Beta")); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r, "beta", StatusReady)
	names = map[string]string{}
	for _, e := range r.Exposed() {
		if e.ServerID == "beta" {
			names[e.Upstream] = e.Name
		}
	}
	if names["echo"] != "beta__echo" || names["read_file"] != "beta__read_file" {
		t.Fatalf("beta names: %v", names)
	}

	// Turning a tool off hides it; on again shows it.
	before := r.ChangedAt()
	time.Sleep(5 * time.Millisecond)
	if err := r.SetTool("alpha", "echo", false); err != nil {
		t.Fatal(err)
	}
	for _, e := range r.Exposed() {
		if e.ServerID == "alpha" && e.Upstream == "echo" {
			t.Fatal("disabled tool still exposed")
		}
	}
	if !r.ChangedAt().After(before) {
		t.Fatal("ChangedAt didn't move")
	}
	// Nothing else is renamed: beta's echo keeps its name.
	if _, _, err := r.Call(context.Background(), "beta__echo", map[string]any{"text": "x"}); err != nil {
		t.Fatalf("beta echo renamed: %v", err)
	}
	if _, _, err := r.Call(context.Background(), "echo", map[string]any{"text": "x"}); err == nil {
		t.Fatal("switched-off tool still callable")
	}
	r.SetTool("alpha", "", true)

	// A crash: the server is marked stopped, with its last words; the next
	// call starts it again.
	r.Call(context.Background(), "crash", map[string]any{"text": ""})
	v = waitStatus(t, r, "alpha", StatusError)
	if !strings.Contains(strings.Join(r.Log("alpha"), "\n"), "crashing now") {
		t.Fatalf("log: %v", r.Log("alpha"))
	}
	res, _, err = r.Call(context.Background(), "beta__echo", map[string]any{"text": "still"})
	if err != nil || res.Content[0].(*mcp.TextContent).Text != "echo: still" {
		t.Fatalf("other server affected: %v", err)
	}
	// alpha's tools stay listed under the same names while it's down, and
	// calling one starts it again.
	names2 := map[string]string{}
	for _, e := range r.Exposed() {
		names2[e.ServerID+"/"+e.Upstream] = e.Name
	}
	if names2["alpha/echo"] != "echo" || names2["beta/echo"] != "beta__echo" {
		t.Fatalf("names moved while alpha was down: %v", names2)
	}
	res, _, err = r.Call(context.Background(), "echo", map[string]any{"text": "back"})
	if err != nil || res.Content[0].(*mcp.TextContent).Text != "echo: back" {
		t.Fatalf("call after crash: %v", err)
	}
	waitStatus(t, r, "alpha", StatusReady)
	r.Restart("alpha")
	waitStatus(t, r, "alpha", StatusReady)

	// Saved: a new router finds both.
	r.Close()
	r2 := New(Options{DB: db})
	if err := r2.Start(); err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	waitStatus(t, r2, "alpha", StatusReady)
	waitStatus(t, r2, "beta", StatusReady)

	// Off, then removed.
	if err := r2.SetEnabled("beta", false); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, r2, "beta", StatusOff)
	if err := r2.Remove("beta"); err != nil {
		t.Fatal(err)
	}
	if len(r2.Views()) != 1 {
		t.Fatalf("views after remove: %+v", r2.Views())
	}
}

func TestStartFailures(t *testing.T) {
	r := New(Options{DB: testDB(t)})
	defer r.Close()
	_, _, err := r.Test(context.Background(), Server{Name: "X", Transport: TransportStdio, Command: "sesame-no-such-command-xyz"})
	if err == nil || !strings.Contains(err.Error(), "Couldn't find “sesame-no-such-command-xyz”") {
		t.Fatalf("not found: %v", err)
	}
	_, _, err = r.Test(context.Background(), Server{Name: "X", Transport: TransportHTTP, URL: "http://127.0.0.1:1/mcp"})
	if err == nil || !strings.Contains(err.Error(), "Can't reach http://127.0.0.1:1/mcp") {
		t.Fatalf("offline: %v", err)
	}
	if err := Validate(&Server{Name: "X", Transport: TransportHTTP, URL: "https://example.com/mcp"}); err == nil {
		t.Fatal("remote URL accepted")
	}
	tools, log, err := r.Test(context.Background(), fake("Gamma"))
	if err != nil || len(tools) != 3 || !strings.Contains(strings.Join(log, "\n"), "fake server ready") {
		t.Fatalf("test: %v %d %v", err, len(tools), log)
	}
}

func TestParse(t *testing.T) {
	cases := []struct {
		in, kind, name, cmd string
		args                []string
		env                 map[string]string
		url                 string
	}{
		{in: "npx -y @modelcontextprotocol/server-github", kind: "command", name: "Github", cmd: "npx", args: []string{"-y", "@modelcontextprotocol/server-github"}},
		{in: `GITHUB_TOKEN=abc bun run "~/src/paseo/mcp.ts"`, kind: "command", name: "Paseo", cmd: "bun", args: []string{"run", "~/src/paseo/mcp.ts"}, env: map[string]string{"GITHUB_TOKEN": "abc"}},
		{in: "uvx mcp-server-fetch", kind: "command", name: "Fetch", cmd: "uvx", args: []string{"mcp-server-fetch"}},
		{in: `{"mcpServers": {"discord-mcp": {"command": "node", "args": ["/opt/discord/index.js"], "env": {"TOKEN": "x"}}}}`, kind: "config", name: "Discord", cmd: "node", args: []string{"/opt/discord/index.js"}, env: map[string]string{"TOKEN": "x"}},
		{in: `"paseo": {"command": "paseo", "args": ["mcp"]},`, kind: "config", name: "Paseo", cmd: "paseo", args: []string{"mcp"}},
		{in: "http://localhost:3456/mcp", kind: "URL", name: "Local server 3456", url: "http://localhost:3456/mcp"},
		{in: `{"url": "http://127.0.0.1:9000/mcp"}`, kind: "config", name: "Server", url: "http://127.0.0.1:9000/mcp"},
	}
	for _, c := range cases {
		p, err := Parse(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		s := p.Server
		if p.Kind != c.kind || s.Name != c.name || s.Command != c.cmd || strings.Join(s.Args, " ") != strings.Join(c.args, " ") || s.URL != c.url || len(s.Env) != len(c.env) {
			t.Fatalf("%s: got %+v (%s)", c.in, s, p.Kind)
		}
		for k, v := range c.env {
			if s.Env[k] != v {
				t.Fatalf("%s: env %v", c.in, s.Env)
			}
		}
	}
	if _, err := Parse(`{"mcpServers": {"notion": {"url": "https://mcp.notion.com/mcp"}}}`); err == nil {
		t.Fatal("remote server parsed")
	}
	if _, err := Parse("echo 'unclosed"); err == nil {
		t.Fatal("unclosed quote parsed")
	}
}

func TestDiscover(t *testing.T) {
	dir := t.TempDir()
	desktop := filepath.Join(dir, "desktop.json")
	code := filepath.Join(dir, "claude.json")
	os.WriteFile(desktop, []byte(`{"mcpServers": {"filesystem": {"command": "npx", "args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]},
		"remote": {"url": "https://example.com/mcp"}}}`), 0o600)
	os.WriteFile(code, []byte(`{"numStartups": 3, "mcpServers": {"paseo": {"type": "http", "url": "http://localhost:6767/mcp"}}, "projects": {}}`), 0o600)
	have := []Server{{Transport: TransportHTTP, URL: "http://localhost:6767/mcp/"}}
	found := Discover([]Source{{"Claude Desktop", desktop}, {"Claude Code", code}, {"Cursor", filepath.Join(dir, "missing.json")}}, have)
	if len(found) != 3 {
		t.Fatalf("found %+v", found)
	}
	if found[0].Server.Name != "Filesystem" || found[0].Unsupported != "" || found[0].Server.Source != "Claude Desktop" {
		t.Fatalf("filesystem: %+v", found[0])
	}
	if found[1].Unsupported == "" {
		t.Fatalf("remote server importable: %+v", found[1])
	}
	if found[2].Server.Name != "Paseo" || !found[2].Already {
		t.Fatalf("paseo: %+v", found[2])
	}
}
