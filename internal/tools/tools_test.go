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
	cfg.InlineHead, cfg.InlineTail = 500, 500
	cfg.OutputDir = filepath.Join(home, ".outputs")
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

// ---- output capture ----

func tempFileFunc(t *testing.T) (func() (*os.File, error), *string) {
	var path string
	dir := t.TempDir()
	return func() (*os.File, error) {
		f, err := os.CreateTemp(dir, "out-*.txt")
		if err == nil {
			path = f.Name()
		}
		return f, err
	}, &path
}

// Whatever the write pattern, the inline head/tail are right and the saved
// file (created only when needed) holds every byte.
func TestCaptureMatchesReference(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for iter := 0; iter < 2000; iter++ {
		hc, tc := r.Intn(20), r.Intn(20)
		newFile, path := tempFileFunc(t)
		c := newCapture(hc, tc, 1<<20, newFile)
		var all []byte
		for w := r.Intn(8); w > 0; w-- {
			chunk := make([]byte, r.Intn(30))
			for i := range chunk {
				chunk[i] = byte('a' + r.Intn(26))
			}
			c.Write(chunk)
			all = append(all, chunk...)
		}
		wantHead := all[:min(hc, len(all))]
		if !bytes.Equal(c.head, wantHead) {
			t.Fatalf("head %q want %q", c.head, wantHead)
		}
		rest := all[len(wantHead):]
		if got, want := c.tailBytes(), rest[len(rest)-min(tc, len(rest)):]; !bytes.Equal(got, want) {
			t.Fatalf("iter %d: tail %q want %q", iter, got, want)
		}
		res := c.result()
		if res.Total != int64(len(all)) {
			t.Fatalf("total %d want %d", res.Total, len(all))
		}
		if len(all) <= hc+tc {
			if res.Text != string(all) || res.Truncated || *path != "" {
				t.Fatalf("small output: %+v (file %q)", res, *path)
			}
			continue
		}
		if !res.Truncated || res.SavedPath == "" || res.SaveNote != "" {
			t.Fatalf("large output: %+v", res)
		}
		saved, _ := os.ReadFile(res.SavedPath)
		if !bytes.Equal(saved, all) {
			t.Fatalf("iter %d: saved file %q want %q", iter, saved, all)
		}
		if !strings.HasPrefix(res.Text, string(wantHead)) || !strings.HasSuffix(res.Text, string(all[len(all)-tc:])) {
			t.Fatalf("inline text %q", res.Text)
		}
	}
}

func TestCaptureKeepsRunesWhole(t *testing.T) {
	newFile, _ := tempFileFunc(t)
	c := newCapture(10, 10, 1<<20, newFile)
	// "é" is 2 bytes; with 9 ASCII bytes first, the head cut falls inside it,
	// and the tail cut falls inside one of the trailing ones.
	c.Write([]byte(strings.Repeat("a", 9) + "é" + strings.Repeat("m", 50) + "éééééé"))
	res := c.result()
	if strings.ContainsRune(res.Text, '\uFFFD') || !utf8.ValidString(res.Text) {
		t.Fatalf("broken rune in %q", res.Text)
	}
	if !strings.HasPrefix(res.Text, strings.Repeat("a", 9)+"\n") {
		t.Fatalf("head %q", res.Text)
	}
}

func TestCaptureSaveCap(t *testing.T) {
	newFile, _ := tempFileFunc(t)
	c := newCapture(5, 5, 100, newFile)
	c.Write(bytes.Repeat([]byte("x"), 60))
	c.Write(bytes.Repeat([]byte("y"), 60))
	res := c.result()
	fi, _ := os.Stat(res.SavedPath)
	if fi.Size() != 100 || !strings.Contains(res.SaveNote, "100-byte limit") || res.Total != 120 {
		t.Fatalf("size %d, %+v", fi.Size(), res)
	}
	if !strings.HasSuffix(res.Text, "yyyyy") {
		t.Fatalf("inline tail must still be the real end: %q", res.Text)
	}
}

func TestCaptureWithoutOutputDir(t *testing.T) {
	c := newCapture(5, 5, 100, nil)
	c.Write(bytes.Repeat([]byte("x"), 50))
	res := c.result()
	if !res.Truncated || res.SavedPath != "" || !strings.Contains(res.SaveNote, "could not be saved") {
		t.Fatalf("%+v", res)
	}
}

// ---- run_command ----

func TestRunCommandBasics(t *testing.T) {
	skipOnWindows(t)
	tl, home := newTools(t)
	res, err := tl.RunCommand(context.Background(), `echo out; echo err >&2; pwd; exit 3`, "", 0, "ses_test")
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.TimedOut || res.Stdout.Truncated {
		t.Fatalf("%+v", res)
	}
	realHome, _ := filepath.EvalSymlinks(home)
	if !strings.HasPrefix(res.Stdout.Text, "out\n") || !strings.Contains(res.Stdout.Text, realHome) || res.Stderr.Text != "err\n" {
		t.Fatalf("stdout %q stderr %q", res.Stdout.Text, res.Stderr.Text)
	}
	if res.Cwd != home {
		t.Fatalf("cwd %q", res.Cwd)
	}
}

func TestRunCommandStdinIsEmpty(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	res, err := tl.RunCommand(context.Background(), `cat; echo done`, "", 2*time.Second, "ses_test")
	if err != nil || res.TimedOut || res.Stdout.Text != "done\n" {
		t.Fatalf("commands reading stdin must not hang: %+v %v", res, err)
	}
}

