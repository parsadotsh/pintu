// Package tools implements what an approved session can do: run commands
// and read/write files, with the owner's full user permissions. It has no
// knowledge of sessions or MCP; callers enforce authorization.
package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// Config bounds what a single call may do.
type Config struct {
	// Shell is the command prefix, e.g. ["/bin/zsh", "-l", "-c"]. The
	// command string is appended as the final argument.
	Shell          []string
	DefaultTimeout time.Duration
	MaxTimeout     time.Duration
	MaxOutputBytes int // combined stdout+stderr returned to Claude
	MaxReadBytes   int
	MaxWriteBytes  int
	MaxConcurrent  int
	HomeDir        string
}

// DefaultConfig returns sensible defaults. Claude.ai allows 240 s per tool
// call and ~150k characters per result; the limits stay well inside that.
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Shell:          DefaultShell(),
		DefaultTimeout: 60 * time.Second,
		MaxTimeout:     220 * time.Second,
		MaxOutputBytes: 60_000,
		MaxReadBytes:   100_000,
		MaxWriteBytes:  2 << 20,
		MaxConcurrent:  4,
		HomeDir:        home,
	}
}

// DefaultShell returns the user's login shell where available.
func DefaultShell() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/C"}
	}
	if sh := os.Getenv("SHELL"); filepath.IsAbs(sh) {
		if _, err := os.Stat(sh); err == nil {
			return []string{sh, "-l", "-c"}
		}
	}
	return []string{"/bin/sh", "-c"}
}

// Tools runs tool calls.
type Tools struct {
	cfg  Config
	slot chan struct{}
}

// New returns a Tools.
func New(cfg Config) *Tools {
	if cfg.MaxConcurrent < 1 {
		cfg.MaxConcurrent = 1
	}
	return &Tools{cfg: cfg, slot: make(chan struct{}, cfg.MaxConcurrent)}
}

// Config returns the configuration.
func (t *Tools) Config() Config { return t.cfg }

// UserError is an error caused by the request (bad path, file exists, …);
// its message is meant for Claude.
type UserError struct{ msg string }

func (e *UserError) Error() string { return e.msg }

func userErr(format string, a ...any) error { return &UserError{fmt.Sprintf(format, a...)} }

// ResolvePath expands "~" and makes relative paths relative to the home
// directory.
func (t *Tools) ResolvePath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", userErr("path is empty")
	}
	if p == "~" {
		p = t.cfg.HomeDir
	} else if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		p = filepath.Join(t.cfg.HomeDir, p[2:])
	} else if !filepath.IsAbs(p) {
		p = filepath.Join(t.cfg.HomeDir, p)
	}
	return filepath.Clean(p), nil
}

// ---- run_command ----

// CommandResult is the outcome of RunCommand.
type CommandResult struct {
	Cwd         string
	ExitCode    int    // -1 if the process did not exit normally
	Signal      string // set if killed by a signal
	TimedOut    bool
	Duration    time.Duration
	Stdout      string
	Stderr      string
	StdoutBytes int64 // total produced, before truncation
	StderrBytes int64
	Truncated   bool
}

// RunCommand runs command through the configured shell.
func (t *Tools) RunCommand(ctx context.Context, command, cwd string, timeout time.Duration) (CommandResult, error) {
	if strings.TrimSpace(command) == "" {
		return CommandResult{}, userErr("command is empty")
	}
	if cwd == "" {
		cwd = t.cfg.HomeDir
	}
	cwd, err := t.ResolvePath(cwd)
	if err != nil {
		return CommandResult{}, err
	}
	if fi, err := os.Stat(cwd); err != nil {
		return CommandResult{}, userErr("working directory %s: %v", cwd, unwrapPathErr(err))
	} else if !fi.IsDir() {
		return CommandResult{}, userErr("working directory %s is not a directory", cwd)
	}
	switch {
	case timeout <= 0:
		timeout = t.cfg.DefaultTimeout
	case timeout > t.cfg.MaxTimeout:
		return CommandResult{}, userErr("timeout_seconds may be at most %d", int(t.cfg.MaxTimeout/time.Second))
	}

	select {
	case t.slot <- struct{}{}:
		defer func() { <-t.slot }()
	default:
		return CommandResult{}, userErr("%d commands are already running; wait for one to finish", t.cfg.MaxConcurrent)
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := append(append([]string{}, t.cfg.Shell[1:]...), command)
	cmd := exec.CommandContext(ctx, t.cfg.Shell[0], args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(),
		"SESSION_GATE=1",
		"PAGER=cat", "GIT_PAGER=cat", // never wait on a pager
		"GIT_TERMINAL_PROMPT=0", // never wait on a credential prompt
	)
	cmd.Stdin = nil // /dev/null
	half := t.cfg.MaxOutputBytes / 2
	stdout, stderr := newHeadTail(half, half), newHeadTail(half, half)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	setProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second // don't hang on grandchildren holding the pipes

	start := time.Now()
	err = cmd.Run()
	res := CommandResult{Cwd: cwd, Duration: time.Since(start), StdoutBytes: stdout.total, StderrBytes: stderr.total}
	res.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)

	var exitErr *exec.ExitError
	switch {
	case err == nil:
		res.ExitCode = 0
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
		res.Signal = signalName(exitErr)
	case res.TimedOut || errors.Is(err, exec.ErrWaitDelay):
		res.ExitCode = -1
	default:
		return CommandResult{}, fmt.Errorf("starting %s: %w", t.cfg.Shell[0], err)
	}

	ob, eb := splitBudget(t.cfg.MaxOutputBytes, stdout.total, stderr.total)
	var tr1, tr2 bool
	res.Stdout, tr1 = stdout.render(ob)
	res.Stderr, tr2 = stderr.render(eb)
	res.Truncated = tr1 || tr2
	return res, nil
}

