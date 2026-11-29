package totp

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

var rfcSecret = []byte("12345678901234567890")

// RFC 6238 Appendix B (SHA-1), truncated to 6 digits.
func TestRFC6238Vectors(t *testing.T) {
	for _, tc := range []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	} {
		if got := CodeAt(rfcSecret, StepAt(time.Unix(tc.unix, 0))); got != tc.want {
			t.Errorf("T=%d: got %s want %s", tc.unix, got, tc.want)
		}
	}
}

func TestVerifyWindow(t *testing.T) {
	now := time.Unix(1234567890, 0)
	cur := StepAt(now)
	for _, d := range []int64{-1, 0} {
		code := CodeAt(rfcSecret, cur+d)
		if s, ok := Verify(rfcSecret, code, now, 0); !ok || s != cur+d {
			t.Errorf("offset %d: ok=%v step=%d", d, ok, s)
		}
	}
	// Two steps old, or from the future: rejected.
	for _, d := range []int64{-2, 1, 2} {
		if _, ok := Verify(rfcSecret, CodeAt(rfcSecret, cur+d), now, 0); ok {
			t.Errorf("offset %d accepted", d)
		}
	}
}

func TestVerifyRejectsReplay(t *testing.T) {
	now := time.Unix(1234567890, 0)
	code := CodeAt(rfcSecret, StepAt(now))
	s, ok := Verify(rfcSecret, code, now, 0)
	if !ok {
		t.Fatal("first use rejected")
	}
	if _, ok := Verify(rfcSecret, code, now, s); ok {
		t.Fatal("replay accepted")
	}
	// An older code (previous step) must also be rejected after a newer one was used.
	if _, ok := Verify(rfcSecret, CodeAt(rfcSecret, s-1), now, s); ok {
		t.Fatal("older code accepted after newer one")
	}
	// A code spoken just before the step changed is still accepted.
	if _, ok := Verify(rfcSecret, CodeAt(rfcSecret, s+1), now.Add(2*Step), s); !ok {
		t.Fatal("previous-step code rejected")
	}
	// The next step's code is fine once it is current.
	if _, ok := Verify(rfcSecret, CodeAt(rfcSecret, s+1), now.Add(Step), s); !ok {
		t.Fatal("next code rejected")
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"123456": "123456", "123 456": "123456", "123-456": "123456", " 123456\t": "123456"} {
		if got, ok := Normalize(in); !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "12345", "1234567", "12345a", "١٢٣٤٥٦"} {
		if _, ok := Normalize(bad); ok {
			t.Errorf("Normalize(%q) accepted", bad)
		}
	}
}

func TestURI(t *testing.T) {
	u, err := url.Parse(URI(rfcSecret, "Session Gate", "owner"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" || !strings.HasPrefix(u.Path, "/Session Gate:owner") {
		t.Fatalf("bad URI %v", u)
	}
	if u.Query().Get("secret") != "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" {
		t.Fatalf("bad secret %q", u.Query().Get("secret"))
	}
}
