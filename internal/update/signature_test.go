package update

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/updater"
)

func TestSigningCertificate(t *testing.T) {
	b, rest := pem.Decode(signingCert)
	if b == nil || b.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) != 0 {
		t.Fatal("signing.pem has to be one certificate, and nothing else")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(c.NotAfter); left < 5*365*24*time.Hour {
		t.Errorf("the signing certificate runs out in %v", left)
	}
	// Installed copies, and macOS, know Pintu by exactly this. Changing it
	// costs everyone their permissions, and updates stop reaching them.
	want := `identifier "computer.pintu.app" and certificate leaf = H"88f3478f19ee0141798b3afa7797fab5f0729f70"`
	if got, err := requirement(bundleID, signingCert); err != nil || got != want {
		t.Errorf("requirement = %s, %v", got, err)
	}
}

func TestAdHocAppIsRefused(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only Mac apps are signed")
	}
	app := filepath.Join(t.TempDir(), "Pintu")
	b, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if checkSignature(app) == nil {
		t.Error("Apple's program passes as Pintu")
	}
	if out, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", "--identifier", bundleID, app).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if checkSignature(app) == nil {
		t.Error("an app without the certificate passes as Pintu")
	}
}

func TestOtherCertificateIsRefused(t *testing.T) {
	staged := filepath.Join(t.TempDir(), "wails-update-1", "Pintu.app")
	if err := os.MkdirAll(staged, 0o755); err != nil {
		t.Fatal(err)
	}
	st := &memStore{}
	e := &fakeEngine{rel: &updater.Release{Version: "0.3.0"}, restarted: make(chan struct{}), staged: staged}
	m := manager(t, st, "v0.2.0", e)
	m.signed = func(app string) error {
		if app != staged {
			t.Errorf("checked %q", app)
		}
		return errors.New("another certificate")
	}
	if err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "refused", func() bool { s := m.State(); return s.Phase == Available && s.Error != "" })
	select {
	case <-e.restarted:
		t.Error("it was installed")
	default:
	}
	if _, err := os.Stat(filepath.Dir(staged)); !errors.Is(err, os.ErrNotExist) {
		t.Error("the refused download is still there")
	}
	if st.s.Pending != "" {
		t.Error("a refused update is pending")
	}
}
