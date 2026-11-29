package localauth

import "testing"

// The prompt itself needs a person; this only checks the bridge loads and
// answers the availability question without crashing.
func TestAvailable(t *testing.T) {
	ok, why := Available()
	t.Logf("available=%v reason=%q", ok, why)
}
