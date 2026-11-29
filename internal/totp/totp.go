// Package totp implements RFC 6238 time-based one-time passwords
// (HMAC-SHA1, 30-second steps, 6 digits — what every authenticator app
// supports) with replay protection.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	Step   = 30 * time.Second
	Digits = 6
	// Lookback is how many steps before the current one are still accepted.
	// It covers the time between reading a code and Claude submitting it
	// (e.g. saying it in a voice chat). Future steps are never accepted.
	Lookback = 1
)

// NewSecret returns a new random 160-bit secret (the RFC 4226 recommendation).
func NewSecret() []byte {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// EncodeSecret returns the base32 form authenticator apps expect.
func EncodeSecret(secret []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
}

// URI returns an otpauth:// URI for enrolment via QR code.
func URI(secret []byte, issuer, account string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", EncodeSecret(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(Digits))
	q.Set("period", fmt.Sprint(int(Step/time.Second)))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// StepAt returns the time step containing t.
func StepAt(t time.Time) int64 { return t.Unix() / int64(Step/time.Second) }

// CodeAt returns the code for time step s.
func CodeAt(secret []byte, s int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(s))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", Digits, v%1_000_000)
}

// Normalize strips spaces and dashes a user (or Claude) may have added and
// reports whether what remains looks like a code.
func Normalize(code string) (string, bool) {
	code = strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, code)
	if len(code) != Digits {
		return "", false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return code, true
}

// Verify checks code at time now. Steps at or before lastStep are rejected
// (each code works once). On success it returns the matched step, which the
// caller must persist as the new lastStep.
func Verify(secret []byte, code string, now time.Time, lastStep int64) (int64, bool) {
	code, ok := Normalize(code)
	if !ok {
		return 0, false
	}
	cur := StepAt(now)
	matched, found := int64(0), 0
	for s := cur - Lookback; s <= cur; s++ {
		// Compare every candidate (no early exit) to keep timing uniform.
		eq := subtle.ConstantTimeCompare([]byte(CodeAt(secret, s)), []byte(code))
		if eq == 1 && s > lastStep && found == 0 {
			matched, found = s, 1
		}
	}
	return matched, found == 1
}
