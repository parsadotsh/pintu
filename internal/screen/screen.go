// Package screen takes screenshots (macOS): a display, or one window,
// found by its id or by its app's name and title. Pintu must be allowed
// Screen Recording (System Settings → Privacy & Security); window titles
// also need it.
package screen

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Window is an on-screen window.
type Window struct {
	ID     int    `json:"id"`
	App    string `json:"app"`
	Title  string `json:"title"`
	X, Y   int
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Target is what to capture: a window (by ID, or the frontmost window of
// App whose title contains Title), or else a display (1: the main one).
type Target struct {
	Display  int
	App      string
	Title    string
	WindowID int
	Cursor   bool
}

// ErrNotAllowed: Screen Recording isn't allowed for Pintu.
var ErrNotAllowed = errors.New("Screen Recording isn't allowed for Pintu")

// Find picks the window a target names.
func Find(t Target) (Window, error) {
	wins, err := Windows()
	if err != nil {
		return Window{}, err
	}
	if t.WindowID != 0 {
		for _, w := range wins {
			if w.ID == t.WindowID {
				return w, nil
			}
		}
		return Window{}, fmt.Errorf("no window %d on screen (list_windows shows them)", t.WindowID)
	}
	app, title := strings.ToLower(strings.TrimSpace(t.App)), strings.ToLower(strings.TrimSpace(t.Title))
	var apps []string
	for _, w := range wins { // front to back
		if !strings.Contains(strings.ToLower(w.App), app) {
			continue
		}
		if title == "" || strings.Contains(strings.ToLower(w.Title), title) {
			return w, nil
		}
	}
	for _, w := range wins {
		if !slices.Contains(apps, w.App) {
			apps = append(apps, w.App)
		}
	}
	what := fmt.Sprintf("app %q", t.App)
	if title != "" {
		what = fmt.Sprintf("window of %q titled like %q", t.App, t.Title)
	}
	return Window{}, fmt.Errorf("no %s on screen. Apps with windows: %s", what, strings.Join(apps, ", "))
}

// Capture takes the screenshot and returns it as PNG.
func Capture(t Target) ([]byte, string, error) {
	if !supported {
		return nil, "", errors.New("screenshots are macOS-only for now")
	}
	args := []string{"-x", "-t", "png"}
	if t.Cursor {
		args = append(args, "-C")
	}
	what := ""
	if t.WindowID != 0 || t.App != "" {
		w, err := Find(t)
		if err != nil {
			return nil, "", err
		}
		args = append(args, "-o", fmt.Sprintf("-l%d", w.ID))
		what = w.App
		if w.Title != "" {
			what += " — " + w.Title
		}
	} else {
		d := max(t.Display, 1)
		args = append(args, fmt.Sprintf("-D%d", d))
		what = fmt.Sprintf("display %d", d)
	}
	dir, err := os.MkdirTemp("", "pintu-shot-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "shot.png")
	b, err := exec.Command("/usr/sbin/screencapture", append(args, out)...).CombinedOutput()
	if err != nil || !exists(out) {
		msg := strings.TrimSpace(string(b))
		if strings.Contains(msg, "could not create image") || !ScreenAllowed() {
			return nil, "", ErrNotAllowed
		}
		if msg == "" && err != nil {
			msg = err.Error()
		}
		return nil, "", fmt.Errorf("screencapture: %s", msg)
	}
	data, err := os.ReadFile(out)
	return data, what, err
}

func exists(p string) bool { st, err := os.Stat(p); return err == nil && st.Size() > 0 }
