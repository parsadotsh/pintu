// Package permissions handles the macOS privacy permissions (TCC) Pintu's
// commands need: Screen Recording (screenshots), and the protected folders.
//
// Folders:
// Desktop, Documents, Downloads and iCloud Drive need the user's consent,
// asked in a system prompt on the Mac the first time Pintu (or a command
// it runs: Pintu is the "responsible" app) looks inside. A command that
// meets such a prompt would wait until someone clicks it, which nobody can
// from a phone. So setup asks for the common folders up front, and Watch
// notices any other prompt the moment it appears (see watch_darwin.go).
package permissions

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// CheckScreenCommand is Pintu's hidden command that exits 0 if it may
// record the screen (see screenAllowed).
const CheckScreenCommand = "check-screen"

// Test builds replace the Screen Recording check and request (the real
// ones answer for whatever app started the test, and the request prompts).
var (
	ScreenCheck   = screenAllowed
	ScreenRequest = requestScreen
)

// Status is where a folder stands for Pintu.
type Status string

const (
	NotAsked Status = "not_asked" // macOS hasn't asked yet (looking would prompt)
	Asking   Status = "asking"    // the prompt is up on the Mac
	Allowed  Status = "allowed"
	Denied   Status = "denied" // turned down (fixable in System Settings)
)

// Folder is one protected folder.
type Folder struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Status Status `json:"status"`
}

// State is what the setup step and Settings show.
type State struct {
	Supported bool     `json:"supported"` // macOS
	Folders   []Folder `json:"folders"`
	FullDisk  bool     `json:"full_disk"` // Full Disk Access: covers every protected place
	Asking    bool     `json:"asking"`    // walking through the prompts now
	// Screen is Screen Recording (screenshots): "allowed", "not_asked" or
	// "denied" (asked, and turned off or not yet turned on in Settings).
	Screen Status `json:"screen"`
}

// Store keeps which folders macOS has asked about, so Pintu only ever
// looks inside a folder (which is cheap and silent then) after that.
type Store interface {
	LoadAsked() (map[string]bool, error)
	SaveAsked(map[string]bool) error
}

// Manager asks for and checks folder access. Create with New.
type Manager struct {
	home  string
	store Store
	// OnSettled, if set, is called once the owner has answered macOS (the
	// prompts Ask walked through, or a switch turned on in System Settings),
	// to bring Pintu's window back in front: macOS hands the focus to
	// whichever app was used before.
	OnSettled func()
	seen      bool // Screen Recording and Full Disk Access, as last seen
	screenAt  time.Time
	screenNow bool
	screenOn  bool
	fullOn    bool

	mu      sync.Mutex
	asked   map[string]bool
	asking  string // the folder whose prompt is up
	walking bool
	cache   State
	cached  time.Time
}

// New returns a Manager for the folders under home.
func New(home string, st Store) *Manager {
	m := &Manager{home: home, store: st, asked: map[string]bool{}}
	if st != nil {
		if a, err := st.LoadAsked(); err == nil && a != nil {
			m.asked = a
		}
	}
	return m
}

// list is the common folders: Desktop, Documents, Downloads, and iCloud
// Drive when it's set up.
func (m *Manager) list() []Folder {
	out := []Folder{
		{ID: "desktop", Name: "Desktop", Path: filepath.Join(m.home, "Desktop")},
		{ID: "documents", Name: "Documents", Path: filepath.Join(m.home, "Documents")},
		{ID: "downloads", Name: "Downloads", Path: filepath.Join(m.home, "Downloads")},
	}
	if icloud := filepath.Join(m.home, "Library", "Mobile Documents", "com~apple~CloudDocs"); exists(icloud) {
		out = append(out, Folder{ID: "icloud", Name: "iCloud Drive", Path: icloud})
	}
	return out
}

