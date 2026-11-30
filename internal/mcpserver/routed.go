package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/router"
)

// Router is the owner's MCP servers (package router), whose tools Pintu
// offers to Claude behind the same session approval.
type Router interface {
	Exposed() []router.Exposed
	Call(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, router.Exposed, error)
}

// routed tracks the routed tools registered on the MCP server.
type routed struct {
	mu    sync.Mutex
	names map[string]string // exposed name → signature
}

// SyncRouted brings the MCP server's tool list in line with the router.
// Call it whenever the router changes.
func (s *Server) SyncRouted() {
	if s.opts.Router == nil {
		return
	}
	s.routed.mu.Lock()
	defer s.routed.mu.Unlock()
	if s.routed.names == nil {
		s.routed.names = map[string]string{}
	}
	next := map[string]string{}
	for _, e := range s.opts.Router.Exposed() {
		t := routedTool(e)
		b, _ := json.Marshal(t)
		sig := string(b)
		next[e.Name] = sig
		if s.routed.names[e.Name] == sig {
			continue
		}
		s.mcp.AddTool(t, s.routedHandler(e.Name))
	}
	var gone []string
	for name := range s.routed.names {
		if _, ok := next[name]; !ok {
			gone = append(gone, name)
		}
	}
	if len(gone) > 0 {
		s.mcp.RemoveTools(gone...)
	}
	s.routed.names = next
}

// routedTool is the definition Claude sees: the server's own tool, titled
// "<Server>: <Tool>", with its own schema plus a required pintu_chat (the
// chat's ID, for the activity log; stripped before the call is forwarded).
func routedTool(e router.Exposed) *mcp.Tool {
	up := e.Tool
	title := e.Server + ": " + router.Title(up)
	schema := map[string]any{}
	if b, err := json.Marshal(up.InputSchema); err == nil {
		json.Unmarshal(b, &schema)
	}
	if schema == nil || schema["type"] != "object" {
		schema = map[string]any{"type": "object"}
	}
	props, _ := schema["properties"].(map[string]any)
	props = maps.Clone(props)
	if props == nil {
		props = map[string]any{}
	}
	props["pintu_chat"] = map[string]any{"type": "string", "description": "This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."}
	schema["properties"] = props
	var req []any
	if r, ok := schema["required"].([]any); ok {
		req = append(req, r...)
	}
	schema["required"] = append(req, "pintu_chat")

	desc := strings.TrimSpace(up.Description)
	if desc != "" {
		desc += "\n\n"
	}
	desc += fmt.Sprintf("From %s, on the user's computer, through Pintu (it must be unlocked).", e.Server)

	ann := &mcp.ToolAnnotations{Title: title}
	if up.Annotations != nil {
		a := *up.Annotations
		a.Title = title
		ann = &a
	}
	// The server's own icons for its tools, if it has any.
	return &mcp.Tool{Name: e.Name, Title: title, Description: desc, InputSchema: schema, Annotations: ann, Icons: up.Icons}
}

func (s *Server) routedHandler(name string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		if raw := req.Params.Arguments; len(raw) > 0 {
			if err := json.Unmarshal(raw, &args); err != nil {
				return toolError("The arguments aren't a JSON object."), nil
			}
		}
		chatID, _ := args["pintu_chat"].(string)
		delete(args, "pintu_chat")
		cl, deny := s.authorize(req, name, "Used", name, chatID)
		if deny != nil {
			return deny, nil
		}
		start := s.opts.Now()
		res, ex, err := s.opts.Router.Call(ctx, name, args)
		dur := s.opts.Now().Sub(start)

		entry := audit.Entry{
			Event: audit.EventToolCall, Tool: name, SessionID: cl.sess.ID, Source: source(req),
			DurationMS: dur.Milliseconds(), Outcome: audit.OutcomeOK,
			Summary: fmt.Sprintf("%s: %s", ex.Server, ex.Upstream),
			Detail:  map[string]any{"server": ex.Server, "tool": ex.Upstream, "title": titleOf(ex), "args": argsSummary(args), "chat": cl.chat},
		}
		var down *router.ErrServerDown
		switch {
		case errors.As(err, &down):
			entry.Outcome = audit.OutcomeError
			entry.Detail["error"] = down.Detail
			s.opts.Audit.Record(entry)
			if down.HTTP {
				return toolError("Can't reach the %s MCP server at %s. Ask the user to make sure it's running, or to check Tools → %s in Pintu.", down.Server, down.URL, down.Server), nil
			}
			return toolError("The %s MCP server isn't running (%s). Ask the user to check Tools → %s in Pintu. Do not retry automatically.", down.Server, strings.TrimSuffix(down.Detail, "."), down.Server), nil
		case err != nil:
			entry.Outcome = audit.OutcomeError
			entry.Detail["error"] = err.Error()
			s.opts.Audit.Record(entry)
			return toolError("%s failed: %s", ex.Server, err.Error()), nil
		}
		if res.IsError {
			entry.Outcome = audit.OutcomeError
			entry.Detail["error"] = resultText(res, 200)
		}
		s.opts.Audit.Record(entry)
		return res, nil
	}
}

func titleOf(e router.Exposed) string {
	if e.Tool == nil {
		return e.Upstream
	}
	return router.Title(e.Tool)
}

// argsSummary is a short, readable form of the arguments for the activity
// log: `channel="pintu" text="Deploying now…"`.
func argsSummary(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sortStrings(keys)
	var parts []string
	for _, k := range keys {
		b, _ := json.Marshal(args[k])
		parts = append(parts, k+"="+truncate(string(b), 80))
	}
	return truncate(strings.Join(parts, " "), 300)
}

func resultText(r *mcp.CallToolResult, n int) string {
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			return truncate(t.Text, n)
		}
	}
	return ""
}

// tools/list: remember when Claude last asked, so Pintu can tell the owner
// whether Claude has seen the latest tools.
func (s *Server) watchToolsList() {
	s.mcp.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				s.toolsListed.Store(s.opts.Now().UnixNano())
			}
			return next(ctx, method, req)
		}
	})
}

// ToolsListedAt is when Claude last fetched the tool list.
func (s *Server) ToolsListedAt() time.Time {
	if n := s.toolsListed.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}
