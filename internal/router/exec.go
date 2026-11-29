package router

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// NotFoundError means a server's command isn't installed (or isn't on the
// login shell's PATH).
type NotFoundError struct{ Name string }

func (e *NotFoundError) Error() string { return e.Name + ": not found" }

// Command builds the process for a stdio server: the command found on the
// owner's login-shell PATH (an app opened from Finder only has
// /usr/bin:/bin), "~" expanded, the server's env vars added.
func Command(s Server) (*exec.Cmd, error) {
	home, _ := os.UserHomeDir()
	path := LoginPath()
	name := expandHome(s.Command, home)
	bin, err := lookPath(name, path)
	if err != nil {
		return nil, err
	}
	args := make([]string, len(s.Args))
	for i, a := range s.Args {
		args[i] = expandHome(a, home)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(withPath(os.Environ(), path), envList(s.Env)...)
	cmd.Dir = home
	if s.Cwd != "" {
		cmd.Dir = expandHome(s.Cwd, home)
	}
	setGroup(cmd)
	return cmd, nil
}

func expandHome(s, home string) string {
	if home == "" {
		return s
	}
	if s == "~" {
		return home
	}
	if strings.HasPrefix(s, "~/") {
		return filepath.Join(home, s[2:])
	}
	return s
}

func envList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

func withPath(env []string, path string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !strings.HasPrefix(e, "PATH=") {
			out = append(out, e)
		}
	}
	return append(out, "PATH="+path)
}

// LookPath finds a command on the login shell's PATH.
func LookPath(name string) (string, error) { return lookPath(name, LoginPath()) }

func lookPath(name, path string) (string, error) {
	if strings.ContainsRune(name, os.PathSeparator) || (runtime.GOOS == "windows" && strings.ContainsRune(name, '/')) {
		if isExec(name) {
			return name, nil
		}
		return "", &NotFoundError{Name: name}
	}
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = []string{"", ".exe", ".cmd", ".bat"}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if isExec(p) {
				return p, nil
			}
		}
	}
	return "", &NotFoundError{Name: name}
}

func isExec(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	return runtime.GOOS == "windows" || fi.Mode()&0o111 != 0
}

var (
	pathOnce sync.Once
	pathVal  string
)

// LoginPath is the PATH of the owner's login shell (found once), with the
// usual tool folders added in case the shell setup doesn't list them.
func LoginPath() string {
	pathOnce.Do(func() { pathVal = loginPath() })
	return pathVal
}

const pathMarker = "__SESAME_PATH__="

func loginPath() string {
	base := os.Getenv("PATH")
	if runtime.GOOS == "windows" {
		return base
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	// An interactive login shell reads the files where version managers
	// (nvm, asdf, Homebrew) set PATH. Its own output is ignored: only the
	// marked line counts.
	for _, flags := range []string{"-ilc", "-lc"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, shell, flags, `printf '\n`+pathMarker+`%s\n' "$PATH"`)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Run()
		cancel()
		for _, line := range strings.Split(out.String(), "\n") {
			if p, ok := strings.CutPrefix(strings.TrimSpace(line), pathMarker); ok && p != "" {
				return addDirs(p)
			}
		}
	}
	return addDirs(base)
}

func addDirs(path string) string {
	home, _ := os.UserHomeDir()
	have := map[string]bool{}
	for _, d := range filepath.SplitList(path) {
		have[d] = true
	}
	extra := []string{"/opt/homebrew/bin", "/usr/local/bin", filepath.Join(home, ".local/bin"), filepath.Join(home, ".bun/bin"),
		filepath.Join(home, ".cargo/bin"), "/usr/bin", "/bin"}
	for _, d := range extra {
		if !have[d] {
			if fi, err := os.Stat(d); err == nil && fi.IsDir() {
				path += string(filepath.ListSeparator) + d
				have[d] = true
			}
		}
	}
	return path
}

// httpClient adds a server's headers to every request.
func httpClient(headers map[string]string) *http.Client {
	return &http.Client{Transport: headerTransport{headers}}
}

type headerTransport struct{ h map[string]string }

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(t.h) > 0 {
		r = r.Clone(r.Context())
		for k, v := range t.h {
			r.Header.Set(k, v)
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

// ring keeps the last lines a server wrote to stderr, and Sesame's notes.
type ring struct {
	mu      sync.Mutex
	buf     []string
	partial []byte
}

const ringLines = 200

func newRing() *ring { return &ring{} }

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.partial = append(r.partial, p...)
	for {
		i := bytes.IndexByte(r.partial, '\n')
		if i < 0 {
			break
		}
		r.add(string(r.partial[:i]))
		r.partial = r.partial[i+1:]
	}
	if len(r.partial) > 4096 {
		r.add(string(r.partial))
		r.partial = nil
	}
	return len(p), nil
}

func (r *ring) add(line string) {
	line = strings.TrimRight(line, "\r")
	if len(line) > 500 {
		line = line[:500] + "…"
	}
	r.buf = append(r.buf, line)
	if len(r.buf) > ringLines {
		r.buf = r.buf[len(r.buf)-ringLines:]
	}
}

// note adds a line from Sesame itself.
func (r *ring) note(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.add("— " + time.Now().Format("15:04:05") + " " + s)
}

func (r *ring) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.buf...)
}

// last is the last line the server itself wrote.
func (r *ring) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.buf) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(r.buf[i]); l != "" && !strings.HasPrefix(l, "— ") {
			return l
		}
	}
	return ""
}