func TestRunCommandCwd(t *testing.T) {
	skipOnWindows(t)
	tl, home := newTools(t)
	os.Mkdir(filepath.Join(home, "sub"), 0o755)
	res, err := tl.RunCommand(context.Background(), `basename "$PWD"`, "sub", 0, "ses_test")
	if err != nil || strings.TrimSpace(res.Stdout.Text) != "sub" {
		t.Fatalf("relative cwd: %+v %v", res, err)
	}
	if _, err := tl.RunCommand(context.Background(), "true", "nope", 0, "ses_test"); !isUserErr(err) {
		t.Fatalf("missing cwd: %v", err)
	}
}

func TestRunCommandTimeoutKillsProcessGroup(t *testing.T) {
	skipOnWindows(t)
	tl, home := newTools(t)
	marker := filepath.Join(home, "survived")
	start := time.Now()
	// The background grandchild would write the marker if it survived the kill.
	res, err := tl.RunCommand(context.Background(), fmt.Sprintf(`(sleep 1.5; touch %q) & echo started; sleep 30`, marker), "", 500*time.Millisecond, "ses_test")
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("%+v", res)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if res.Stdout.Text != "started\n" {
		t.Fatalf("output before timeout lost: %q", res.Stdout.Text)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("grandchild survived the timeout")
	}
}

func TestRunCommandRejectsExcessiveTimeout(t *testing.T) {
	tl, _ := newTools(t)
	if _, err := tl.RunCommand(context.Background(), "true", "", time.Hour, "ses_test"); !isUserErr(err) {
		t.Fatalf("got %v", err)
	}
}

func TestRunCommandSavesFullOutput(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	res, err := tl.RunCommand(context.Background(), `i=0; while [ $i -lt 2000 ]; do echo "line $i"; i=$((i+1)); done; echo small >&2`, "", 0, "ses_abc")
	if err != nil {
		t.Fatal(err)
	}
	out := res.Stdout
	if !out.Truncated || !strings.HasPrefix(out.Text, "line 0\n") || !strings.HasSuffix(out.Text, "line 1999\n") || len(out.Text) > 1100 {
		t.Fatalf("inline stdout: truncated=%v len=%d", out.Truncated, len(out.Text))
	}
	saved, err := os.ReadFile(out.SavedPath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(saved)) != out.Total || !strings.HasPrefix(string(saved), "line 0\n") || !strings.Contains(string(saved), "\nline 1000\n") {
		t.Fatalf("saved %d bytes of %d", len(saved), out.Total)
	}
	if !strings.HasPrefix(filepath.Base(out.SavedPath), "ses_abc-") || !strings.HasSuffix(out.SavedPath, ".stdout.txt") {
		t.Fatalf("file name %s", out.SavedPath)
	}
	fi, _ := os.Stat(out.SavedPath)
	di, _ := os.Stat(filepath.Dir(out.SavedPath))
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("modes: file %v dir %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	// stderr was small: inline, no file.
	if res.Stderr.Text != "small\n" || res.Stderr.Truncated || res.Stderr.SavedPath != "" {
		t.Fatalf("stderr %+v", res.Stderr)
	}
	entries, _ := os.ReadDir(filepath.Dir(out.SavedPath))
	if len(entries) != 1 {
		t.Fatalf("%d files saved, want 1", len(entries))
	}
}

func TestPruneOutputs(t *testing.T) {
	tl, _ := newTools(t)
	tl.cfg.OutputRetention = time.Hour
	dir := tl.cfg.OutputDir
	os.MkdirAll(dir, 0o700)
	now := time.Now()
	mk := func(name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("x"), 0o600)
		os.Chtimes(p, now.Add(-age), now.Add(-age))
		return p
	}
	a := mk("ses_a-20261129-120000-0000000a.stdout.txt", 0)
	b := mk("ses_b-20261129-120000-0000000b.stderr.txt", 0)
	old := mk("ses_b-20261129-100000-0000000c.stdout.txt", 2*time.Hour)
	gone := mk("ses_c-20261129-120000-0000000d.stdout.txt", 0)
	foreign := mk("notes.txt", 48*time.Hour)

	if n, err := tl.DeleteOutputs("ses_a"); n != 1 || err != nil {
		t.Fatalf("DeleteOutputs: %d %v", n, err)
	}
	n, err := tl.PruneOutputs(func(tag string) bool { return tag == "ses_b" }, now)
	if n != 2 || err != nil {
		t.Fatalf("PruneOutputs: %d %v", n, err)
	}
	for p, want := range map[string]bool{a: false, b: true, old: false, gone: false, foreign: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", filepath.Base(p), err == nil, want)
		}
	}
}

func TestRunCommandConcurrencyLimit(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	for i := 0; i < tl.cfg.MaxConcurrent; i++ {
		tl.slot <- struct{}{}
	}
	if _, err := tl.RunCommand(context.Background(), "true", "", 0, "ses_test"); !isUserErr(err) {
		t.Fatalf("got %v", err)
	}
}

func TestRunCommandSignal(t *testing.T) {
	skipOnWindows(t)
	tl, _ := newTools(t)
	res, err := tl.RunCommand(context.Background(), `kill -TERM $$`, "", 0, "ses_test")
	if err != nil || res.ExitCode != -1 || res.Signal == "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRunCommandEmpty(t *testing.T) {
	tl, _ := newTools(t)
	if _, err := tl.RunCommand(context.Background(), "  ", "", 0, "ses_test"); !isUserErr(err) {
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
