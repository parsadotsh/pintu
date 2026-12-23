// Package router runs the owner's local MCP servers and offers their tools
// to Claude through Pintu, behind the same session approval as Pintu's own
// tools. Pintu is the MCP client of each server: a command it starts
// (stdio) or a server already listening on this computer (HTTP).
package router

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/store"
)

// Server is a configured MCP server.
type Server struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Transport string            `json:"transport"` // TransportStdio or TransportHTTP
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Cwd       string            `json:"cwd,omitempty"`
	Enabled   bool              `json:"enabled"`
	// DisabledTools are upstream tool names the owner turned off.
	DisabledTools []string `json:"disabled_tools,omitempty"`
	// KnownTools are the tool names the server last listed. They keep
	// every server's names reserved (so no tool is ever renamed under
	// Claude) even while a server or tool is off or not started yet.
	KnownTools []string  `json:"known_tools,omitempty"`
	Source     string    `json:"source,omitempty"` // where it was imported from
	AddedAt    time.Time `json:"added_at"`
}

// Transports.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// Statuses of a server.
const (
	StatusOff      = "off"      // turned off by the owner
	StatusStarting = "starting" // connecting and listing tools
	StatusReady    = "ready"    // connected, with tools
	StatusEmpty    = "empty"    // connected, but no tools
	StatusOffline  = "offline"  // an HTTP server that can't be reached
	StatusError    = "error"    // failed to start, or stopped
)

// Reserved names: Pintu's own tools always keep theirs.
var Reserved = []string{"unlock", "lock", "run_command", "read_file", "write_file", "screenshot",
	"mcp_servers", "add_mcp_server", "remove_mcp_server", "phone_link"}

const dbKind = "mcp_server"

// StartTimeout is how long a server gets to start and list its tools.
var StartTimeout = 15 * time.Second

// Options configures a Router.
type Options struct {
	DB       *store.DB
	Logger   *slog.Logger
	Version  string
	OnChange func() // the set of tools or a server's status changed
	Now      func() time.Time
}

// Router owns the configured servers and their connections.
type Router struct {
	opts Options

	mu        sync.Mutex
	conns     map[string]*conn
	changedAt time.Time // when the tools Claude sees last changed
	lastSig   string
	closed    bool
}

type conn struct {
	cfg     Server
	status  string
	detail  string
	tools   []*mcp.Tool // upstream tools, as listed
	cs      *mcp.ClientSession
	cmd     *exec.Cmd
	log     *ring
	gen     int // bumps on every (re)start, so stale goroutines step aside
	starter chan struct{}
}

// New returns a Router. Call Start to load and start the saved servers.
func New(opts Options) *Router {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Router{opts: opts, conns: map[string]*conn{}}
}

// Start loads the saved servers and starts the enabled ones in the
// background.
func (r *Router) Start() error {
	saved, err := store.List[Server](r.opts.DB, dbKind)
	if err != nil {
		return err
	}
	r.mu.Lock()
	for id, s := range saved {
		c := &conn{cfg: s, status: StatusOff, log: newRing()}
		r.conns[id] = c
		if s.Enabled {
			c.status = StatusStarting
			go r.start(c)
		}
	}
	r.mu.Unlock()
	r.changed()
	return nil
}

// Close stops every server.
func (r *Router) Close() {
	r.mu.Lock()
	r.closed = true
	conns := make([]*conn, 0, len(r.conns))
	for _, c := range r.conns {
		conns = append(conns, c)
	}
	r.mu.Unlock()
	for _, c := range conns {
		r.stop(c)
	}
}

// ---- configuration ----

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Slug makes an id from a name: "Paseo (local)" → "paseo-local".
func Slug(name string) string {
	s := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if s == "" {
		s = "server"
	}
	if len(s) > 32 {
		s = strings.TrimRight(s[:32], "-")
	}
	return s
}

