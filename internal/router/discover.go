package router

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"
)

// Found is a server configured in another app on this computer.
type Found struct {
	Source  string `json:"source"` // "Claude Desktop", "Claude Code", "Cursor"
	Key     string `json:"key"`    // its name in that app's config
	Server  Server `json:"server"`
	Already bool   `json:"already"` // Sesame has the same server
	// Unsupported says why it can't be imported ("" if it can).
	Unsupported string `json:"unsupported,omitempty"`
}

// Source is a config file another app keeps its MCP servers in.
type Source struct {
	Name string
	Path string
}

// Home is the folder other apps' configs are looked for in (tests change
// it).
var Home = func() string { h, _ := os.UserHomeDir(); return h }

// Sources lists where other apps keep their MCP servers on this OS.
func Sources() []Source {
	home := Home()
	var desktop string
	switch runtime.GOOS {
	case "darwin":
		desktop = filepath.Join(home, "Library", "Application Support", "Claude", "claude_desktop_config.json")
	case "windows":
		desktop = filepath.Join(os.Getenv("APPDATA"), "Claude", "claude_desktop_config.json")
	default:
		desktop = filepath.Join(home, ".config", "Claude", "claude_desktop_config.json")
	}
	return []Source{
		{"Claude Desktop", desktop},
		{"Claude Code", filepath.Join(home, ".claude.json")},
		{"Cursor", filepath.Join(home, ".cursor", "mcp.json")},
	}
}

// Discover reads the other apps' configs (read only) and lists their
// servers, marking those Sesame already has.
func Discover(sources []Source, have []Server) []Found {
	var out []Found
	for _, src := range sources {
		b, err := os.ReadFile(src.Path)
		if err != nil || len(b) > 32<<20 {
			continue
		}
		var cfg struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(b, &cfg) != nil {
			continue
		}
		keys := make([]string, 0, len(cfg.MCPServers))
		for k := range cfg.MCPServers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s, why := fromEntry(k, cfg.MCPServers[k])
			s.Source = src.Name
			f := Found{Source: src.Name, Key: k, Server: s, Unsupported: why}
			for _, h := range have {
				if same(h, s) {
					f.Already = true
				}
			}
			out = append(out, f)
		}
	}
	return out
}

// same reports whether two configs start the same server.
func same(a, b Server) bool {
	if a.Transport != b.Transport {
		return false
	}
	if a.Transport == TransportHTTP {
		return strings.TrimRight(a.URL, "/") == strings.TrimRight(b.URL, "/")
	}
	return a.Command == b.Command && strings.Join(a.Args, "\x00") == strings.Join(b.Args, "\x00")
}

// entry is one server in an mcpServers block (Claude Desktop, Claude Code,
// Cursor and most READMEs use the same shape).
type entry struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Cwd     string            `json:"cwd"`
}

func fromEntry(name string, raw json.RawMessage) (Server, string) {
	var e entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return Server{Name: prettyName(name)}, "Sesame can't read this entry."
	}
	s := Server{Name: prettyName(name), Command: e.Command, Args: e.Args, Env: e.Env, Cwd: e.Cwd, URL: e.URL, Headers: e.Headers}
	switch {
	case e.Command != "":
		s.Transport = TransportStdio
		s.URL, s.Headers = "", nil
	case e.URL != "":
		s.Transport = TransportHTTP
		if u, err := url.Parse(e.URL); err != nil || !isLocal(u.Hostname()) {
			return s, "A remote server: add it in Claude as its own connector."
		}
	default:
		return s, "Sesame can't read this entry."
	}
	return s, ""
}

