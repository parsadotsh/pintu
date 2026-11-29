package localui

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/router"
)

// The Tools page: the owner's MCP servers, whose tools Claude can use in an
// approved session.

// serverIn is a server as the page sends it. The command is one line
// ("npx -y @scope/server"); env and header values of null keep the saved
// value.
type serverIn struct {
	Name        string             `json:"name"`
	Transport   string             `json:"transport"`
	CommandLine string             `json:"command_line"`
	URL         string             `json:"url"`
	Headers     map[string]*string `json:"headers"`
	Env         map[string]*string `json:"env"`
	Cwd         string             `json:"cwd"`
}

func (in serverIn) server() (router.Server, error) {
	s := router.Server{Name: in.Name, Transport: in.Transport, URL: in.URL, Cwd: strings.TrimSpace(in.Cwd)}
	if in.Transport == router.TransportStdio {
		words, err := router.ShellWords(in.CommandLine)
		if err != nil {
			return s, err
		}
		if len(words) > 0 {
			s.Command, s.Args = words[0], words[1:]
		}
	}
	vals := func(m map[string]*string) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			if v == nil {
				out[k] = router.KeepValue
			} else {
				out[k] = *v
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	s.Env, s.Headers = vals(in.Env), vals(in.Headers)
	return s, nil
}

// toolView is an upstream tool as the page shows it after a test.
type toolView struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only,omitempty"`
}

func toolViews(ts []*mcp.Tool) []toolView {
	out := make([]toolView, 0, len(ts))
	for _, t := range ts {
		d := strings.TrimSpace(t.Description)
		if i := strings.IndexByte(d, '\n'); i > 0 {
			d = d[:i]
		}
		out = append(out, toolView{Name: t.Name, Title: router.Title(t), Description: d, ReadOnly: t.Annotations != nil && t.Annotations.ReadOnlyHint})
	}
	return out
}

func (s *Server) toolServers() []string {
	if s.d.Router == nil {
		return nil
	}
	return s.d.Router.Names()
}

