package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/router"
)

// Managing the owner's MCP servers from Claude (by voice, say): list them
// or look at one, add one, remove one. Replies are short and readable;
// secret values (env vars, headers) never appear in them or in the log.

// Servers manages the owner's MCP servers (package router).
type Servers interface {
	Views() []router.View
	View(id string) (router.View, bool)
	Configs() []router.Server
	Config(id string) (router.Server, bool)
	Log(id string) []string
	Add(s router.Server) (router.Server, error)
	Remove(id string) error
}

// Access. Some tools change Pintu itself (which servers it runs), so they
// need full access. Every unlock gives full access for now; when sessions
// get narrower levels, fullAccess is where to check them.
var needsFullAccess = map[string]bool{"mcp_servers": true, "add_mcp_server": true, "remove_mcp_server": true}

func allows(sess gate.Session, tool string) bool {
	return !needsFullAccess[tool] || fullAccess(sess)
}

func fullAccess(gate.Session) bool { return true }

// addWait is how long add_mcp_server waits for a new server to start:
// under the ~12 s after which Claude's apps move a call to the background.
var addWait = 10 * time.Second

type mcpServersIn struct {
	PintuChat string `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	Server    string `json:"server,omitempty" jsonschema:"Optional: one server's name, to see it in detail (what it runs, its settings with secret values hidden, its tools and its recent output)."`
}

type addServerIn struct {
	PintuChat string            `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	From      string            `json:"from,omitempty" jsonschema:"A server the user already set up in Claude Desktop, Claude Code or Cursor, by its name as mcp_servers lists it. Its settings, secrets included, are copied without passing through this chat."`
	Command   string            `json:"command,omitempty" jsonschema:"Or: the command line that starts a local server, e.g. npx -y @modelcontextprotocol/server-github. It runs directly (not in a shell), from the user's login PATH."`
	URL       string            `json:"url,omitempty" jsonschema:"Or: the address of an MCP server already running on this computer, e.g. http://localhost:3456/mcp. Remote servers can't be added: they go in Claude as connectors."`
	Name      string            `json:"name,omitempty" jsonschema:"What to call it. Default: from the command, or its name where it came from."`
	Env       map[string]string `json:"env,omitempty" jsonschema:"Environment variables it needs, such as API keys. Pintu keeps the values and never shows them again."`
	Cwd       string            `json:"cwd,omitempty" jsonschema:"The folder to start it in. Default: the home folder."`
}