// Validate checks a configuration and fills in defaults.
func Validate(s *Server) error {
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		return errors.New("give the server a name")
	}
	if len(s.Name) > 60 {
		return errors.New("the name is too long (60 characters at most)")
	}
	switch s.Transport {
	case TransportStdio:
		s.Command = strings.TrimSpace(s.Command)
		if s.Command == "" {
			return errors.New("enter the command that starts the server")
		}
		s.URL, s.Headers = "", nil
	case TransportHTTP:
		u, err := url.Parse(strings.TrimSpace(s.URL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("enter the server's URL, like http://localhost:3456/mcp")
		}
		if !isLocal(u.Hostname()) {
			return errors.New("only servers on this computer (localhost) can be added")
		}
		s.URL = u.String()
		s.Command, s.Args, s.Env, s.Cwd = "", nil, nil, ""
	default:
		return errors.New("choose how to connect: a command or a local URL")
	}
	for k := range s.Env {
		if !envKeyRe.MatchString(k) {
			return fmt.Errorf("%q isn't a valid environment variable name", k)
		}
	}
	return nil
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func isLocal(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1", "[::1]":
		return true
	}
	return strings.HasSuffix(strings.ToLower(host), ".localhost")
}

// Add saves a new server (enabled) and starts it.
func (r *Router) Add(s Server) (Server, error) {
	if err := Validate(&s); err != nil {
		return Server{}, err
	}
	r.mu.Lock()
	base := Slug(s.Name)
	s.ID = base
	for i := 2; r.conns[s.ID] != nil; i++ {
		s.ID = fmt.Sprintf("%s-%d", base, i)
	}
	s.Enabled = true
	s.AddedAt = r.opts.Now()
	if err := r.opts.DB.Put(dbKind, s.ID, s); err != nil {
		r.mu.Unlock()
		return Server{}, err
	}
	c := &conn{cfg: s, status: StatusStarting, log: newRing()}
	r.conns[s.ID] = c
	r.mu.Unlock()
	go r.start(c)
	r.changed()
	return s, nil
}

// Update replaces a server's settings (keeping its id, switches and
// history) and restarts it. In s.Env, a value of KeepValue keeps the saved
// value; the same for Headers.
func (r *Router) Update(id string, s Server) (Server, error) {
	r.mu.Lock()
	c := r.conns[id]
	if c == nil {
		r.mu.Unlock()
		return Server{}, ErrNoServer
	}
	old := c.cfg
	r.mu.Unlock()
	s.Env = keep(s.Env, old.Env)
	s.Headers = keep(s.Headers, old.Headers)
	if err := Validate(&s); err != nil {
		return Server{}, err
	}
	s.ID, s.AddedAt, s.Source, s.Enabled, s.DisabledTools = old.ID, old.AddedAt, old.Source, old.Enabled, old.DisabledTools
	if err := r.opts.DB.Put(dbKind, id, s); err != nil {
		return Server{}, err
	}
	r.stop(c)
	r.mu.Lock()
	c.cfg = s
	c.tools = nil
	if s.Enabled {
		c.status, c.detail = StatusStarting, ""
		go r.start(c)
	}
	r.mu.Unlock()
	r.changed()
	return s, nil
}

// KeepValue in an update keeps the saved value of an env var or header.
const KeepValue = "\x00keep"

func keep(next, prev map[string]string) map[string]string {
	if len(next) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range next {
		if v == KeepValue {
			v = prev[k]
		}
		out[k] = v
	}
	return out
}

// ErrNoServer is returned for an unknown server id.
var ErrNoServer = errors.New("that server isn't in Pintu any more")

// Remove stops and deletes a server.
func (r *Router) Remove(id string) error {
	r.mu.Lock()
	c := r.conns[id]
	delete(r.conns, id)
	r.mu.Unlock()
	if c == nil {
		return ErrNoServer
	}
	r.stop(c)
	err := r.opts.DB.Delete(dbKind, id)
	r.changed()
	return err
}

// SetEnabled turns a server on or off.
func (r *Router) SetEnabled(id string, on bool) error {
	r.mu.Lock()
	c := r.conns[id]
	if c == nil {
		r.mu.Unlock()
		return ErrNoServer
	}
	c.cfg.Enabled = on
	cfg := c.cfg
	r.mu.Unlock()
	if err := r.opts.DB.Put(dbKind, id, cfg); err != nil {
		return err
	}
	if on {
		r.Restart(id)
		return nil
	}
	r.stop(c)
	r.mu.Lock()
	c.status, c.detail = StatusOff, ""
	r.mu.Unlock()
	r.changed()
	return nil
}

