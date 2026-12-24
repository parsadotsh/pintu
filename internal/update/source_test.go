package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

func trustedForTest(t *testing.T) root.TrustedMaterial {
	t.Helper()
	tr, err := root.NewTrustedRootFromPath("testdata/trusted_root.json")
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// The real record of Pintu 0.1.0, and what mustn't pass for it.
func TestVerifyAttestation(t *testing.T) {
	raw, err := os.ReadFile("testdata/v0.1.0.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	tr := trustedForTest(t)
	files, err := verifyAttestation(raw, "v0.1.0", tr)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(files["Pintu.zip"]); got != "9f8a9919a4b72f170065981fd9e160dbf27cc195bd93cde4acde27300e04099d" {
		t.Errorf("Pintu.zip = %s", got)
	}
	// An old release's record can't vouch for a newer version.
	if _, err := verifyAttestation(raw, "v0.2.0", tr); err == nil {
		t.Error("the record of v0.1.0 passed for v0.2.0")
	}
	// Any change to the signed statement breaks it.
	i := bytes.Index(raw, []byte(`"payload": "`)) + len(`"payload": "`) + 200
	bad := bytes.Clone(raw)
	if bad[i] == 'A' {
		bad[i] = 'B'
	} else {
		bad[i] = 'A'
	}
	if _, err := verifyAttestation(bad, "v0.1.0", tr); err == nil {
		t.Error("an altered record passed")
	}
	for _, junk := range []string{"", "{}", "not json"} {
		if _, err := verifyAttestation([]byte(junk), "v0.1.0", tr); err == nil {
			t.Errorf("%q passed", junk)
		}
	}
}

// server is a pretend GitHub with one release.
func server(t *testing.T, tag string, files map[string]string) *source {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			http.Redirect(w, r, "/releases/tag/"+tag, http.StatusFound)
			return
		}
		name, ok := strings.CutPrefix(r.URL.Path, "/releases/download/"+tag+"/")
		if body, found := files[name]; ok && found {
			w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return &source{base: srv.URL, client: srv.Client(),
		trusted: func() (root.TrustedMaterial, error) { return nil, nil },
		verify: func(raw []byte, tag string, _ root.TrustedMaterial) (map[string][]byte, error) {
			sum := sha256.Sum256([]byte("new pintu"))
			return map[string][]byte{"pintu-linux-amd64": sum[:]}, nil
		}}
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	req := updater.CheckRequest{CurrentVersion: "0.9.0", Platform: "linux", Arch: "amd64"}
	record := map[string]string{attestationFile: "{}", "pintu-linux-amd64": "new pintu"}

	s := server(t, "v0.10.0", record)
	rel, err := s.Check(ctx, req)
	if err != nil || rel == nil || rel.Version != "0.10.0" {
		t.Fatalf("0.9.0 → 0.10.0: %v, %v", rel, err)
	}
	var got bytes.Buffer
	if err := s.Download(ctx, rel, &got, func(int64, int64) {}); err != nil || got.String() != "new pintu" {
		t.Fatalf("download: %q, %v", got.String(), err)
	}

	for _, tag := range []string{"v0.9.0", "v0.8.9"} { // the same, and never backwards
		if rel, err := server(t, tag, record).Check(ctx, req); rel != nil || err != nil {
			t.Errorf("%s: %v, %v", tag, rel, err)
		}
	}
	for _, tag := range []string{"nightly", "v1.0", "v1.0.0-rc.1", "v01.0.0"} {
		if rel, err := server(t, tag, record).Check(ctx, req); rel != nil || err == nil {
			t.Errorf("%s: %v, %v", tag, rel, err)
		}
	}
	// No build record, or one that doesn't cover this system's file.
	if rel, err := server(t, "v1.0.0", nil).Check(ctx, req); rel != nil || err == nil {
		t.Errorf("no record: %v, %v", rel, err)
	}
	if rel, err := server(t, "v1.0.0", record).Check(ctx, updater.CheckRequest{CurrentVersion: "0.9.0", Platform: "linux", Arch: "arm64"}); rel != nil || err == nil {
		t.Errorf("not covered: %v, %v", rel, err)
	}
}

func TestDownloadStalls(t *testing.T) {
	old := stall
	stall = 100 * time.Millisecond
	defer func() { stall = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("half"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	s := &source{base: srv.URL, client: srv.Client()}
	err := s.Download(context.Background(), &updater.Release{Version: "1.0.0"}, &bytes.Buffer{}, nil)
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("got %v", err)
	}
}

// TestReleaseSigned checks the app in a release about to be published the way
// an installed Pintu will, on a Mac (.github/workflows/release.yml).
func TestReleaseSigned(t *testing.T) {
	app := os.Getenv("PINTU_RELEASE_APP")
	if app == "" {
		t.Skip("only for a release")
	}
	if err := checkSignature(app); err != nil {
		t.Fatal(err)
	}
}

// TestReleaseFiles checks a release about to be published the way an
// installed Pintu will (.github/workflows/release.yml).
func TestReleaseFiles(t *testing.T) {
	dir, tag := os.Getenv("PINTU_RELEASE_DIR"), os.Getenv("PINTU_RELEASE_TAG")
	if dir == "" {
		t.Skip("only for a release")
	}
	raw, err := os.ReadFile(filepath.Join(dir, attestationFile))
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := sigstoreRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files, err := verifyAttestation(raw, tag, trusted)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Pintu.zip", "pintu-linux-amd64", "pintu-linux-arm64"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(b); !bytes.Equal(sum[:], files[name]) {
			t.Errorf("%s is %x, the build record says %x", name, sum, files[name])
		}
	}
}
