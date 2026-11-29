package totp

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/parsadotsh/session-gate/internal/store"
)

func TestAuthenticatorLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	keys := store.Keys{Master: store.NewKey(), TailscaleState: store.NewKey()}
	db, err := store.Open(path, keys)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	clock := func() time.Time { return now }
	a := NewAuthenticator(db, clock)

	if a.Enrolled() {
		t.Fatal("enrolled before setup")
	}
	if ok, _ := a.Verify("123456"); ok {
		t.Fatal("verified without enrolment")
	}
	if err := a.ConfirmEnrollment("123456"); !errors.Is(err, ErrNoEnrollment) {
		t.Fatalf("confirm without begin: %v", err)
	}

	secret := a.BeginEnrollment()
	if err := a.ConfirmEnrollment("000000"); !errors.Is(err, ErrWrongCode) {
		t.Fatalf("wrong confirm code: %v", err)
	}
	if a.Enrolled() {
		t.Fatal("enrolled before confirmation")
	}
	enrolCode := CodeAt(secret, StepAt(now))
	if err := a.ConfirmEnrollment(enrolCode); err != nil {
		t.Fatal(err)
	}
	if !a.Enrolled() {
		t.Fatal("not enrolled after confirmation")
	}
	// The code used to confirm enrolment can't be reused.
	if ok, _ := a.Verify(enrolCode); ok {
		t.Fatal("enrolment code reusable")
	}

	now = now.Add(Step)
	code := CodeAt(secret, StepAt(now))
	if ok, err := a.Verify(code); !ok || err != nil {
		t.Fatalf("valid code: %v %v", ok, err)
	}

	// Replay protection survives a restart.
	db.Close()
	db2, err := store.Open(path, keys)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	a2 := NewAuthenticator(db2, clock)
	if ok, _ := a2.Verify(code); ok {
		t.Fatal("code replayed after restart")
	}

	if err := a2.Remove(); err != nil || a2.Enrolled() {
		t.Fatal("remove failed")
	}
}
