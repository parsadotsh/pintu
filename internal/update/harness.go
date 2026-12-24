//go:build harness

package update

import (
	"encoding/hex"
	"encoding/json"
	"net/http"

	"github.com/sigstore/sigstore-go/pkg/root"
)

// UseTestServer takes releases from a test server instead of GitHub. Its
// "build record" is plain JSON: file names and their sha256. Its apps have
// their own identifier and certificate.
func UseTestServer(base, id string, cert []byte) {
	testSigned = func(app string) error { return checkSignedAs(app, id, cert) }
	testSource = func() *source {
		return &source{
			base: base, client: http.DefaultClient,
			trusted: func() (root.TrustedMaterial, error) { return nil, nil },
			verify: func(raw []byte, _ string, _ root.TrustedMaterial) (map[string][]byte, error) {
				var sums map[string]string
				if err := json.Unmarshal(raw, &sums); err != nil {
					return nil, err
				}
				out := map[string][]byte{}
				for f, s := range sums {
					out[f], _ = hex.DecodeString(s)
				}
				return out, nil
			},
		}
	}
}
