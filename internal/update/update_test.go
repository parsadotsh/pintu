package update

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/updater"
)

type memStore struct{ s Saved }

func (m *memStore) LoadUpdate() (Saved, error) { return m.s, nil }
func (m *memStore) SaveUpdate(s Saved) error   { m.s = s; return nil }

type fakeEngine struct {
	rel              *updater.Release
	check, dl, reset error
	restarted        chan struct{}
	staged           string
}

func (f *fakeEngine) Init(updater.Config) error                       { return nil }
func (f *fakeEngine) Check(context.Context) (*updater.Release, error) { return f.rel, f.check }
func (f *fakeEngine) DownloadAndInstall(context.Context) error        { return f.dl }
func (f *fakeEngine) DownloadedPath() string                          { return f.staged }
func (f *fakeEngine) Restart(context.Context) error {
	if f.reset == nil {
		close(f.restarted)
	}
	return f.reset
}

func manager(t *testing.T, st *memStore, version string, e *fakeEngine) *Manager {
	t.Helper()
	m := New(Options{Version: version, Desktop: true, CacheDir: t.TempDir(), Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	m.st.Supported, m.st.Manual = releaseTag.MatchString(version), "" // whatever this test runs on
	m.signed = func(string) error { return nil }
	m.Attach(e)
	return m
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never: " + what)
}

func TestUpdateFlow(t *testing.T) {
	st := &memStore{}
	e := &fakeEngine{rel: &updater.Release{Version: "0.3.0"}, dl: errors.New("no network"), restarted: make(chan struct{})}
	m := manager(t, st, "v0.2.0", e)
	if err := m.Install(); err == nil {
		t.Error("installed before anything was found")
	}
	if err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := m.State(); s.Phase != Available || s.Version != "0.3.0" {
		t.Fatalf("after check: %+v", s)
	}
	// A failed download leaves the update on offer, and nothing pending.
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "back on offer", func() bool { s := m.State(); return s.Phase == Available && s.Error != "" })
	if st.s.Pending != "" {
		t.Error("a failed update is pending")
	}
	e.dl = nil
	staging := filepath.Join(t.TempDir(), "wails-update-1")
	e.staged = filepath.Join(staging, "Pintu.app")
	if err := os.MkdirAll(e.staged, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	<-e.restarted
	if st.s.Pending != "0.3.0" {
		t.Fatalf("pending = %q", st.s.Pending)
	}
	pending := *st

	// Restarted into the new version, or back into the old one.
	if s := manager(t, st, "v0.3.0", e).State(); s.Last == nil || !s.Last.OK {
		t.Errorf("updated: %+v", s.Last)
	}
	m = manager(t, &pending, "v0.2.0", e)
	if s := m.State(); s.Last == nil || s.Last.OK || s.Last.Version != "0.3.0" {
		t.Errorf("not updated: %+v", s.Last)
	}
	if _, err := os.Stat(staging); err == nil {
		t.Error("the download was left behind")
	}
	m.Seen()
	if pending.s.Last != nil || m.State().Last != nil {
		t.Error("the outcome stays after it was seen")
	}
}

func TestCheckFailure(t *testing.T) {
	st := &memStore{}
	m := manager(t, st, "v0.2.0", &fakeEngine{check: errors.New("offline")})
	m.check(context.Background(), false)
	if s := m.State(); s.Error != "" || !s.CheckedAt.IsZero() {
		t.Errorf("a background check bothered the owner: %+v", s)
	}
	m.Check(context.Background())
	if m.State().Error == "" {
		t.Error("a check the owner asked for failed silently")
	}
}

func TestDevelopmentBuild(t *testing.T) {
	for _, v := range []string{"dev", "2b5b610-dirty", "v0.2.0-3-gabc", ""} {
		m := manager(t, &memStore{}, v, &fakeEngine{})
		if m.State().Supported || m.Check(context.Background()) == nil {
			t.Errorf("%q checks for updates", v)
		}
	}
}

func TestCantReplace(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "pintu")
	if runtime.GOOS == "darwin" {
		exe = filepath.Join(dir, "Pintu.app", "Contents", "MacOS", "Pintu")
		if why := cantReplace("/private/var/folders/x/AppTranslocation/y/d/Pintu.app/Contents/MacOS/Pintu"); !strings.Contains(why, "Applications") {
			t.Errorf("translocated: %q", why)
		}
	}
	os.MkdirAll(filepath.Dir(exe), 0o755)
	os.WriteFile(exe, []byte("x"), 0o755)
	if why := cantReplace(exe); why != "" {
		t.Errorf("writable: %q", why)
	}
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		os.Chmod(dir, 0o555)
		defer os.Chmod(dir, 0o755)
		if why := cantReplace(exe); why == "" {
			t.Error("read-only folder passed")
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".pintu-update-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}
