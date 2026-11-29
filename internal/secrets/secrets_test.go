package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGetOrCreate(t *testing.T) {
	s := Memory()
	calls := 0
	gen := func() (string, error) { calls++; return "v1", nil }
	v, created, err := GetOrCreate(s, "k", gen)
	if err != nil || !created || v != "v1" {
		t.Fatalf("first: %q %v %v", v, created, err)
	}
	v, created, err = GetOrCreate(s, "k", gen)
	if err != nil || created || v != "v1" || calls != 1 {
		t.Fatalf("second: %q %v %v calls=%d", v, created, err, calls)
	}
}

func TestGetOrCreateDoesNotOverwriteOnReadError(t *testing.T) {
	s := failingStore{}
	_, _, err := GetOrCreate(s, "k", func() (string, error) {
		t.Fatal("generator must not run when the store can't be read")
		return "", nil
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

type failingStore struct{ Store }

func (failingStore) Get(string) (string, error) { return "", errors.New("locked") }

func TestFileStore(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "secrets.json")
	s, err := File(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing: %v", err)
	}
	if err := s.Set("a", "1"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	s2, _ := File(p)
	if v, err := s2.Get("a"); err != nil || v != "1" {
		t.Fatalf("reload: %q %v", v, err)
	}
	s2.Delete("a")
	s3, _ := File(p)
	if _, err := s3.Get("a"); !errors.Is(err, ErrNotFound) {
		t.Fatal("delete not persisted")
	}
}