// State reports each folder (looking only inside those macOS has asked
// about: that never prompts) and whether Pintu has Full Disk Access.
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !supported {
		return State{}
	}
	if time.Since(m.cached) < 2*time.Second && m.asking == "" && !m.walking {
		return m.cache
	}
	st := State{Supported: true, FullDisk: fullDisk(m.home), Asking: m.walking, Screen: NotAsked}
	// Checking Screen Recording can start a process (see screenAllowed):
	// every few seconds while it's being turned on, otherwise now and then.
	every := 15 * time.Second
	if m.asked["screen"] && !m.screenNow {
		every = 2 * time.Second
	}
	if time.Since(m.screenAt) >= every {
		m.screenNow, m.screenAt = ScreenCheck(), time.Now()
	}
	switch {
	case m.screenNow:
		st.Screen = Allowed
	case m.asked["screen"]:
		st.Screen = Denied
	}
	// Turned on in System Settings since last time: the owner is done there.
	if m.seen && ((st.Screen == Allowed && !m.screenOn) || (st.FullDisk && !m.fullOn)) && m.OnSettled != nil {
		go m.OnSettled()
	}
	m.seen, m.screenOn, m.fullOn = true, st.Screen == Allowed, st.FullDisk
	for _, f := range m.list() {
		switch {
		case f.ID == m.asking:
			f.Status = Asking
		case st.FullDisk:
			f.Status = Allowed
		case !m.asked[f.ID]:
			f.Status = NotAsked
		default:
			f.Status = look(f.Path)
		}
		st.Folders = append(st.Folders, f)
	}
	m.cache, m.cached = st, time.Now()
	return st
}

// Ask walks through the folders (ids, or all of them), one prompt at a
// time: each look waits until the prompt on the Mac is answered (a folder
// macOS has asked about already doesn't prompt again). It returns at once;
// State follows.
func (m *Manager) Ask(ids ...string) {
	m.mu.Lock()
	if !supported || m.walking {
		m.mu.Unlock()
		return
	}
	m.walking = true
	var folders []Folder
	for _, f := range m.list() {
		if len(ids) == 0 || slices.Contains(ids, f.ID) {
			folders = append(folders, f)
		}
	}
	m.mu.Unlock()
	go func() {
		for _, f := range folders {
			m.mu.Lock()
			m.asking = f.ID
			m.mu.Unlock()
			look(f.Path) // the prompt, if macOS hasn't asked yet
			m.mu.Lock()
			m.asking = ""
			m.asked[f.ID] = true
			asked := copyMap(m.asked)
			m.mu.Unlock()
			if m.store != nil {
				m.store.SaveAsked(asked)
			}
		}
		m.mu.Lock()
		m.walking, m.cached = false, time.Time{}
		m.mu.Unlock()
		if m.OnSettled != nil {
			m.OnSettled()
		}
	}()
}

// look lists a folder (one entry): allowed, or denied by macOS.
func look(path string) Status {
	f, err := os.Open(path)
	if err == nil {
		_, err = f.Readdirnames(1)
		f.Close()
	}
	switch {
	case err == nil, errors.Is(err, io.EOF):
		return Allowed
	case errors.Is(err, fs.ErrPermission):
		return Denied
	}
	return Allowed // missing or unreadable for another reason: nothing to grant
}

// fullDisk reports Full Disk Access: reading a file only it allows, which
// never prompts.
func fullDisk(home string) bool {
	f, err := os.Open(filepath.Join(home, "Library", "Application Support", "com.apple.TCC", "TCC.db"))
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// AskScreen asks macOS for Screen Recording: its prompt the first time
// (which adds Pintu to the list in System Settings). The user turns it on
// there; State follows. It reports whether it's allowed already.
func (m *Manager) AskScreen() bool {
	if !supported {
		return false
	}
	ok := ScreenRequest()
	m.mu.Lock()
	m.asked["screen"] = true
	asked := copyMap(m.asked)
	m.cached, m.screenAt = time.Time{}, time.Time{}
	m.mu.Unlock()
	if m.store != nil {
		m.store.SaveAsked(asked)
	}
	return ok
}

// Walking reports whether Ask is going through its prompts (which are
// expected, not a command stuck on one).
func (m *Manager) Walking() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.walking
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func copyMap(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
