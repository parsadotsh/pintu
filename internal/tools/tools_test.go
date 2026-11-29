package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func newTools(t *testing.T) (*Tools, string) {
	t.Helper()
	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Shell = []string{"/bin/sh", "-c"}
	cfg.HomeDir = home
	cfg.MaxOutputBytes = 1000
	cfg.MaxReadBytes = 100
	cfg.MaxWriteBytes = 1000
	cfg.MaxTimeout = 5 * time.Second
	return New(cfg), home
}

func skipOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell semantics")
	}
}

// ---- headTail ----

func TestHeadTailMatchesReference(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for iter := 0; iter < 2000; iter++ {
		hc, tc := r.Intn(20), r.Intn(20)
		h := newHeadTail(hc, tc)
		var all []byte
		for w := r.Intn(8); w > 0; w-- {
			chunk := make([]byte, r.Intn(30))
			for i := range chunk {
				chunk[i] = byte('a' + r.Intn(26))
			}
			h.Write(chunk)
			all = append(all, chunk...)
		}
		if h.total != int64(len(all)) {
			t.Fatalf("total %d want %d", h.total, len(all))
		}
		wantHead := all[:min(hc, len(all))]
		if !bytes.Equal(h.head, wantHead) {
			t.Fatalf("head %q want %q", h.head, wantHead)
		}
		rest := all[len(wantHead):]
		wantTail := rest[len(rest)-min(tc, len(rest)):]
		if got := h.tailBytes(); !bytes.Equal(got, wantTail) {
			t.Fatalf("iter %d: tail %q want %q (all %q, hc=%d tc=%d)", iter, got, wantTail, all, hc, tc)
		}
		// render with the full budget reproduces the input when nothing was dropped.
		if len(all) <= hc+tc {
			if s, tr := h.render(hc + tc); s != string(all) || tr {
				t.Fatalf("render %q want %q", s, all)
			}
		}
	}
}

func TestRenderTruncates(t *testing.T) {
	h := newHeadTail(50, 50)
	h.Write([]byte(strings.Repeat("a", 30) + strings.Repeat("m", 1000) + strings.Repeat("z", 30)))
	s, tr := h.render(40)
	if !tr || !strings.HasPrefix(s, strings.Repeat("a", 20)) || !strings.HasSuffix(s, strings.Repeat("z", 20)) {
		t.Fatalf("render: %q", s)
	}
	if !strings.Contains(s, "[1020 bytes omitted]") {
		t.Fatalf("missing omission marker: %q", s)
	}
}

func TestSplitBudget(t *testing.T) {
	for _, tc := range []struct {
		max    int
		a, b   int64
		wa, wb int
	}{
		{100, 10, 20, 10, 20},
		{100, 10, 1000, 10, 90},
		{100, 1000, 10, 90, 10},
		{100, 1000, 1000, 50, 50},
		{100, 60, 60, 50, 50},
	} {
		a, b := splitBudget(tc.max, tc.a, tc.b)
		if a != tc.wa || b != tc.wb {
			t.Errorf("splitBudget(%d,%d,%d) = %d,%d want %d,%d", tc.max, tc.a, tc.b, a, b, tc.wa, tc.wb)
		}
	}
}

// ---- run_command ----

