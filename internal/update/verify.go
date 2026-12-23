package update

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// What a release's attestation must say: GitHub Actions built it, in this
// repository, with the release workflow, from the tag of that version. The
// owner's number is checked too, since a GitHub name can change hands.
const (
	issuer        = "https://token.actions.githubusercontent.com"
	workflow      = Repo + "/.github/workflows/release.yml"
	ownerID       = "5086419"
	provenanceV1  = "https://slsa.dev/provenance/v1"
	inTotoPayload = "https://in-toto.io/Statement/v1"
)

// verifyAttestation checks a release's signed build record (a Sigstore
// bundle) and returns the SHA-256 of every file it covers, by name.
func verifyAttestation(raw []byte, tag string, trusted root.TrustedMaterial) (map[string][]byte, error) {
	b := &bundle.Bundle{}
	if err := b.UnmarshalJSON(raw); err != nil {
		return nil, fmt.Errorf("reading the attestation: %w", err)
	}
	san, err := verify.NewSANMatcher(workflow+"@refs/tags/"+tag, "")
	if err != nil {
		return nil, err
	}
	iss, err := verify.NewIssuerMatcher(issuer, "")
	if err != nil {
		return nil, err
	}
	id, err := verify.NewCertificateIdentity(san, iss, certificate.Extensions{
		SourceRepositoryURI:             Repo,
		SourceRepositoryRef:             "refs/tags/" + tag,
		SourceRepositoryOwnerIdentifier: ownerID,
	})
	if err != nil {
		return nil, err
	}
	v, err := verify.NewVerifier(trusted, verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		return nil, err
	}
	// Without an artifact: the file isn't downloaded yet. Its hash has to
	// match the one returned here (the installer checks it).
	res, err := v.Verify(b, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithCertificateIdentity(id)))
	if err != nil {
		return nil, fmt.Errorf("the attestation doesn't check out: %w", err)
	}
	st := res.Statement
	if st == nil || st.GetType() != inTotoPayload || st.GetPredicateType() != provenanceV1 {
		return nil, errors.New("the attestation isn't a build record")
	}
	files := map[string][]byte{}
	for _, s := range st.GetSubject() {
		sum, err := hex.DecodeString(s.GetDigest()["sha256"])
		if err != nil || len(sum) != 32 {
			return nil, fmt.Errorf("the attestation has no SHA-256 for %q", s.GetName())
		}
		if old, dup := files[s.GetName()]; dup && !strings.EqualFold(hex.EncodeToString(old), hex.EncodeToString(sum)) {
			return nil, fmt.Errorf("the attestation names %q twice", s.GetName())
		}
		files[s.GetName()] = sum
	}
	return files, nil
}

// sigstoreRoot fetches Sigstore's current keys (through TUF, starting from
// the root built into sigstore-go, so a new key needs no new Pintu). cache
// keeps them between checks.
func sigstoreRoot(cache string) (root.TrustedMaterial, error) {
	return root.FetchTrustedRootWithOptions(tuf.DefaultOptions().WithCachePath(cache))
}