// SetTool turns one upstream tool (or, with tool "", all of them) on or off.
func (r *Router) SetTool(id, tool string, on bool) error {
	r.mu.Lock()
	c := r.conns[id]
	if c == nil {
		r.mu.Unlock()
		return ErrNoServer
	}
	off := slices.Clone(c.cfg.DisabledTools)
	if tool == "" {
		off = nil
		if !on {
			for _, t := range c.tools {
				off = append(off, t.Name)
			}
		}
	} else {
		off = slices.DeleteFunc(off, func(n string) bool { return n == tool })
		if !on {
			off = append(off, tool)
		}
	}
	sort.Strings(off)
	c.cfg.DisabledTools = off
	cfg := c.cfg
	r.mu.Unlock()
	if err := r.opts.DB.Put(dbKind, id, cfg); err != nil {
		return err
	}
	r.changed()
	return nil
}

// Restart reconnects a server (and lists its tools again).
func (r *Router) Restart(id string) {
	r.mu.Lock()
	c := r.conns[id]
	r.mu.Unlock()
	if c == nil {
		return
	}
	r.stop(c)
	r.mu.Lock()
	c.status, c.detail = StatusStarting, ""
	r.mu.Unlock()
	r.changed()
	go r.start(c)
}

// Config returns a server's saved configuration, secrets included (for
// the owner, after Touch ID).
func (r *Router) Config(id string) (Server, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[id]
	if c == nil {
		return Server{}, false
	}
	return c.cfg, true
}

// Configs returns every saved configuration.
func (r *Router) Configs() []Server {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Server, 0, len(r.conns))
	for _, c := range r.conns {
		out = append(out, c.cfg)
	}
	return out
}

// Log returns the server's recent stderr (stdio servers) and Pintu's notes
// about it.
func (r *Router) Log(id string) []string {
	r.mu.Lock()
	c := r.conns[id]
	r.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.log.lines()
}

// ---- connections ----

func (r *Router) start(c *conn) {
	r.mu.Lock()
	if r.closed || !c.cfg.Enabled {
		r.mu.Unlock()
		return
	}
	if c.starter != nil { // already starting: wait for that attempt
		ch := c.starter
		r.mu.Unlock()
		<-ch
		return
	}
	c.gen++
	gen := c.gen
	ch := make(chan struct{})
	c.starter = ch
	c.status, c.detail = StatusStarting, ""
	cfg := c.cfg
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		c.starter = nil
		r.mu.Unlock()
		close(ch)
		r.changed()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), StartTimeout)
	defer cancel()
	c.log.note("Starting " + describe(cfg))
	cs, cmd, tools, err := r.connect(ctx, cfg, c.log)

	r.mu.Lock()
	defer r.mu.Unlock()
	if gen != c.gen || r.closed {
		// Stopped or restarted meanwhile.
		if cs != nil {
			go cs.Close()
		}
		return
	}
	if err != nil {
		// The last known tools stay listed (names don't move); a call will
		// try again.
		c.status, c.detail = failure(cfg, err)
		c.log.note(c.detail)
		r.opts.Logger.Info("MCP server didn't start", "server", cfg.Name, "err", err)
		return
	}
	c.cs, c.cmd, c.tools = cs, cmd, tools
	c.status = StatusReady
	if names := toolNames(tools); !slices.Equal(names, c.cfg.KnownTools) {
		c.cfg.KnownTools = names
		if err := r.opts.DB.Put(dbKind, c.cfg.ID, c.cfg); err != nil {
			r.opts.Logger.Warn("saving MCP server tools", "server", c.cfg.Name, "err", err)
		}
	}
	if len(tools) == 0 {
		c.status = StatusEmpty
	}
	c.log.note(fmt.Sprintf("Connected: %d tools", len(tools)))
	go r.watch(c, gen, cs)
}

// watch notices a server that stops by itself.
func (r *Router) watch(c *conn, gen int, cs *mcp.ClientSession) {
	err := cs.Wait()
	r.mu.Lock()
	if gen != c.gen || c.cs != cs {
		r.mu.Unlock()
		return
	}
	c.cs, c.cmd = nil, nil
	if c.cfg.Transport == TransportHTTP {
		c.status, c.detail = StatusOffline, "the connection closed"
	} else {
		c.status, c.detail = StatusError, exitDetail(err, c.log)
	}
	c.log.note("Stopped: " + c.detail)
	r.mu.Unlock()
	r.changed()
}

