package app

import (
	"fmt"
	"regexp"
	"testing"
)

func TestInstanceID(t *testing.T) {
	if got := instanceID(DefaultDataDir()); got != BundleID {
		t.Errorf("the usual data folder: %q", got)
	}
	name := regexp.MustCompile(`^([A-Za-z_-][A-Za-z0-9_-]*\.)+[A-Za-z_-][A-Za-z0-9_-]*$`) // a D-Bus name
	for i := range 50 {
		if got := instanceID(fmt.Sprintf("/tmp/pintu-%d", i)); !name.MatchString(got) {
			t.Errorf("%q", got)
		}
	}
}