// splitBudget divides max bytes between two streams: each gets what it
// needs if both fit, otherwise each is guaranteed half and unused budget
// goes to the other.
func splitBudget(max int, a, b int64) (int, int) {
	if a+b <= int64(max) {
		return int(a), int(b)
	}
	half := int64(max / 2)
	bb := min(b, maxi(half, int64(max)-a))
	ab := min(a, int64(max)-bb)
	return int(ab), int(bb)
}

func maxi(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// headTail keeps the first headCap and the last tailCap bytes written.
type headTail struct {
	head    []byte
	headCap int
	tail    []byte // ring buffer once full
	tailCap int
	tailPos int // next write position when the ring is full
	total   int64
}

func newHeadTail(headCap, tailCap int) *headTail {
	return &headTail{headCap: headCap, tailCap: tailCap}
}

func (h *headTail) Write(p []byte) (int, error) {
	n := len(p)
	h.total += int64(n)
	if room := h.headCap - len(h.head); room > 0 {
		k := min(room, len(p))
		h.head = append(h.head, p[:k]...)
		p = p[k:]
	}
	if h.tailCap == 0 {
		return n, nil
	}
	if len(p) >= h.tailCap {
		h.tail = append(h.tail[:0], p[len(p)-h.tailCap:]...)
		h.tailPos = 0
		return n, nil
	}
	for len(p) > 0 {
		if len(h.tail) < h.tailCap {
			k := min(h.tailCap-len(h.tail), len(p))
			h.tail = append(h.tail, p[:k]...)
			p = p[k:]
			continue
		}
		k := copy(h.tail[h.tailPos:], p)
		h.tailPos = (h.tailPos + k) % h.tailCap
		p = p[k:]
	}
	return n, nil
}

func (h *headTail) tailBytes() []byte {
	if len(h.tail) < h.tailCap || h.tailPos == 0 {
		return h.tail
	}
	return append(append([]byte{}, h.tail[h.tailPos:]...), h.tail[:h.tailPos]...)
}

// render returns at most budget bytes (plus a marker) of the output: the
// beginning and the end, with the middle elided. Output is made valid UTF-8.
func (h *headTail) render(budget int) (string, bool) {
	tail := h.tailBytes()
	gap := h.total > int64(len(h.head)+len(tail))
	if !gap && int64(budget) >= h.total {
		return toValidUTF8(append(append([]byte{}, h.head...), tail...)), false
	}
	var first, last []byte
	if gap {
		first = h.head[:min(len(h.head), budget/2)]
		last = tail[len(tail)-min(len(tail), budget-len(first)):]
	} else {
		all := append(append([]byte{}, h.head...), tail...)
		first = all[:budget/2]
		last = all[len(all)-(budget-len(first)):]
	}
	omitted := h.total - int64(len(first)+len(last))
	return toValidUTF8(first) + fmt.Sprintf("\n… [%d bytes omitted] …\n", omitted) + toValidUTF8(last), true
}

func toValidUTF8(b []byte) string { return strings.ToValidUTF8(string(b), "�") }

// ---- read_file ----

// ReadResult is the outcome of ReadFile.
type ReadResult struct {
	Path       string
	Size       int64
	Offset     int64
	Encoding   string // "utf-8" or "base64"
	Content    string
	BytesRead  int
	Truncated  bool  // more data follows
	NextOffset int64 // offset to continue from when Truncated
}

// ReadFile reads up to maxBytes from path starting at offset.
func (t *Tools) ReadFile(path string, offset int64, maxBytes int) (ReadResult, error) {
	p, err := t.ResolvePath(path)
	if err != nil {
		return ReadResult{}, err
	}
	if offset < 0 {
		return ReadResult{}, userErr("offset must not be negative")
	}
	if maxBytes <= 0 || maxBytes > t.cfg.MaxReadBytes {
		maxBytes = t.cfg.MaxReadBytes
	}
	f, err := os.Open(p)
	if err != nil {
		return ReadResult{}, userErr("%s: %v", p, unwrapPathErr(err))
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ReadResult{}, err
	}
	if fi.IsDir() {
		return ReadResult{}, userErr("%s is a directory (use run_command with ls to list it)", p)
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ReadResult{}, err
	}
	// Read one extra byte to learn whether more follows.
	buf := make([]byte, maxBytes+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return ReadResult{}, userErr("%s: %v", p, err)
	}
	more := n > maxBytes
	if more {
		n = maxBytes
	}
	data := buf[:n]
	res := ReadResult{Path: p, Size: fi.Size(), Offset: offset}
	if more {
		data = trimPartialRune(data) // don't split a UTF-8 sequence at the cut
	}
	if utf8.Valid(data) {
		res.Encoding, res.Content = "utf-8", string(data)
	} else {
		res.Encoding, res.Content = "base64", base64.StdEncoding.EncodeToString(data)
	}
	res.BytesRead = len(data)
	res.Truncated = more
	if more {
		res.NextOffset = offset + int64(len(data))
	}
	return res, nil
}

// trimPartialRune drops an incomplete UTF-8 sequence at the end of b, if b
// is otherwise valid UTF-8.
func trimPartialRune(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) && utf8.Valid(b[:len(b)-i]) {
				return b[:len(b)-i]
			}
			break
		}
	}
	return b
}