func (r *Router) stop(c *conn) {
	r.mu.Lock()
	c.gen++
	cs, cmd := c.cs, c.cmd
	c.cs, c.cmd = nil, nil
	r.mu.Unlock()
	if cs != nil {
		cs.Close()
	}
	if cmd != nil {
		killGroup(cmd)
	}
}

func (r *Router) connect(ctx context.Context, cfg Server, log *ring) (*mcp.ClientSession, *exec.Cmd, []*mcp.Tool, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "pintu", Title: "Pintu", Version: r.opts.Version}, nil)
	var t mcp.Transport
	var cmd *exec.Cmd
	switch cfg.Transport {
	case TransportStdio:
		var err error
		if cmd, err = Command(cfg); err != nil {
			return nil, nil, nil, err
		}
		cmd.Stderr = log
		t = &mcp.CommandTransport{Command: cmd, TerminateDuration: 2 * time.Second}
	case TransportHTTP:
		t = &mcp.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: httpClient(cfg.Headers), DisableStandaloneSSE: true, MaxRetries: -1}
	default:
		return nil, nil, nil, fmt.Errorf("unknown transport %q", cfg.Transport)
	}
	cs, err := client.Connect(ctx, t, nil)
	if err != nil && cfg.Transport == TransportHTTP && strings.Contains(cfg.URL, "sse") {
		// An older server with the SSE transport.
		cs, err = client.Connect(ctx, &mcp.SSEClientTransport{Endpoint: cfg.URL, HTTPClient: httpClient(cfg.Headers)}, nil)
	}
	if err != nil {
		if cmd != nil {
			killGroup(cmd)
		}
		return nil, nil, nil, err
	}
	var tools []*mcp.Tool
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			cs.Close()
			if cmd != nil {
				killGroup(cmd)
			}
			return nil, nil, nil, fmt.Errorf("listing tools: %w", err)
		}
		tools = append(tools, tool)
	}
	return cs, cmd, tools, nil
}

// Test starts a configuration, lists its tools and stops it again.
func (r *Router) Test(ctx context.Context, s Server) ([]*mcp.Tool, []string, error) {
	if err := Validate(&s); err != nil {
		return nil, nil, err
	}
	log := newRing()
	ctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	cs, cmd, tools, err := r.connect(ctx, s, log)
	if err != nil {
		_, detail := failure(s, err)
		return nil, log.lines(), errors.New(detail)
	}
	cs.Close()
	if cmd != nil {
		killGroup(cmd)
	}
	return tools, log.lines(), nil
}

// failure turns a start error into a status and a sentence for the owner.
func failure(cfg Server, err error) (string, string) {
	var nf *NotFoundError
	switch {
	case errors.As(err, &nf):
		return StatusError, fmt.Sprintf("Couldn't find “%s”. Check that it's installed and in your shell PATH.", nf.Name)
	case errors.Is(err, context.DeadlineExceeded):
		return StatusError, fmt.Sprintf("Timed out after %d seconds waiting for the server to respond.", int(StartTimeout.Seconds()))
	case cfg.Transport == TransportHTTP:
		return StatusOffline, fmt.Sprintf("Can't reach %s. Make sure the server is running, then click Retry.", cfg.URL)
	}
	return StatusError, fmt.Sprintf("Couldn't start this server (%s).", shortErr(err))
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i > 0 && len(s) > 120 {
		s = s[i+2:]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func exitDetail(err error, log *ring) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.String()
	}
	if last := log.last(); last != "" {
		return truncate(last, 120)
	}
	return "it exited"
}

func describe(s Server) string {
	if s.Transport == TransportHTTP {
		return s.URL
	}
	return strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
}

// ---- what Claude sees ----

// Exposed is a routed tool as Claude sees it.
type Exposed struct {
	Name     string    // the name Claude calls
	Upstream string    // the tool's own name
	ServerID string    //
	Server   string    // the server's name
	Tool     *mcp.Tool // the definition offered to Claude (no session_token yet)
}

