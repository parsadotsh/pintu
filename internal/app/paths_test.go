package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPaths(t *testing.T) {
	cfg := t.TempDir()
	dir := defaultDataDir(cfg)
	if want := filepath.Join(cfg, "Pintu"); dir != want {
		t.Fatalf("new install: %s, want %s", dir, want)
	}
	if got := dbPath(dir); got != filepath.Join(dir, "pintu.db") {
		t.Errorf("new install: database %s", got)
	}
	if got := keychainService(dir); got != "Pintu" {
		t.Errorf("new install: keychain service %s", got)
	}

	// An installation from before the rename stays where it is.
	old := filepath.Join(cfg, "session-gate")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := defaultDataDir(cfg); got != dir {
		t.Errorf("an empty old folder counts: %s", got)
	}
	if err := os.WriteFile(filepath.Join(old, "session-gate.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := defaultDataDir(cfg); got != old {
		t.Errorf("old install: %s, want %s", got, old)
	}
	if got := dbPath(old); got != filepath.Join(old, "session-gate.db") {
		t.Errorf("old install: database %s", got)
	}
	if got := logPath(old); got != filepath.Join(old, "session-gate.log") {
		t.Errorf("old install: log %s", got)
	}
	if got := keychainService(old); got != "session-gate" {
		t.Errorf("old install: keychain service %s", got)
	}
}
