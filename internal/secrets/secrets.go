// Package secrets stores the few long-lived secrets Pintu needs.
//
// The production backend is the OS keychain (macOS Keychain, Windows
// Credential Manager, and on Linux whatever provides the Secret Service: KWallet,
// GNOME Keyring, KeePassXC, …) via zalando/go-keyring.
//
// macOS caveat: go-keyring drives the keychain through /usr/bin/security, so
// items' access control lists trust that tool, and any process running as
// the same user can read them without a prompt. See docs/architecture.md §9.
package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/zalando/go-keyring"
)

// Names of the secrets Pintu keeps.
const (
	MasterKey         = "master-key"              // encrypts the database
	ConnectorKey      = "connector-key"           // Claude.ai connector credential
	VAPIDPrivateKey   = "vapid-private-key"       // no longer used (Web Push was removed); deleted on reset
	TailscaleStateKey = "tailscale-state-key"     // encrypts Tailscale node state
	CloudflareToken   = "cloudflare-tunnel-token" // runs the owner's Cloudflare Tunnel
)

// All lists every secret name, for reset.
var All = []string{MasterKey, ConnectorKey, VAPIDPrivateKey, TailscaleStateKey, CloudflareToken}

// ErrNotFound is returned by Get when a secret does not exist.
var ErrNotFound = errors.New("secret not found")

// Store is a minimal secret store.
type Store interface {
	Get(name string) (string, error)
	Set(name, value string) error
	Delete(name string) error
	// Describe says where secrets live, for diagnostics.
	Describe() string
}

// GetOrCreate returns the named secret, generating and storing it first if
// it does not exist yet.
func GetOrCreate(s Store, name string, generate func() (string, error)) (value string, created bool, err error) {
	v, err := s.Get(name)
	if err == nil {
		return v, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return "", false, err
	}
	if v, err = generate(); err != nil {
		return "", false, err
	}
	if err := s.Set(name, v); err != nil {
		return "", false, err
	}
	return v, true, nil
}

// Keychain returns the OS keychain backend. Items are stored under the
// given service name.
func Keychain(service string) Store { return keychain{service: service} }

type keychain struct{ service string }

func (k keychain) Get(name string) (string, error) {
	if err := wake(); err != nil {
		return "", err
	}
	v, err := keyring.Get(k.service, name)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", explain(fmt.Errorf("reading %q from "+place+": %w", name, err))
	}
	return v, nil
}

func (k keychain) Set(name, value string) error {
	if err := wake(); err != nil {
		return err
	}
	if err := keyring.Set(k.service, name, value); err != nil {
		return explain(fmt.Errorf("saving %q to "+place+": %w", name, err))
	}
	return nil
}

func (k keychain) Delete(name string) error {
	if err := wake(); err != nil {
		return err
	}
	err := keyring.Delete(k.service, name)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

func (k keychain) Describe() string { return fmt.Sprintf("%s (service %q)", place, k.service) }

// File returns a backend that keeps secrets in a JSON file readable only by
// the owner. It is for development and headless testing only: anyone who can
// read the file has every secret.
func File(path string) (Store, error) {
	f := &fileStore{path: path, m: map[string]string{}}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &f.m); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, err)
		}
	}
	return f, nil
}

type fileStore struct {
	mu   sync.Mutex
	path string
	m    map[string]string
}

func (f *fileStore) Get(name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[name]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (f *fileStore) Set(name, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[name] = value
	return f.saveLocked()
}

func (f *fileStore) Delete(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, name)
	return f.saveLocked()
}

func (f *fileStore) saveLocked() error {
	b, err := json.MarshalIndent(f.m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

func (f *fileStore) Describe() string { return "plaintext file " + f.path + " (development only)" }

// Memory returns an in-memory backend for tests.
func Memory() Store { return &memStore{m: map[string]string{}} }

type memStore struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memStore) Get(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[name]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (s *memStore) Set(name, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[name] = value
	return nil
}

func (s *memStore) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
	return nil
}

func (s *memStore) Describe() string { return "memory" }