// Exposed returns the enabled tools of the enabled servers, named so that
// nothing clashes: a tool keeps its own name unless an earlier server (or
// Pintu) has it, and then gets "<server>__" in front. A server that has
// stopped keeps its tools (and so every name stays put): calling one starts
// it again.
func (r *Router) Exposed() []Exposed {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.exposedLocked()
}

func (r *Router) exposedLocked() []Exposed {
	out, _ := r.namesLocked()
	return out
}

// namesLocked gives out names over every known tool of every server, in
// the order the servers were added, whether or not a tool is on right now:
// switching something off never renames anything else. It returns the
// tools Claude can use, and who holds each plain name.
func (r *Router) namesLocked() ([]Exposed, map[string]string) {
	taken := map[string]bool{}
	owner := map[string]string{}
	for _, n := range Reserved {
		taken[n] = true
		owner[n] = "Pintu"
	}
	var out []Exposed
	for _, c := range r.ordered() {
		known := toolNames(c.tools)
		for _, n := range c.cfg.KnownTools {
			if !slices.Contains(known, n) {
				known = append(known, n)
			}
		}
		live := map[string]*mcp.Tool{}
		for _, t := range c.tools {
			live[t.Name] = t
		}
		for _, upstream := range known {
			name := toolName(upstream)
			if taken[name] {
				name = toolName(strings.ReplaceAll(c.cfg.ID, "-", "_") + "__" + upstream)
			} else {
				owner[name] = c.cfg.Name
			}
			for i := 2; taken[name]; i++ {
				name = toolName(fmt.Sprintf("%s_%d", name, i))
			}
			taken[name] = true
			t := live[upstream]
			if t == nil || !c.cfg.Enabled || slices.Contains(c.cfg.DisabledTools, upstream) {
				continue
			}
			out = append(out, Exposed{Name: name, Upstream: upstream, ServerID: c.cfg.ID, Server: c.cfg.Name, Tool: t})
		}
	}
	return out, owner
}

func toolNames(ts []*mcp.Tool) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

var badToolChars = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

func toolName(s string) string {
	s = badToolChars.ReplaceAllString(s, "_")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

func (r *Router) ordered() []*conn {
	cs := make([]*conn, 0, len(r.conns))
	for _, c := range r.conns {
		cs = append(cs, c)
	}
	sort.Slice(cs, func(i, j int) bool {
		if !cs[i].cfg.AddedAt.Equal(cs[j].cfg.AddedAt) {
			return cs[i].cfg.AddedAt.Before(cs[j].cfg.AddedAt)
		}
		return cs[i].cfg.ID < cs[j].cfg.ID
	})
	return cs
}

// ChangedAt is when the set of tools Claude sees last changed.
func (r *Router) ChangedAt() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changedAt
}

// changed records a change in what Claude sees and tells the app.
func (r *Router) changed() {
	r.mu.Lock()
	h := sha256.New()
	for _, e := range r.exposedLocked() {
		b, _ := json.Marshal(e.Tool)
		fmt.Fprintf(h, "%s\x00%s\x00%s\n", e.Name, e.Server, b)
	}
	sig := hex.EncodeToString(h.Sum(nil))
	if sig != r.lastSig {
		if r.lastSig != "" || len(r.exposedLocked()) > 0 {
			r.changedAt = r.opts.Now()
		}
		r.lastSig = sig
	}
	r.mu.Unlock()
	if r.opts.OnChange != nil {
		r.opts.OnChange()
	}
}

// ErrServerDown is returned when a server can't be reached for a call.
type ErrServerDown struct {
	Server, Detail, URL string
	HTTP                bool
}

func (e *ErrServerDown) Error() string { return e.Server + ": " + e.Detail }

// Call calls a routed tool by the name Claude used. A server that has
// stopped gets one restart first.
func (r *Router) Call(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, Exposed, error) {
	var ex Exposed
	found := false
	for _, e := range r.Exposed() {
		if e.Name == name {
			ex, found = e, true
			break
		}
	}
	if !found {
		return nil, ex, fmt.Errorf("the tool %s isn't available any more", name)
	}
	r.mu.Lock()
	c := r.conns[ex.ServerID]
	cs := c.cs
	r.mu.Unlock()
	if cs == nil {
		r.start(c)
		r.mu.Lock()
		cs = c.cs
		status, detail := c.status, c.detail
		r.mu.Unlock()
		if cs == nil {
			return nil, ex, &ErrServerDown{Server: ex.Server, Detail: detail, URL: c.cfg.URL, HTTP: status == StatusOffline}
		}
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ex.Upstream, Arguments: args})
	return res, ex, err
}

