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
	// InlineHead and InlineTail bound how much of each output stream is
	// returned inline: its first and last bytes.
	InlineHead, InlineTail int
	// OutputDir receives the full output of streams that don't fit inline
	// ("" disables saving). Files there are deleted after OutputRetention.
	OutputDir       string
	OutputRetention time.Duration
	MaxSavedBytes   int64 // per stream; protects the disk from runaway output
	MaxReadBytes    int
	MaxWriteBytes   int
	MaxConcurrent   int
	HomeDir         string
}

// DefaultConfig returns sensible defaults. Claude.ai allows 240 s per tool
// call and ~150k characters per result; the limits stay well inside that.
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Shell:           DefaultShell(),
		DefaultTimeout:  60 * time.Second,
		MaxTimeout:      220 * time.Second,
		InlineHead:      20 << 10,
		InlineTail:      20 << 10,
		OutputRetention: 24 * time.Hour,
		MaxSavedBytes:   1 << 30,
		MaxReadBytes:    100_000,
		MaxWriteBytes:   2 << 20,
		MaxConcurrent:   4,
		HomeDir:         home,
	}
}

// DefaultShell returns the user's login shell where available.
func DefaultShell() []string {
	if runtime.GOOS == "windows" {
		// PowerShell 7 if it's installed, else the one Windows comes with.
		sh := "powershell.exe"
		if p, err := exec.LookPath("pwsh.exe"); err == nil {
			sh = p
		}
		return []string{sh, "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command"}
	}
	if sh := os.Getenv("SHELL"); filepath.IsAbs(sh) {
		if _, err := os.Stat(sh); err == nil {
			return []string{sh, "-l", "-c"}
		}
	}
	return []string{"/bin/sh", "-c"}
}

// IsPowerShell reports whether commands go to PowerShell (the default on
// Windows).
func (c Config) IsPowerShell() bool {
	if len(c.Shell) == 0 {
		return false
	}
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(c.Shell[0]), ".exe"))
	return name == "powershell" || name == "pwsh"
}

// forPowerShell wraps a command so its output is UTF-8 (not the console's
// old code page), progress bars stay out of it, and the exit code is the
// command's own: PowerShell alone turns every failure into 1.
func forPowerShell(command string) string {
	return "[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false); $ProgressPreference = 'SilentlyContinue'\n" +
		command + "\n" +
		"$pintuOK = $?; if ($LASTEXITCODE) { exit $LASTEXITCODE } elseif (-not $pintuOK) { exit 1 } else { exit 0 }"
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
	Cwd      string
	ExitCode int    // -1 if the process did not exit normally
	Signal   string // set if killed by a signal
	TimedOut bool
	Duration time.Duration
	Stdout   Stream
	Stderr   Stream
}

// RunCommand runs command through the configured shell. tag (the session
// id) names any saved output files, so they can be deleted with the session.
func (t *Tools) RunCommand(ctx context.Context, command, cwd string, timeout time.Duration, tag string) (CommandResult, error) {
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
	if t.cfg.IsPowerShell() {
		command = forPowerShell(command)
	}
	args := append(append([]string{}, t.cfg.Shell[1:]...), command)
	cmd := exec.CommandContext(ctx, t.cfg.Shell[0], args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(),
		"SESSION_GATE=1",
		"PAGER=cat", "GIT_PAGER=cat", // never wait on a pager
		"GIT_TERMINAL_PROMPT=0", // never wait on a credential prompt
	)
	cmd.Stdin = nil // /dev/null
	start := time.Now()
	stamp := outputStamp(start)
	stdout := newCapture(t.cfg.InlineHead, t.cfg.InlineTail, t.cfg.MaxSavedBytes, t.outputFileFunc(tag, stamp, "stdout"))
	stderr := newCapture(t.cfg.InlineHead, t.cfg.InlineTail, t.cfg.MaxSavedBytes, t.outputFileFunc(tag, stamp, "stderr"))
	cmd.Stdout, cmd.Stderr = stdout, stderr
	setProcessGroup(cmd)
	cmd.WaitDelay = 2 * time.Second // don't hang on grandchildren holding the pipes

	err = cmd.Run()
	res := CommandResult{Cwd: cwd, Duration: time.Since(start), Stdout: stdout.result(), Stderr: stderr.result()}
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
	return res, nil
}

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
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".pintu-*")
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
