package update

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/updater"
)

// DownloadPage is where to get Pintu by hand.
const DownloadPage = "https://pintu.computer"

// Phase is what the updater is doing.
type Phase string

const (
	Idle        Phase = "idle" // nothing newer, as far as Pintu knows
	Checking    Phase = "checking"
	Available   Phase = "available"
	Downloading Phase = "downloading"
	Installing  Phase = "installing" // downloaded: checking it, then restarting into it
)

// State is what Pintu's page shows.
type State struct {
	// Supported: this copy checks for updates (a released build, in the
	// desktop app). Manual says why it can't replace itself, if it can't;
	// then the page offers the download instead.
	Supported bool      `json:"supported"`
	Manual    string    `json:"manual,omitempty"`
	Phase     Phase     `json:"phase"`
	Version   string    `json:"version,omitempty"` // the newer one, "0.3.0"
	Notes     string    `json:"notes_url,omitempty"`
	Download  string    `json:"download_url"`
	Percent   int       `json:"percent"`
	Error     string    `json:"error,omitempty"`
	Auto      bool      `json:"auto"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// Last is how the last update went, until the owner has seen it.
	Last *Result `json:"last,omitempty"`
}

// Result is the outcome of an update, known once Pintu has started again.
type Result struct {
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	// Permissions: macOS forgot Pintu's privacy permissions (the update is
	// signed differently; between releases that is only 0.1.0's successor).
	Permissions bool `json:"permissions,omitempty"`
}

// Saved is what outlives a restart. (It is kept in the database, not in
// config.json: an older Pintu refuses settings it doesn't know, and then
// going back a version wouldn't work.)
type Saved struct {
	Off       bool      `json:"off,omitempty"` // no automatic checks
	CheckedAt time.Time `json:"checked_at,omitzero"`
	Found     string    `json:"found,omitempty"`   // the newer version, if there is one
	Pending   string    `json:"pending,omitempty"` // the version being installed
	Helper    string    `json:"helper,omitempty"`  // the log of what installs it
	Staged    string    `json:"staged,omitempty"`  // what it installs
	Last      *Result   `json:"last,omitempty"`
}

// Store keeps Saved.
type Store interface {
	LoadUpdate() (Saved, error)
	SaveUpdate(Saved) error
}

// Options configure a Manager.
type Options struct {
	Version  string // the running version, "v0.2.0"
	Desktop  bool   // there is a desktop app to restart
	CacheDir string // for Sigstore's keys
	Store    Store
	Logger   *slog.Logger
	// Restarting is told right before Pintu quits to be replaced, and with
	// false if that didn't work out.
	Restarting func(bool)
	OnChange   func()
}

// engine is the part of Wails's updater the Manager uses.
type engine interface {
	Init(updater.Config) error
	Check(context.Context) (*updater.Release, error)
	DownloadAndInstall(context.Context) error
	DownloadedPath() string
	Restart(context.Context) error
}

// Manager checks for updates and installs one when the owner says so. It
// never installs by itself: an update restarts Pintu, which stops what Claude
// is running.
type Manager struct {
	opts   Options
	source *source
	eng    engine
	signed func(app string) error // the downloaded app's signature

	mu    sync.Mutex
	st    State
	saved Saved
	busy  bool
}

const (
	checkEvery = 24 * time.Hour
	retryAfter = time.Hour
	firstCheck = 30 * time.Second // after starting, once Pintu is online
)

// New prepares a Manager; Attach gives it the updater.
func New(opts Options) *Manager {
	m := &Manager{opts: opts, source: newSource(opts.CacheDir), signed: checkSignature}
	if testSource != nil {
		m.source, m.signed = testSource(), testSigned
	}
	m.source.progress = m.progress
	var err error
	if m.saved, err = opts.Store.LoadUpdate(); err != nil {
		opts.Logger.Warn("reading update settings", "err", err)
	}
	// The outcome of an update is known now, whichever version started.
	if p := m.saved.Pending; p != "" {
		m.saved.Pending = ""
		m.saved.Last = &Result{Version: p, OK: "v"+p == opts.Version}
		if m.saved.Last.OK {
			opts.Logger.Info("updated", "version", p)
		} else {
			why, _ := os.ReadFile(m.saved.Helper)
			opts.Logger.Error("the update wasn't installed", "version", p, "running", opts.Version, "log", string(why))
		}
		// An update that wasn't installed leaves its download next to Pintu.
		m.removeStaged(m.saved.Staged)
		m.saved.Helper, m.saved.Staged = "", ""
		m.save()
	}
	m.st = State{Phase: Idle, Download: DownloadPage, Auto: !m.saved.Off, CheckedAt: m.saved.CheckedAt, Last: m.saved.Last,
		Supported: opts.Desktop && Supported() && releaseTag.MatchString(opts.Version)}
	if m.st.Supported {
		if exe, err := os.Executable(); err == nil {
			m.st.Manual = cantReplace(exe)
		}
	}
	return m
}

// testSource replaces GitHub in test builds.
var (
	testSource func() *source
	testSigned func(app string) error
)

// Attach hands over the app's updater. Without a call to it (or in a build
// that isn't a release) nothing is ever checked.
func (m *Manager) Attach(e engine) {
	if !m.st.Supported {
		return
	}
	if err := e.Init(updater.Config{
		CurrentVersion: strings.TrimPrefix(m.opts.Version, "v"),
		Providers:      []updater.Provider{m.source},
		Window:         updater.WindowNone, // Pintu's own window shows it
	}); err != nil {
		m.opts.Logger.Error("updater", "err", err)
		return
	}
	m.mu.Lock()
	m.eng = e
	m.mu.Unlock()
}

func (m *Manager) engine() engine {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.eng
}

// Run checks once a day until ctx ends. It looks at the clock often rather
// than sleeping a day, since a computer that sleeps stretches timers.
func (m *Manager) Run(ctx context.Context) {
	if m.engine() == nil {
		return
	}
	t := time.NewTimer(firstCheck)
	defer t.Stop()
	var failed time.Time
	// After a restart, a version found before is looked up again right away,
	// not at the next daily check.
	m.mu.Lock()
	again := m.saved.Found != ""
	m.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.mu.Lock()
		// (A clock that was set back shouldn't stop the checks.)
		since := time.Since(m.saved.CheckedAt)
		due := !m.saved.Off && (again || since >= checkEvery || since < 0) && time.Since(failed) >= retryAfter
		m.mu.Unlock()
		if due {
			if err := m.check(ctx, false); err != nil {
				failed = time.Now()
			} else {
				again = false
			}
		}
		t.Reset(10 * time.Minute)
	}
}

// State returns the current state.
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st
}

// Check looks for a newer version now.
func (m *Manager) Check(ctx context.Context) error { return m.check(ctx, true) }

var errBusy = errors.New("Pintu is already working on an update")

func (m *Manager) check(ctx context.Context, asked bool) error {
	eng := m.engine()
	if eng == nil {
		return errors.New("this copy of Pintu doesn't update itself")
	}
	if !m.begin(Checking) {
		return errBusy
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rel, err := eng.Check(ctx)
	m.mu.Lock()
	m.busy = false
	switch {
	case err != nil:
		m.opts.Logger.Warn("checking for updates", "err", err)
		m.st.Phase = Idle
		if m.st.Version != "" {
			m.st.Phase = Available // found earlier
		}
		if asked {
			m.st.Error = "Couldn't check for updates. Try again in a while."
		}
	default:
		m.st.CheckedAt = time.Now()
		m.saved.CheckedAt = m.st.CheckedAt
		m.st.Phase, m.st.Version, m.st.Notes = Idle, "", ""
		if rel != nil {
			m.st.Phase, m.st.Version = Available, rel.Version
			m.st.Notes = Repo + "/releases/tag/v" + rel.Version
			m.opts.Logger.Info("a newer version is out", "version", rel.Version)
		}
		m.saved.Found = m.st.Version
		m.save()
	}
	m.mu.Unlock()
	m.changed()
	return err
}

// Install downloads the available version, checks it, and restarts Pintu
// into it. It returns at once; State follows.
func (m *Manager) Install() error {
	st, eng := m.State(), m.engine()
	switch {
	case eng == nil || st.Version == "":
		return errors.New("there is no update to install")
	case st.Manual != "":
		return errors.New(st.Manual)
	}
	if !m.begin(Downloading) {
		return errBusy
	}
	go func() {
		err := m.install(eng, st.Version)
		if err == nil {
			return // Pintu is quitting
		}
		m.opts.Logger.Error("updating", "version", st.Version, "err", err)
		m.mu.Lock()
		m.busy = false
		m.st.Phase, m.st.Percent = Available, 0
		m.st.Error = "Couldn't update. Nothing was changed. Try again, or download it from " + strings.TrimPrefix(DownloadPage, "https://") + "."
		if m.saved.Pending != "" {
			m.saved.Pending = ""
			m.save()
		}
		m.mu.Unlock()
		m.changed()
	}()
	return nil
}

func (m *Manager) install(eng engine, version string) error {
	m.opts.Logger.Info("updating", "version", version)
	if err := eng.DownloadAndInstall(context.Background()); err != nil {
		return err
	}
	app := eng.DownloadedPath()
	if err := m.signed(app); err != nil {
		m.removeStaged(app)
		return err
	}
	m.mu.Lock()
	m.st.Phase, m.st.Percent = Installing, 100
	m.saved.Pending, m.saved.Last = version, nil
	// (Where Wails's Restart has its helper write.)
	m.saved.Staged = app
	m.saved.Helper = filepath.Join(os.TempDir(), fmt.Sprintf("wails-update-%d.log", os.Getpid()))
	m.save()
	m.mu.Unlock()
	m.changed()
	m.restarting(true)
	// Starts a copy of Pintu that waits for this one to quit, swaps the new
	// version in (keeping the old one until the new one has started, and
	// putting it back if anything fails) and opens it.
	if err := eng.Restart(context.Background()); err != nil {
		m.restarting(false)
		return err
	}
	return nil
}

// removeStaged removes a downloaded update (Wails keeps each in a folder of
// its own next to the app).
func (m *Manager) removeStaged(app string) {
	if dir := filepath.Dir(app); strings.HasPrefix(filepath.Base(dir), "wails-update-") {
		if err := os.RemoveAll(dir); err != nil {
			m.opts.Logger.Warn("removing the update's download", "err", err)
		}
	}
}

func (m *Manager) restarting(yes bool) {
	if m.opts.Restarting != nil {
		m.opts.Restarting(yes)
	}
}

// SetAuto turns the daily check on or off.
func (m *Manager) SetAuto(on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saved.Off, m.st.Auto = !on, on
	return m.opts.Store.SaveUpdate(m.saved)
}

// Seen clears the last update's outcome: the owner has read it.
func (m *Manager) Seen() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saved.Last, m.st.Last = nil, nil
	m.save()
}

// PermissionsForgotten notes that macOS forgot the permissions, since this
// Pintu is signed differently from the last one.
func (m *Manager) PermissionsForgotten() {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := Result{Version: strings.TrimPrefix(m.opts.Version, "v"), OK: true}
	if m.saved.Last != nil {
		r = *m.saved.Last
	}
	r.Permissions = true
	m.saved.Last, m.st.Last = &r, &r
	m.save()
}

// begin starts one piece of work at a time.
func (m *Manager) begin(p Phase) bool {
	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return false
	}
	m.busy = true
	m.st.Phase, m.st.Error, m.st.Percent = p, "", 0
	m.mu.Unlock()
	m.changed()
	return true
}

func (m *Manager) progress(written, total int64) {
	if total <= 0 {
		return
	}
	m.mu.Lock()
	m.st.Percent = int(min(written*100/total, 100))
	m.mu.Unlock()
}

// save is called with mu held.
func (m *Manager) save() {
	if err := m.opts.Store.SaveUpdate(m.saved); err != nil {
		m.opts.Logger.Warn("saving update settings", "err", err)
	}
}

func (m *Manager) changed() {
	if m.opts.OnChange != nil {
		m.opts.OnChange()
	}
}

// cantReplace says why the program at exe can't be replaced, "" if it can.
func cantReplace(exe string) string {
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	dir := filepath.Dir(exe)
	if runtime.GOOS == "darwin" {
		app, ok := strings.CutSuffix(dir, "/Contents/MacOS")
		if !ok || !strings.HasSuffix(app, ".app") {
			return "Pintu isn't running from its app."
		}
		// Opened straight from Downloads, macOS runs a read-only copy.
		if strings.Contains(app, "/AppTranslocation/") {
			return "To update, quit Pintu, move it to Applications, and open it from there."
		}
		dir = filepath.Dir(app)
	}
	// The swap happens next to the app, so that's where writing must work.
	f, err := os.CreateTemp(dir, ".pintu-update-*")
	if err != nil {
		return "Pintu can't replace itself in " + dir + "."
	}
	f.Close()
	os.Remove(f.Name())
	return ""
}
