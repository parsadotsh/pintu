package update

import (
	"crypto/sha1"
	_ "embed"
	"encoding/pem"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// The certificate Mac releases are signed with (scripts/signing). It is
// self-signed, so it says nothing about who made it; what counts is that it
// stays the same. macOS keeps Pintu's privacy permissions for "this
// identifier, signed with this certificate", so an update signed with
// another one would lose them, and isn't installed.
//
//go:embed signing.pem
var signingCert []byte

const bundleID = "computer.pintu.app"

// requirement is what macOS remembers a release by, in its own language for
// code signatures.
func requirement(id string, cert []byte) (string, error) {
	b, _ := pem.Decode(cert)
	if b == nil {
		return "", errors.New("no signing certificate")
	}
	// (That language names certificates by their SHA-1.)
	return fmt.Sprintf(`identifier "%s" and certificate leaf = H"%x"`, id, sha1.Sum(b.Bytes)), nil
}

// checkSignature reports whether app is intact and signed with Pintu's
// certificate. Only Mac apps are signed.
func checkSignature(app string) error { return checkSignedAs(app, bundleID, signingCert) }

func checkSignedAs(app, id string, cert []byte) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	req, err := requirement(id, cert)
	if err != nil {
		return err
	}
	out, err := exec.Command("/usr/bin/codesign", "--verify", "--deep", "--strict", "--all-architectures", "-R="+req, app).CombinedOutput()
	if err != nil {
		return fmt.Errorf("it isn't signed with Pintu's certificate: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