type removeServerIn struct {
	PintuChat string `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	Server    string `json:"server" jsonschema:"The server's name, as mcp_servers lists it."`
}

func (s *Server) addManageTools() {
	addTool(s, &mcp.Tool{
		Name:  "mcp_servers",
		Title: "List MCP servers",
		Description: `List the MCP servers Pintu runs on the user's computer (their tools reach Claude through Pintu), with their status, and the servers found in Claude Desktop, Claude Code or Cursor that could be added.

Pass server to see one in detail: what it runs, its settings (secret values hidden), its tools and its recent output.`,
		Annotations: &mcp.ToolAnnotations{Title: "List MCP servers", ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.mcpServers)

	addTool(s, &mcp.Tool{
		Name:  "add_mcp_server",
		Title: "Add an MCP server",
		Description: `Add an MCP server to Pintu, so its tools reach Claude through Pintu. Give one of from, command or url. Tell the user what you're adding: the reply says exactly what runs.

- Best: from, a server the user already set up in Claude Desktop, Claude Code or Cursor (mcp_servers lists them). Its secrets never pass through this chat.
- Pintu starts it first: if it doesn't work, nothing is saved, and you get the reason and its output.
- Its tools appear in a new chat, not this one: tell the user.`,
		Annotations: &mcp.ToolAnnotations{Title: "Add an MCP server", DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, s.addServer)

	addTool(s, &mcp.Tool{
		Name:        "remove_mcp_server",
		Title:       "Remove an MCP server",
		Description: "Remove an MCP server from Pintu: it stops, its settings and secrets are deleted, and its tools are gone from new chats.",
		Annotations: &mcp.ToolAnnotations{Title: "Remove an MCP server", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, s.removeServer)
}

// ---- mcp_servers ----

func (s *Server) mcpServers(ctx context.Context, req *mcp.CallToolRequest, in mcpServersIn) (*mcp.CallToolResult, any, error) {
	q := strings.TrimSpace(in.Server)
	what := "the MCP servers"
	if q != "" {
		what = "MCP server " + q
	}
	cl, deny := s.authorize(req, "mcp_servers", "Looked at", what, in.PintuChat)
	if deny != nil {
		return deny, nil, nil
	}
	entry := audit.Entry{Event: audit.EventToolCall, Tool: "mcp_servers", SessionID: cl.sess.ID, Source: source(req),
		Outcome: audit.OutcomeOK, Summary: "Looked at " + what, Detail: map[string]any{"chat": cl.chat}}
	sv := s.opts.Servers
	if q == "" {
		s.opts.Audit.Record(entry)
		return text("%s", listText(sv.Views(), router.Discover(router.Sources(), sv.Configs()))), nil, nil
	}
	v, err := matchServer(sv.Views(), q)
	if err != nil {
		entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
		s.opts.Audit.Record(entry)
		return toolError("%s", sentence(err.Error())), nil, nil
	}
	entry.Summary, entry.Detail["mcp_server"] = "Looked at MCP server "+v.Name, v.Name
	s.opts.Audit.Record(entry)
	cfg, _ := sv.Config(v.ID)
	return text("%s", detailText(v, cfg, sv.Log(v.ID))), nil, nil
}

func listText(views []router.View, found []router.Found) string {
	var b strings.Builder
	switch len(views) {
	case 0:
		b.WriteString("Pintu doesn't run any MCP servers yet.\n")
	case 1:
		b.WriteString("Pintu runs 1 MCP server:\n")
	default:
		fmt.Fprintf(&b, "Pintu runs %d MCP servers:\n", len(views))
	}
	for _, v := range views {
		fmt.Fprintf(&b, "• %s: %s\n", v.Name, statusText(v))
	}
	var add, other []string
	for _, f := range found {
		switch {
		case f.Already:
		case f.Unsupported != "":
			other = append(other, fmt.Sprintf("• %s, in %s (%s)", f.Server.Name, f.Source, lowerFirst(strings.TrimSuffix(f.Unsupported, "."))))
		default:
			add = append(add, fmt.Sprintf("• %s, in %s", f.Server.Name, f.Source))
		}
	}
	if len(add) > 0 {
		b.WriteString("\nFound on this computer, not added yet (add one with add_mcp_server from=\"<name>\"):\n")
		b.WriteString(strings.Join(add, "\n") + "\n")
	}
	if len(other) > 0 {
		b.WriteString("\nAlso found, but not for Pintu:\n" + strings.Join(other, "\n") + "\n")
	}
	return b.String()
}

// statusText says how a server is doing, in a few words.
func statusText(v router.View) string {
	on := 0
	for _, t := range v.Tools {
		if t.Enabled {
			on++
		}
	}
	switch v.Status {
	case router.StatusReady:
		s := plural(on, "tool")
		if off := len(v.Tools) - on; off > 0 {
			s += fmt.Sprintf(" (%d more turned off)", off)
		}
		return "running, " + s
	case router.StatusEmpty:
		return "running, but it has no tools"
	case router.StatusStarting:
		return "starting"
	case router.StatusOff:
		return "turned off (in Pintu's Tools page)"
	case router.StatusOffline:
		return "can't be reached (is it running at " + v.URL + "?)"
	}
	return "not working" + detailSuffix(v.Detail)
}

func detailSuffix(d string) string {
	if d = strings.TrimSpace(d); d == "" {
		return ""
	}
	return ": " + d
}

func detailText(v router.View, cfg router.Server, log []string) string {
	hide := secretValues(cfg)
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s.\n", v.Name, strings.TrimSuffix(mask(statusText(v), hide), "."))
	if v.Transport == router.TransportHTTP {
		fmt.Fprintf(&b, "Connects to: %s\n", v.URL)
	} else {
		fmt.Fprintf(&b, "Runs: %s\n", mask(commandLine(v.Command, v.Args), hide))
	}
	if v.Cwd != "" {
		fmt.Fprintf(&b, "In folder: %s\n", v.Cwd)
	}
	if len(v.EnvKeys) > 0 {
		fmt.Fprintf(&b, "Environment: %s (values hidden)\n", strings.Join(v.EnvKeys, ", "))
	}
	if len(v.HeaderKeys) > 0 {
		fmt.Fprintf(&b, "Headers: %s (values hidden)\n", strings.Join(v.HeaderKeys, ", "))
	}
	added := "Added " + v.AddedAt.Local().Format("2 Jan 2006")
	if v.Source != "" {
		added += ", from " + v.Source
	}
	b.WriteString(added + ".\n")
	if len(v.Tools) > 0 {
		b.WriteString("Tools:\n")
		const most = 30
		for i, t := range v.Tools {
			if i == most {
				fmt.Fprintf(&b, "• … and %d more\n", len(v.Tools)-most)
				break
			}
			line := "• " + t.Name
			if t.Exposed != "" {
				line += ", which Claude sees as " + t.Exposed
			}
			if !t.Enabled {
				line += " (turned off)"
			}
			if t.Description != "" {
				line += ": " + truncate(t.Description, 90)
			}
			b.WriteString(line + "\n")
		}
	}
	if len(log) > 0 {
		const keep = 10
		if len(log) > keep {
			log = log[len(log)-keep:]
		}
		b.WriteString("Recent output:\n")
		for _, l := range log {
			b.WriteString("  " + truncate(mask(l, hide), 200) + "\n")
		}
	}
	return b.String()
}

// ---- add_mcp_server ----

func (s *Server) addServer(ctx context.Context, req *mcp.CallToolRequest, in addServerIn) (*mcp.CallToolResult, any, error) {
	what := firstNonEmpty(in.From, in.Command, in.URL, in.Name)
	cl, deny := s.authorize(req, "add_mcp_server", "Added MCP server", truncate(what, 120), in.PintuChat)
	if deny != nil {
		return deny, nil, nil
	}
	entry := audit.Entry{Event: audit.EventToolCall, Tool: "add_mcp_server", SessionID: cl.sess.ID, Source: source(req),
		Summary: "Added MCP server " + truncate(what, 200), Detail: map[string]any{"chat": cl.chat}}
	fail := func(format string, a ...any) (*mcp.CallToolResult, any, error) {
		msg := fmt.Sprintf(format, a...)
		entry.Summary = strings.Replace(entry.Summary, "Added", "Didn't add", 1)
		first, _, _ := strings.Cut(msg, "\n")
		entry.Outcome, entry.Detail["error"] = audit.OutcomeError, truncate(first, 300)
		s.opts.Audit.Record(entry)
		return toolError("%s", msg), nil, nil
	}

	cfg, err := s.serverToAdd(in)
	if err != nil {
		return fail("Didn't add the server: %s.", strings.TrimSuffix(err.Error(), "."))
	}
	hide := secretValues(cfg)
	entry.Summary = "Added MCP server " + cfg.Name
	entry.Detail["mcp_server"] = cfg.Name
	entry.Detail["runs"] = truncate(mask(runs(cfg), hide), 1000)
	if len(cfg.Env) > 0 {
		entry.Detail["env"] = sortedKeys(cfg.Env)
	}
	if cfg.Source != "" {
		entry.Detail["from"] = cfg.Source
	}
	for _, have := range s.opts.Servers.Configs() {
		if router.Same(have, cfg) {
			return fail("Pintu already runs this server, as “%s”.", have.Name)
		}
		if strings.EqualFold(have.Name, cfg.Name) {
			return fail("Pintu already has a server called “%s”: give this one another name, or remove that one first.", have.Name)
		}
	}

	saved, err := s.opts.Servers.Add(cfg)
	if err != nil {
		return fail("Didn't add “%s”: %s.", cfg.Name, strings.TrimSuffix(err.Error(), "."))
	}
	v := s.waitStarted(ctx, saved.ID)
	how := "It runs: " + mask(runs(saved), hide)
	if saved.Transport == router.TransportHTTP {
		how = "It connects to " + saved.URL
	}
	if len(saved.Env) > 0 {
		how += ", with " + strings.Join(sortedKeys(saved.Env), ", ") + " set (values hidden)"
	}
	how += "."
	switch v.Status {
	case router.StatusReady, router.StatusEmpty:
		entry.Outcome, entry.Detail["tools"] = audit.OutcomeOK, len(v.Tools)
		s.opts.Audit.Record(entry)
		if v.Status == router.StatusEmpty {
			return text("Added “%s” to Pintu. It's running, but it offers no tools.\n%s", saved.Name, how), nil, nil
		}
		return text("Added “%s” to Pintu, and it works: %s.\n%s\n%s", saved.Name, toolSummary(v.Tools), how, newChat), nil, nil
	case router.StatusStarting:
		entry.Outcome, entry.Detail["note"] = audit.OutcomeOK, "still starting"
		s.opts.Audit.Record(entry)
		return text("Added “%s” to Pintu. It's still starting (a first run can take a while, e.g. while npx downloads it): check on it with mcp_servers in a minute.\n%s\nOnce it runs: %s", saved.Name, how, lowerFirst(newChat)), nil, nil
	}
	// It didn't start: take it out again.
	log := s.opts.Servers.Log(saved.ID)
	s.opts.Servers.Remove(saved.ID)
	why := v.Detail
	if v.Status == router.StatusOffline {
		why = "Pintu can't reach " + saved.URL + ". Make sure the server is running there, then try again."
	}
	msg := fmt.Sprintf("Didn't add “%s”: it didn't start. %s\n%s", saved.Name, mask(why, hide), how)
	if out := outputLines(log, hide, 12); out != "" {
		msg += "\nIts output:\n" + out
	}
	msg += "\nNothing was saved."
	return fail("%s", msg)
}

// newChat says where a new server's tools show up.
const newChat = "Its tools reach Claude in a new chat, not this one: tell the user to start one. If they don't show up there either, the user can turn Pintu off and on again in Claude (Customize → Connectors)."

// serverToAdd checks add_mcp_server's arguments and makes the server's
// configuration.
func (s *Server) serverToAdd(in addServerIn) (router.Server, error) {
	given := 0
	for _, v := range []string{in.From, in.Command, in.URL} {
		if strings.TrimSpace(v) != "" {
			given++
		}
	}
	if given != 1 {
		return router.Server{}, errors.New("give exactly one of from, command or url")
	}
	var cfg router.Server
	switch {
	case strings.TrimSpace(in.From) != "":
		f, err := findImportable(in.From, router.Discover(router.Sources(), s.opts.Servers.Configs()))
		if err != nil {
			return cfg, err
		}
		cfg = f.Server
		cfg.Source = f.Source
	case strings.TrimSpace(in.Command) != "":
		p, err := router.Parse(in.Command)
		if err != nil {
			return cfg, err
		}
		if p.Kind == "URL" {
			return cfg, errors.New("that's an address: pass it as url")
		}
		cfg = p.Server
		if err := directCommand(cfg); err != nil {
			return cfg, err
		}
	default:
		p, err := router.Parse(in.URL)
		if err != nil || p.Kind != "URL" {
			return cfg, errors.New("url should be an address like http://localhost:3456/mcp")
		}
		cfg = p.Server
	}
	if n := strings.TrimSpace(in.Name); n != "" {
		cfg.Name = n
	}
	if len(in.Env) > 0 {
		if cfg.Transport != router.TransportStdio {
			return cfg, errors.New("env is for servers Pintu starts with a command, not for a URL")
		}
		if len(in.Env)+len(cfg.Env) > 50 {
			return cfg, errors.New("that's too many environment variables (50 at most)")
		}
		if cfg.Env == nil {
			cfg.Env = map[string]string{}
		}
		for k, v := range in.Env {
			if len(v) > 16<<10 || strings.ContainsRune(v, 0) {
				return cfg, fmt.Errorf("the value of %s is too long or not text", k)
			}
			cfg.Env[strings.TrimSpace(k)] = v
		}
	}
	if c := strings.TrimSpace(in.Cwd); c != "" {
		if cfg.Transport != router.TransportStdio {
			return cfg, errors.New("cwd is for servers Pintu starts with a command, not for a URL")
		}
		if !filepath.IsAbs(expandHome(c)) {
			return cfg, fmt.Errorf("cwd should be a full path, like ~/src/project, not %s", c)
		}
		if fi, err := os.Stat(expandHome(c)); err != nil || !fi.IsDir() {
			return cfg, fmt.Errorf("there's no folder %s", c)
		}
		cfg.Cwd = c
	}
	if err := router.Validate(&cfg); err != nil {
		return cfg, err
	}
	if cfg.Transport == router.TransportStdio {
		if _, err := router.LookPath(expandHome(cfg.Command)); err != nil {
			return cfg, fmt.Errorf("couldn't find “%s” on this computer. Check that it's installed and on the user's shell PATH", cfg.Command)
		}
	}
	return cfg, nil
}

// directCommand refuses shell syntax: Pintu starts the command itself.
func directCommand(cfg router.Server) error {
	for _, w := range append([]string{cfg.Command}, cfg.Args...) {
		switch w {
		case "|", "||", "&&", ";", "&", ">", ">>", "<", "2>&1":
			return errors.New("Pintu starts the command directly, not in a shell, so it can't use |, &&, ;, & or redirects. Give just the command that starts the server")
		}
		if strings.Contains(w, "$(") || strings.Contains(w, "`") {
			return errors.New("Pintu starts the command directly, not in a shell, so $(…) and backquotes don't work. Give the values themselves")
		}
	}
	return nil
}

