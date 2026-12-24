package screen

import (
	"strings"
	"testing"
)

// Listing windows reads the window server's list (no capture, no prompt).
func TestWindows(t *testing.T) {
	if !Supported || WholeScreenOnly {
		t.Skip("windows can't be listed here")
	}
	wins, err := Windows()
	if err != nil {
		t.Fatal(err)
	}
	if len(wins) == 0 {
		t.Skip("no windows on screen (a headless session)")
	}
	w := wins[0]
	if w.ID == 0 || w.App == "" || w.Width < 40 {
		t.Fatalf("first window: %+v", w)
	}
	if _, err := Find(Target{App: "no-such-app-xyz"}); err == nil || !strings.Contains(err.Error(), "Apps with windows:") {
		t.Fatalf("unknown app: %v", err)
	}
	if got, err := Find(Target{WindowID: w.ID}); err != nil || got.ID != w.ID {
		t.Fatalf("by id: %+v %v", got, err)
	}
	if got, err := Find(Target{App: strings.ToUpper(w.App)}); err != nil || got.App != w.App {
		t.Fatalf("by app: %+v %v", got, err)
	}
}