// ---- views for the UI ----

// View is a server as the Tools page shows it. Secrets are left out: env
// vars and headers are listed by name.
type View struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Transport  string     `json:"transport"`
	Command    string     `json:"command,omitempty"`
	Args       []string   `json:"args,omitempty"`
	URL        string     `json:"url,omitempty"`
	Cwd        string     `json:"cwd,omitempty"`
	EnvKeys    []string   `json:"env_keys,omitempty"`
	HeaderKeys []string   `json:"header_keys,omitempty"`
	Enabled    bool       `json:"enabled"`
	Status     string     `json:"status"`
	Detail     string     `json:"detail,omitempty"`
	Tools      []ToolView `json:"tools"`
	Source     string     `json:"source,omitempty"`
	AddedAt    time.Time  `json:"added_at"`
}

// ToolView is one tool of a server.
type ToolView struct {
	Name        string `json:"name"`
	Exposed     string `json:"exposed,omitempty"` // when Claude sees another name
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only,omitempty"`
	Destructive bool   `json:"destructive,omitempty"`
	Enabled     bool   `json:"enabled"`
	ClashWith   string `json:"clash_with,omitempty"` // the server (or "Pintu") that has the name
}

// View returns one server as the Tools page shows it.
func (r *Router) View(id string) (View, bool) {
	for _, v := range r.Views() {
		if v.ID == id {
			return v, true
		}
	}
	return View{}, false
}

// Views returns every server, oldest first.
func (r *Router) Views() []View {
	r.mu.Lock()
	defer r.mu.Unlock()
	exposed := map[string]Exposed{}
	list, owner := r.namesLocked()
	for _, e := range list {
		exposed[e.ServerID+"\x00"+e.Upstream] = e
	}
	out := []View{}
	for _, c := range r.ordered() {
		v := View{ID: c.cfg.ID, Name: c.cfg.Name, Transport: c.cfg.Transport, Command: c.cfg.Command, Args: c.cfg.Args,
			URL: c.cfg.URL, Cwd: c.cfg.Cwd, Enabled: c.cfg.Enabled, Status: c.status, Detail: c.detail,
			Source: c.cfg.Source, AddedAt: c.cfg.AddedAt, Tools: []ToolView{}}
		for k := range c.cfg.Env {
			v.EnvKeys = append(v.EnvKeys, k)
		}
		for k := range c.cfg.Headers {
			v.HeaderKeys = append(v.HeaderKeys, k)
		}
		sort.Strings(v.EnvKeys)
		sort.Strings(v.HeaderKeys)
		for _, t := range c.tools {
			tv := ToolView{Name: t.Name, Title: Title(t), Description: firstLine(t.Description),
				Enabled: !slices.Contains(c.cfg.DisabledTools, t.Name)}
			if a := t.Annotations; a != nil {
				tv.ReadOnly = a.ReadOnlyHint
				tv.Destructive = !a.ReadOnlyHint && a.DestructiveHint != nil && *a.DestructiveHint
			}
			if e, ok := exposed[c.cfg.ID+"\x00"+t.Name]; ok && e.Name != t.Name {
				tv.Exposed = e.Name
				tv.ClashWith = owner[t.Name]
			}
			v.Tools = append(v.Tools, tv)
		}
		out = append(out, v)
	}
	return out
}

// Title is a tool's human name: its own title, or its name made readable
// ("post_message" → "Post message").
func Title(t *mcp.Tool) string {
	if t.Title != "" {
		return t.Title
	}
	if t.Annotations != nil && t.Annotations.Title != "" {
		return t.Annotations.Title
	}
	s := strings.NewReplacer("_", " ", "-", " ").Replace(t.Name)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return t.Name
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n"); i > 0 {
		s = s[:i]
	}
	return truncate(s, 200)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

// Names returns the names of the servers whose tools Claude can use now.
func (r *Router) Names() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range r.Exposed() {
		if !seen[e.ServerID] {
			seen[e.ServerID] = true
			out = append(out, e.Server)
		}
	}
	return out
}