// ---- write_file ----

// Write modes.
const (
	ModeOverwrite = "overwrite"
	ModeAppend    = "append"
	ModeCreate    = "create" // fail if the file exists
)

// WriteResult is the outcome of WriteFile.
type WriteResult struct {
	Path         string
	BytesWritten int
	Created      bool
	SHA256       string // of the content written
}

// WriteFile writes content (encoded as "utf-8" or "base64") to path.
func (t *Tools) WriteFile(path, content, encoding, mode string, createDirs bool) (WriteResult, error) {
	p, err := t.ResolvePath(path)
	if err != nil {
		return WriteResult{}, err
	}
	var data []byte
	switch encoding {
	case "", "utf-8", "utf8":
		data = []byte(content)
	case "base64":
		if data, err = base64.StdEncoding.DecodeString(content); err != nil {
			return WriteResult{}, userErr("content is not valid base64: %v", err)
		}
	default:
		return WriteResult{}, userErr("encoding must be \"utf-8\" or \"base64\"")
	}
	if len(data) > t.cfg.MaxWriteBytes {
		return WriteResult{}, userErr("content is %d bytes; the limit is %d", len(data), t.cfg.MaxWriteBytes)
	}
	if mode == "" {
		mode = ModeOverwrite
	}
	dir := filepath.Dir(p)
	if createDirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return WriteResult{}, userErr("creating %s: %v", dir, unwrapPathErr(err))
		}
	} else if _, err := os.Stat(dir); err != nil {
		return WriteResult{}, userErr("directory %s does not exist (set create_dirs to create it)", dir)
	}
	sum := sha256.Sum256(data)
	res := WriteResult{Path: p, BytesWritten: len(data), SHA256: hex.EncodeToString(sum[:])}

	switch mode {
	case ModeCreate:
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			return WriteResult{}, userErr("%s already exists (mode \"create\" never overwrites)", p)
		}
		if err != nil {
			return WriteResult{}, userErr("%s: %v", p, unwrapPathErr(err))
		}
		res.Created = true
		return res, writeAndClose(f, data)
	case ModeAppend:
		_, statErr := os.Stat(p)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			return WriteResult{}, userErr("%s: %v", p, unwrapPathErr(err))
		}
		res.Created = errors.Is(statErr, fs.ErrNotExist)
		return res, writeAndClose(f, data)
	case ModeOverwrite:
		created, err := atomicWrite(p, data)
		if err != nil {
			return WriteResult{}, err
		}
		res.Created = created
		return res, nil
	default:
		return WriteResult{}, userErr("mode must be \"overwrite\", \"append\" or \"create\"")
	}
}

func writeAndClose(f *os.File, data []byte) error {
	_, err := f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// atomicWrite replaces p with data via a temporary file and rename, keeping
// the existing file's permissions. If p is a symlink, its target is written.
func atomicWrite(p string, data []byte) (created bool, err error) {
	perm := fs.FileMode(0o644)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	fi, err := os.Stat(p)
	switch {
	case err == nil:
		if fi.IsDir() {
			return false, userErr("%s is a directory", p)
		}
		perm = fi.Mode().Perm()
	case errors.Is(err, fs.ErrNotExist):
		created = true
	default:
		return false, userErr("%s: %v", p, unwrapPathErr(err))
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".session-gate-*")
	if err != nil {
		return false, userErr("%s: %v", filepath.Dir(p), unwrapPathErr(err))
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := io.Copy(tmp, bytes.NewReader(data)); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Chmod(tmp.Name(), perm); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return false, userErr("%s: %v", p, unwrapPathErr(err))
	}
	return created, nil
}

// unwrapPathErr turns "open /x: no such file or directory" into "no such
// file or directory" when the path is already part of the message.
func unwrapPathErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