func TestRunCommandBasics(t *testing.T) {
	skipOnWindows(t)
	tl, home := newTools(t)
	res, err := tl.RunCommand(context.Background(), `echo out; echo err >&2; pwd; exit 3`, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.TimedOut || res.Truncated {
		t.Fatalf("%+v", res)
	}
	realHome, _ := filepath.EvalSymlinks(home)
	if !strings.HasPrefix(res.Stdout, "out\n") || !strings.Contains(res.Stdout, realHome) || res.Stderr != "err\n" {
		t.Fatalf("stdout %q stderr %q", res.Stdout, res.Stderr)
	}
	if res.Cwd != home {
		t.Fatalf("cwd %q", res.Cwd)
	}
}

func TestRunCommandStdinIsEmpty(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	res, err := tl.RunCommand(context.Background(), `cat; echo done`, "", 2*time.Second)
	if err != nil || res.TimedOut || res.Stdout != "done\n" {
		t.Fatalf("commands reading stdin must not hang: %+v %v", res, err)
	}
}

func TestRunCommandCwd(t *testing.T) {
	skipOnWindows(t)
	tl, home := newTools(t)
	os.Mkdir(filepath.Join(home, "sub"), 0o755)
	res, err := tl.RunCommand(context.Background(), `basename "$PWD"`, "sub", 0)
	if err != nil || strings.TrimSpace(res.Stdout) != "sub" {
		t.Fatalf("relative cwd: %+v %v", res, err)
	}
	if _, err := tl.RunCommand(context.Background(), "true", "nope", 0); !isUserErr(err) {
		t.Fatalf("missing cwd: %v", err)
	}
}

func TestRunCommandTimeoutKillsProcessGroup(t *testing.T) {
	skipOnWindows(t)
	tl, home := newTools(t)
	marker := filepath.Join(home, "survived")
	start := time.Now()
	// The background grandchild would write the marker if it survived the kill.
	res, err := tl.RunCommand(context.Background(), fmt.Sprintf(`(sleep 1.5; touch %q) & echo started; sleep 30`, marker), "", 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("%+v", res)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if res.Stdout != "started\n" {
		t.Fatalf("output before timeout lost: %q", res.Stdout)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("grandchild survived the timeout")
	}
}

func TestRunCommandRejectsExcessiveTimeout(t *testing.T) {
	tl, _ := newTools(t)
	if _, err := tl.RunCommand(context.Background(), "true", "", time.Hour); !isUserErr(err) {
		t.Fatalf("got %v", err)
	}
}

func TestRunCommandTruncatesOutput(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	res, err := tl.RunCommand(context.Background(), `i=0; while [ $i -lt 2000 ]; do echo "line $i"; i=$((i+1)); done`, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || !strings.HasPrefix(res.Stdout, "line 0\n") || !strings.HasSuffix(res.Stdout, "line 1999\n") {
		t.Fatalf("truncated=%v head=%q tail=%q", res.Truncated, res.Stdout[:20], res.Stdout[len(res.Stdout)-20:])
	}
	if len(res.Stdout) > 1100 {
		t.Fatalf("stdout %d bytes", len(res.Stdout))
	}
	if res.StdoutBytes < 15000 {
		t.Fatalf("StdoutBytes = %d", res.StdoutBytes)
	}
}

func TestRunCommandConcurrencyLimit(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	for i := 0; i < tl.cfg.MaxConcurrent; i++ {
		tl.slot <- struct{}{}
	}
	if _, err := tl.RunCommand(context.Background(), "true", "", 0); !isUserErr(err) {
		t.Fatalf("got %v", err)
	}
}

func TestRunCommandSignal(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	res, err := tl.RunCommand(context.Background(), `kill -TERM $$`, "", 0)
	if err != nil || res.ExitCode != -1 || res.Signal == "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRunCommandEmpty(t *testing.T) {
	tl, _ := newTools(t)
	if _, err := tl.RunCommand(context.Background(), "  ", "", 0); !isUserErr(err) {
		t.Fatal(err)
	}
}

// ---- paths ----

func TestResolvePath(t *testing.T) {
	tl, home := newTools(t)
	for in, want := range map[string]string{
		"~":           home,
		"~/a/b":       filepath.Join(home, "a", "b"),
		"rel/x":       filepath.Join(home, "rel", "x"),
		"/abs/./x/..": "/abs",
	} {
		if got, _ := tl.ResolvePath(in); got != want {
			t.Errorf("ResolvePath(%q) = %q want %q", in, got, want)
		}
	}
	if _, err := tl.ResolvePath(" "); err == nil {
		t.Error("empty path accepted")
	}
}

// ---- read_file ----

func TestReadFile(t *testing.T) {
	tl, home := newTools(t)
	os.WriteFile(filepath.Join(home, "small.txt"), []byte("hello"), 0o644)
	r, err := tl.ReadFile("small.txt", 0, 0)
	if err != nil || r.Content != "hello" || r.Encoding != "utf-8" || r.Truncated || r.Size != 5 {
		t.Fatalf("%+v %v", r, err)
	}

	big := strings.Repeat("x", 250)
	os.WriteFile(filepath.Join(home, "big.txt"), []byte(big), 0o644)
	r, _ = tl.ReadFile("big.txt", 0, 0)
	if !r.Truncated || r.BytesRead != 100 || r.NextOffset != 100 {
		t.Fatalf("%+v", r)
	}
	r, _ = tl.ReadFile("big.txt", 200, 0)
	if r.Truncated || r.BytesRead != 50 {
		t.Fatalf("tail read %+v", r)
	}
	r, _ = tl.ReadFile("big.txt", 1000, 0)
	if r.BytesRead != 0 || r.Truncated {
		t.Fatalf("past EOF %+v", r)
	}
}

func TestReadFileDoesNotSplitRunes(t *testing.T) {
	tl, home := newTools(t)
	content := strings.Repeat("a", 99) + "é" + "rest" // é straddles the 100-byte cut
	os.WriteFile(filepath.Join(home, "u.txt"), []byte(content), 0o644)
	r, err := tl.ReadFile("u.txt", 0, 0)
	if err != nil || r.Encoding != "utf-8" || !utf8.ValidString(r.Content) || r.BytesRead != 99 || r.NextOffset != 99 {
		t.Fatalf("%+v %v", r, err)
	}
	r, _ = tl.ReadFile("u.txt", r.NextOffset, 0)
	if r.Content != "érest" {
		t.Fatalf("continuation %q", r.Content)
	}
}

func TestReadFileBinary(t *testing.T) {
	tl, home := newTools(t)
	data := []byte{0xff, 0x00, 0xfe, 0x01}
	os.WriteFile(filepath.Join(home, "b.bin"), data, 0o644)
	r, err := tl.ReadFile("b.bin", 0, 0)
	if err != nil || r.Encoding != "base64" {
		t.Fatalf("%+v %v", r, err)
	}
	if got, _ := base64.StdEncoding.DecodeString(r.Content); !bytes.Equal(got, data) {
		t.Fatal("base64 mismatch")
	}
}

func TestReadFileErrors(t *testing.T) {
	tl, home := newTools(t)
	if _, err := tl.ReadFile("missing", 0, 0); !isUserErr(err) || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("missing: %v", err)
	}
	if _, err := tl.ReadFile(home, 0, 0); !isUserErr(err) || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("dir: %v", err)
	}
	if _, err := tl.ReadFile("x", -1, 0); !isUserErr(err) {
		t.Fatalf("negative offset: %v", err)
	}
}

// ---- write_file ----

func TestWriteFileModes(t *testing.T) {
	tl, home := newTools(t)
	p := filepath.Join(home, "f.txt")
	r, err := tl.WriteFile("f.txt", "one", "", "", false)
	if err != nil || !r.Created || r.BytesWritten != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err = tl.WriteFile("f.txt", "two", "utf-8", ModeAppend, false); err != nil || r.Created {
		t.Fatalf("append %+v %v", r, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "onetwo" {
		t.Fatalf("after append %q", b)
	}
	if _, err := tl.WriteFile("f.txt", "x", "", ModeCreate, false); !isUserErr(err) {
		t.Fatalf("create over existing: %v", err)
	}
	if _, err = tl.WriteFile("f.txt", "three", "", ModeOverwrite, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "three" {
		t.Fatalf("after overwrite %q", b)
	}
	if _, err := tl.WriteFile("f.txt", "x", "", "bogus", false); !isUserErr(err) {
		t.Fatalf("bad mode: %v", err)
	}
}

func TestWriteFileKeepsPermissionsAndFollowsSymlinks(t *testing.T) {
	skipOnWindows(t)
	tl, home := newTools(t)
	target := filepath.Join(home, "script.sh")
	os.WriteFile(target, []byte("old"), 0o700)
	os.Symlink(target, filepath.Join(home, "link.sh"))
	if _, err := tl.WriteFile("link.sh", "new", "", "", false); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(filepath.Join(home, "link.sh"))
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink replaced by a regular file")
	}
	fi, _ = os.Stat(target)
	if b, _ := os.ReadFile(target); string(b) != "new" || fi.Mode().Perm() != 0o700 {
		t.Fatalf("target %q mode %v", b, fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".session-gate-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestWriteFileDirsAndLimits(t *testing.T) {
	tl, home := newTools(t)
	if _, err := tl.WriteFile("a/b/c.txt", "x", "", "", false); !isUserErr(err) || !strings.Contains(err.Error(), "create_dirs") {
		t.Fatalf("missing dir: %v", err)
	}
	if _, err := tl.WriteFile("a/b/c.txt", "x", "", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "a", "b", "c.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := tl.WriteFile("big", strings.Repeat("x", 1001), "", "", false); !isUserErr(err) {
		t.Fatalf("over limit: %v", err)
	}
	if _, err := tl.WriteFile("bin", "!!!", "base64", "", false); !isUserErr(err) {
		t.Fatalf("bad base64: %v", err)
	}
	r, err := tl.WriteFile("bin", base64.StdEncoding.EncodeToString([]byte{1, 2, 3}), "base64", "", false)
	if err != nil || r.BytesWritten != 3 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := tl.WriteFile(home, "x", "", "", false); !isUserErr(err) {
		t.Fatalf("overwrite a directory: %v", err)
	}
}

func isUserErr(err error) bool {
	var ue *UserError
	return errors.As(err, &ue)
}