// prettyName turns a config key into a display name: "discord-mcp" →
// "Discord", "paseo" → "Paseo".
func prettyName(key string) string {
	k := strings.TrimSpace(key)
	for _, suffix := range []string{"-mcp-server", "_mcp_server", "-mcp", "_mcp", "-server", "_server", " mcp"} {
		if strings.HasSuffix(strings.ToLower(k), suffix) && len(k) > len(suffix) {
			k = k[:len(k)-len(suffix)]
		}
	}
	for _, prefix := range []string{"mcp-server-", "mcp_server_", "mcp-", "mcp_"} {
		if strings.HasPrefix(strings.ToLower(k), prefix) && len(k) > len(prefix) {
			k = k[len(prefix):]
		}
	}
	words := strings.FieldsFunc(k, func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
	for i, w := range words {
		if w == strings.ToLower(w) {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	if len(words) == 0 {
		return key
	}
	return strings.Join(words, " ")
}

// Parsed is what a paste turned out to be.
type Parsed struct {
	Kind   string `json:"kind"` // "config", "command" or "URL"
	Server Server `json:"server"`
}

// Parse understands a pasted mcpServers JSON block (or one entry), a shell
// command ("npx -y @scope/server", with env assignments in front), or a
// local URL.
func Parse(text string) (Parsed, error) {
	t := strings.TrimSpace(text)
	if t == "" {
		return Parsed{}, errors.New("paste something first")
	}
	if strings.HasPrefix(t, "{") || strings.HasPrefix(t, `"`) {
		return parseJSON(t)
	}
	if u, err := url.Parse(t); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && !strings.ContainsAny(t, " \t") {
		name := u.Hostname()
		if isLocal(name) {
			name = "Local server"
			if u.Port() != "" {
				name += " " + u.Port()
			}
		}
		return Parsed{Kind: "URL", Server: Server{Name: name, Transport: TransportHTTP, URL: t}}, nil
	}
	words, err := ShellWords(t)
	if err != nil {
		return Parsed{}, err
	}
	env := map[string]string{}
	for len(words) > 0 {
		k, v, ok := strings.Cut(words[0], "=")
		if !ok || !envKeyRe.MatchString(k) {
			break
		}
		env[k] = v
		words = words[1:]
	}
	if len(words) == 0 {
		return Parsed{}, errors.New("that doesn't look like a command, a config or a URL")
	}
	s := Server{Name: guessName(words), Transport: TransportStdio, Command: words[0], Args: words[1:]}
	if len(env) > 0 {
		s.Env = env
	}
	return Parsed{Kind: "command", Server: s}, nil
}

func parseJSON(t string) (Parsed, error) {
	// A bare `"name": {…}` pair, as copied out of a bigger block.
	if strings.HasPrefix(t, `"`) {
		t = "{" + strings.TrimSuffix(t, ",") + "}"
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(t), &top); err != nil {
		return Parsed{}, errors.New("that JSON couldn't be read; check it's complete")
	}
	if raw, ok := top["mcpServers"]; ok {
		if err := json.Unmarshal(raw, &top); err != nil {
			return Parsed{}, errors.New("that JSON couldn't be read; check it's complete")
		}
	}
	// One entry by itself: {"command": …}.
	if _, ok := top["command"]; ok {
		s, why := fromEntry("server", json.RawMessage(t))
		if why != "" {
			return Parsed{}, errors.New(why)
		}
		s.Name = guessName(append([]string{s.Command}, s.Args...))
		return Parsed{Kind: "config", Server: s}, nil
	}
	if _, ok := top["url"]; ok {
		s, why := fromEntry("server", json.RawMessage(t))
		if why != "" {
			return Parsed{}, errors.New(why)
		}
		return Parsed{Kind: "config", Server: s}, nil
	}
	if len(top) == 0 {
		return Parsed{}, errors.New("there's no server in that JSON")
	}
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	s, why := fromEntry(keys[0], top[keys[0]])
	if why != "" {
		return Parsed{}, errors.New(why)
	}
	return Parsed{Kind: "config", Server: s}, nil
}

// guessName names a server from its command: "npx -y @modelcontextprotocol/
// server-github" → "Github"; "bun run ~/src/paseo/mcp.ts" → "Paseo".
func guessName(words []string) string {
	for i := len(words) - 1; i >= 0; i-- {
		w := words[i]
		if strings.HasPrefix(w, "-") {
			continue
		}
		base := filepath.Base(w)
		if strings.HasPrefix(w, "@") && strings.Contains(w, "/") {
			base = w[strings.LastIndex(w, "/")+1:]
		}
		base = strings.TrimSuffix(base, filepath.Ext(base))
		if i, ok := strings.CutPrefix(base, "server-"); ok {
			base = i
		}
		low := strings.ToLower(base)
		if base == "" || low == "index" || low == "main" || low == "mcp" || low == "server" || low == "dist" || low == "src" {
			if dir := filepath.Base(filepath.Dir(w)); dir != "." && dir != "/" && dir != "dist" && dir != "src" && dir != "build" {
				return prettyName(dir)
			}
			if dir := filepath.Base(filepath.Dir(filepath.Dir(w))); dir != "." && dir != "/" {
				return prettyName(dir)
			}
			continue
		}
		switch low {
		case "npx", "bunx", "uvx", "node", "bun", "deno", "python", "python3", "uv", "run", "go", "docker", "pipx":
			continue
		}
		return prettyName(base)
	}
	return "MCP server"
}

// ShellWords splits a command line the way a POSIX shell would for simple
// cases: spaces separate words; single quotes, double quotes and
// backslashes quote.
func ShellWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			inWord = true
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, errors.New("a quote isn't closed")
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
			inWord = true
		case c == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`"\$`+"`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, errors.New("a quote isn't closed")
			}
			inWord = true
		case unicode.IsSpace(rune(c)):
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}