// waitStarted waits (up to addWait) for a new server to finish starting.
func (s *Server) waitStarted(ctx context.Context, id string) router.View {
	deadline := time.Now().Add(addWait)
	for {
		v, ok := s.opts.Servers.View(id)
		if !ok || v.Status != router.StatusStarting || time.Now().After(deadline) {
			return v
		}
		select {
		case <-ctx.Done():
			return v
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// findImportable finds a server in another app's config by its name there
// or its display name.
func findImportable(q string, found []router.Found) (router.Found, error) {
	key := normName(q)
	var names []string
	for _, f := range found {
		if normName(f.Key) == key || normName(f.Server.Name) == key {
			switch {
			case f.Already:
				return f, fmt.Errorf("Pintu already runs %s (from %s)", f.Server.Name, f.Source)
			case f.Unsupported != "":
				return f, fmt.Errorf("%s, in %s, can't be added to Pintu (%s)", f.Server.Name, f.Source, lowerFirst(strings.TrimSuffix(f.Unsupported, ".")))
			}
			return f, nil
		}
		if !f.Already && f.Unsupported == "" {
			names = append(names, f.Server.Name+" ("+f.Source+")")
		}
	}
	if len(names) == 0 {
		return router.Found{}, fmt.Errorf("nothing called “%s” is set up in Claude Desktop, Claude Code or Cursor, and there's nothing else there to add", q)
	}
	return router.Found{}, fmt.Errorf("nothing called “%s” is set up in Claude Desktop, Claude Code or Cursor. These can be added: %s", q, strings.Join(names, ", "))
}

// ---- remove_mcp_server ----

func (s *Server) removeServer(ctx context.Context, req *mcp.CallToolRequest, in removeServerIn) (*mcp.CallToolResult, any, error) {
	cl, deny := s.authorize(req, "remove_mcp_server", "Removed MCP server", truncate(in.Server, 120), in.PintuChat)
	if deny != nil {
		return deny, nil, nil
	}
	entry := audit.Entry{Event: audit.EventToolCall, Tool: "remove_mcp_server", SessionID: cl.sess.ID, Source: source(req),
		Summary: "Removed MCP server " + truncate(in.Server, 200), Detail: map[string]any{"chat": cl.chat}}
	v, err := matchServer(s.opts.Servers.Views(), in.Server)
	if err == nil {
		entry.Summary, entry.Detail["mcp_server"] = "Removed MCP server "+v.Name, v.Name
		if cfg, ok := s.opts.Servers.Config(v.ID); ok {
			entry.Detail["runs"] = truncate(mask(runs(cfg), secretValues(cfg)), 1000)
		}
		err = s.opts.Servers.Remove(v.ID)
	}
	if err != nil {
		entry.Summary = strings.Replace(entry.Summary, "Removed", "Didn't remove", 1)
		entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
		s.opts.Audit.Record(entry)
		return toolError("%s", sentence(err.Error())), nil, nil
	}
	entry.Outcome = audit.OutcomeOK
	s.opts.Audit.Record(entry)
	gone := "Its tools are gone from new chats."
	if n := len(v.Tools); n > 0 {
		gone = fmt.Sprintf("Its %s are gone from new chats (in this chat, they'd fail).", plural(n, "tool"))
	}
	return text("Removed “%s” from Pintu: it's stopped, and its settings and secrets are deleted. %s", v.Name, gone), nil, nil
}

// ---- helpers ----

// matchServer finds a server by name or id, loosely: "github", "Git Hub"
// and "github-2" all find "GitHub".
func matchServer(views []router.View, q string) (router.View, error) {
	key := normName(q)
	if strings.TrimSpace(q) == "" {
		return router.View{}, errors.New("say which server")
	}
	if len(views) == 0 {
		return router.View{}, errors.New("Pintu doesn't run any MCP servers")
	}
	var names []string
	var partial []router.View
	for _, v := range views {
		if normName(v.Name) == key || normName(v.ID) == key {
			return v, nil
		}
		if strings.Contains(normName(v.Name), key) || strings.Contains(normName(v.ID), key) {
			partial = append(partial, v)
		}
		names = append(names, v.Name)
	}
	if len(partial) == 1 {
		return partial[0], nil
	}
	if len(partial) > 1 {
		var ps []string
		for _, v := range partial {
			ps = append(ps, v.Name)
		}
		return router.View{}, fmt.Errorf("“%s” could be %s: which one?", q, strings.Join(ps, " or "))
	}
	return router.View{}, fmt.Errorf("Pintu has no MCP server called “%s”. It has: %s", q, strings.Join(names, ", "))
}

func normName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// secretValues are a server's env var and header values, to hide wherever
// its output is shown.
func secretValues(cfg router.Server) []string {
	var out []string
	for _, m := range []map[string]string{cfg.Env, cfg.Headers} {
		for _, v := range m {
			if len(v) >= 6 {
				out = append(out, v)
			}
		}
	}
	// Longest first, so a value inside another is still hidden whole.
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func mask(s string, secrets []string) string {
	for _, v := range secrets {
		s = strings.ReplaceAll(s, v, "•••")
	}
	return s
}

func outputLines(log []string, hide []string, n int) string {
	if len(log) > n {
		log = log[len(log)-n:]
	}
	var b strings.Builder
	for _, l := range log {
		b.WriteString("  " + truncate(mask(l, hide), 200) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// runs is what a server runs: its command line, or its URL.
func runs(cfg router.Server) string {
	if cfg.Transport == router.TransportHTTP {
		return cfg.URL
	}
	return commandLine(cfg.Command, cfg.Args)
}

// commandLine shows a command the way it would be typed, quoting words
// with spaces or shell characters (a leading ~/ stays as it is).
func commandLine(cmd string, args []string) string {
	words := append([]string{cmd}, args...)
	for i, w := range words {
		if w == "" || strings.ContainsAny(strings.TrimPrefix(w, "~/"), " \t\"'\\$`|&;<>()*?[]#~") {
			words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}

func toolSummary(ts []router.ToolView) string {
	var names []string
	for _, t := range ts {
		names = append(names, t.Name)
	}
	const show = 5
	s := plural(len(ts), "tool")
	if len(names) > show {
		return fmt.Sprintf("%s (%s and %d more)", s, strings.Join(names[:show], ", "), len(names)-show)
	}
	return fmt.Sprintf("%s (%s)", s, strings.Join(names, ", "))
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// sentence makes an error message a sentence: capitalized, with a full stop.
func sentence(s string) string {
	s = capitalize(strings.TrimSpace(s))
	if s != "" && !strings.ContainsAny(s[len(s)-1:], ".?!") {
		s += "."
	}
	return s
}

func lowerFirst(s string) string {
	if s == "" || (len(s) > 1 && s[1] >= 'A' && s[1] <= 'Z') {
		return s // an acronym, say
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func expandHome(p string) string {
	home, _ := os.UserHomeDir()
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
