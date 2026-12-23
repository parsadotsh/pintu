// Package update finds new versions of Pintu, checks where they came from,
// and has Wails's updater install them.
//
// A release is trusted for one reason: a build record signed through
// Sigstore says that GitHub Actions built exactly that file, in Pintu's
// repository, from the tag of that version (docs/architecture.md, "Updates").
// There is no update key to keep safe, and a file swapped on the way, or in
// the release itself, is refused.
package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/wailsapp/wails/v3/pkg/updater"
	"golang.org/x/mod/semver"
)

// Repo is where Pintu's releases are.
const Repo = "https://github.com/parsadotsh/pintu"

// attestationFile is the release's signed build record.
const attestationFile = "pintu.sigstore.json"

const (
	maxAttestation = 4 << 20
	maxDownload    = 500 << 20
)

// source is the updater's release source: the latest GitHub release.
type source struct {
	base    string // Repo, or a test server
	client  *http.Client
	trusted func() (root.TrustedMaterial, error)
	verify  func(raw []byte, tag string, trusted root.TrustedMaterial) (map[string][]byte, error)
	// progress follows the download of the release's file.
	progress func(written, total int64)
}

func newSource(cache string) *source {
	return &source{
		base: Repo,
		client: &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			TLSHandshakeTimeout:   20 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ForceAttemptHTTP2:     true,
		}},
		trusted: func() (root.TrustedMaterial, error) { return sigstoreRoot(cache) },
		verify:  verifyAttestation,
	}
}

// Name identifies the source in the updater's events.
func (s *source) Name() string { return "github" }

// fileFor is the file that replaces an installed Pintu, "" if releases have
// none for that system.
func fileFor(goos, goarch string) string {
	switch goos + "/" + goarch {
	case "darwin/arm64", "darwin/amd64":
		return "Pintu.zip" // universal
	case "windows/amd64":
		return "pintu-windows-amd64.exe"
	case "linux/amd64", "linux/arm64":
		return "pintu-linux-" + goarch
	}
	return ""
}

var releaseTag = regexp.MustCompile(`^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// latest is the newest release's tag. GitHub answers /releases/latest with a
// redirect to it; unlike its API, that has no hourly limit per address.
func (s *source) latest(ctx context.Context) (string, error) {
	c := *s.client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.base+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	_, tag, ok := strings.Cut(resp.Header.Get("Location"), "/releases/tag/")
	if resp.StatusCode/100 != 3 || !ok || !releaseTag.MatchString(tag) {
		return "", fmt.Errorf("GitHub didn't name the latest release (%s)", resp.Status)
	}
	return tag, nil
}

// Check returns the latest release if it is newer than the running version
// and its build record checks out.
func (s *source) Check(ctx context.Context, req updater.CheckRequest) (*updater.Release, error) {
	tag, err := s.latest(ctx)
	if err != nil {
		return nil, err
	}
	// Only ever forward.
	if semver.Compare(tag, "v"+strings.TrimPrefix(req.CurrentVersion, "v")) <= 0 {
		return nil, nil
	}
	file := fileFor(req.Platform, req.Arch)
	if file == "" {
		return nil, fmt.Errorf("there are no releases for %s/%s", req.Platform, req.Arch)
	}
	var raw strings.Builder
	if err := s.get(ctx, tag, attestationFile, &raw, maxAttestation, nil); err != nil {
		return nil, fmt.Errorf("getting the build record of %s: %w", tag, err)
	}
	trusted, err := s.trusted()
	if err != nil {
		return nil, fmt.Errorf("getting Sigstore's keys: %w", err)
	}
	files, err := s.verify([]byte(raw.String()), tag, trusted)
	if err != nil {
		return nil, err
	}
	sum := files[file]
	if sum == nil {
		return nil, fmt.Errorf("the build record of %s doesn't cover %s", tag, file)
	}
	return &updater.Release{
		Version:      strings.TrimPrefix(tag, "v"),
		Artifact:     updater.Artifact{Filename: file, Platform: req.Platform, Arch: req.Arch},
		Verification: &updater.Verification{DigestAlgo: "sha256", Digest: sum},
	}, nil
}

// Download streams the release's file. The updater hashes it on the way and
// refuses it unless it is the one in the build record.
func (s *source) Download(ctx context.Context, r *updater.Release, dst io.Writer, onProgress func(written, total int64)) error {
	return s.get(ctx, "v"+r.Version, r.Artifact.Filename, dst, maxDownload, func(written, total int64) {
		if onProgress != nil {
			onProgress(written, total)
		}
		if s.progress != nil {
			s.progress(written, total)
		}
	})
}

// stall is how long a download may go without a byte before it's given up.
var stall = 60 * time.Second

func (s *source) get(ctx context.Context, tag, file string, dst io.Writer, limit int64, onProgress func(written, total int64)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(stall, func() { cancel(errors.New("the download stalled")) })
	defer idle.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/releases/download/"+tag+"/"+file, nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return because(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", file, resp.Status)
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("%s is too large (%d bytes)", file, resp.ContentLength)
	}
	var written int64
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			idle.Reset(stall)
			if written += int64(n); written > limit {
				return fmt.Errorf("%s is too large", file)
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return err
			}
			if onProgress != nil {
				onProgress(written, resp.ContentLength)
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return because(ctx, rerr)
		}
	}
}

// because prefers the reason a request was cancelled to "context canceled".
func because(ctx context.Context, err error) error {
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
		return c
	}
	return err
}

// Supported reports whether releases exist for this system.
func Supported() bool { return fileFor(runtime.GOOS, runtime.GOARCH) != "" }