func (s *Server) apiTools(w http.ResponseWriter, r *http.Request, route string) {
	rt := s.d.Router
	if rt == nil {
		http.NotFound(w, r)
		return
	}
	post := r.Method == http.MethodPost
	read := func(v any) bool {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
			writeError(w, http.StatusBadRequest, "Sesame couldn't read that request.")
			return false
		}
		return true
	}
	record := func(summary string) {
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Sesame", Summary: summary})
	}
	id, action, _ := strings.Cut(strings.TrimPrefix(route, "servers/"), "/")

	switch {
	case route == "" && !post:
		var listed time.Time
		if s.d.ToolsListedAt != nil {
			listed = s.d.ToolsListedAt()
		}
		connected := len(s.d.OAuth.Grants()) > 0 || !s.d.ConnectorLastSeen().IsZero()
		changed := rt.ChangedAt()
		writeJSON(w, map[string]any{
			"servers": rt.Views(), "changed_at": nonZero(changed), "listed_at": nonZero(listed),
			"stale": connected && !changed.IsZero() && listed.Before(changed),
		})

	case route == "discover" && !post:
		found := router.Discover(router.Sources(), rt.Configs())
		if found == nil {
			found = []router.Found{}
		}
		// Secrets stay here: the page only needs the names.
		for i := range found {
			for k := range found[i].Server.Env {
				found[i].Server.Env[k] = ""
			}
			for k := range found[i].Server.Headers {
				found[i].Server.Headers[k] = ""
			}
		}
		writeJSON(w, map[string]any{"found": found})

	case route == "parse" && post:
		var body struct {
			Text string `json:"text"`
		}
		if !read(&body) {
			return
		}
		p, err := router.Parse(body.Text)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, p)

	case (route == "add" || action == "update") && post:
		var body struct {
			Server serverIn `json:"server"`
			Force  bool     `json:"force"` // save even though the test failed
		}
		if !read(&body) {
			return
		}
		cfg, err := body.Server.server()
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		test := cfg
		if action == "update" {
			old, ok := rt.Config(id)
			if !ok {
				writeError(w, http.StatusNotFound, capitalize(router.ErrNoServer.Error())+".")
				return
			}
			test.Env = keepVals(cfg.Env, old.Env)
			test.Headers = keepVals(cfg.Headers, old.Headers)
		}
		if err := router.Validate(&test); err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		tools, log, terr := rt.Test(r.Context(), test)
		if terr != nil && !body.Force {
			writeJSON(w, map[string]any{"ok": false, "error": terr.Error(), "log": tail(log, 12)})
			return
		}
		var saved router.Server
		if action == "update" {
			saved, err = rt.Update(id, cfg)
		} else {
			saved, err = rt.Add(cfg)
		}
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		if action == "update" {
			record("MCP server changed: " + saved.Name)
		} else {
			record("MCP server added: " + saved.Name)
		}
		writeJSON(w, map[string]any{"ok": true, "id": saved.ID, "name": saved.Name, "tools": len(tools)})

	case route == "import" && post:
		var body struct {
			Items []struct {
				Source string `json:"source"`
				Key    string `json:"key"`
			} `json:"items"`
		}
		if !read(&body) {
			return
		}
		found := router.Discover(router.Sources(), rt.Configs())
		var names []string
		for _, it := range body.Items {
			for _, f := range found {
				if f.Source != it.Source || f.Key != it.Key || f.Already || f.Unsupported != "" {
					continue
				}
				if saved, err := rt.Add(f.Server); err == nil {
					names = append(names, saved.Name)
				}
			}
		}
		if len(names) > 0 {
			record("MCP servers imported: " + strings.Join(names, ", "))
		}
		writeJSON(w, map[string]any{"imported": len(names), "names": names})

	case action == "enable" && post:
		var body struct {
			On bool `json:"on"`
		}
		if !read(&body) {
			return
		}
		s.toolsResult(w, rt.SetEnabled(id, body.On))

	case action == "tool" && post:
		var body struct {
			Tool string `json:"tool"`
			On   bool   `json:"on"`
		}
		if !read(&body) {
			return
		}
		s.toolsResult(w, rt.SetTool(id, body.Tool, body.On))

	case action == "restart" && post:
		rt.Restart(id)
		writeJSON(w, map[string]bool{"ok": true})

	case action == "remove" && post:
		cfg, _ := rt.Config(id)
		if err := rt.Remove(id); err != nil {
			s.toolsResult(w, err)
			return
		}
		record("MCP server removed: " + cfg.Name)
		writeJSON(w, map[string]bool{"ok": true})

	case action == "log" && !post:
		lines := rt.Log(id)
		if lines == nil {
			lines = []string{}
		}
		writeJSON(w, map[string]any{"lines": lines})

	case action == "secrets" && post:
		cfg, ok := rt.Config(id)
		if !ok {
			writeError(w, http.StatusNotFound, capitalize(router.ErrNoServer.Error())+".")
			return
		}
		if !s.owner(w, r, "show a saved secret for "+cfg.Name, false) {
			return
		}
		writeJSON(w, map[string]any{"env": nonNil(cfg.Env), "headers": nonNil(cfg.Headers)})

	default:
		http.NotFound(w, r)
	}
}

func (s *Server) toolsResult(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		writeJSON(w, map[string]bool{"ok": true})
	case errors.Is(err, router.ErrNoServer):
		writeError(w, http.StatusNotFound, capitalize(err.Error())+".")
	default:
		writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
	}
}

func keepVals(next, prev map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range next {
		if v == router.KeepValue {
			v = prev[k]
		}
		out[k] = v
	}
	return out
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func tail(lines []string, n int) []string {
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if lines == nil {
		return []string{}
	}
	return lines
}
