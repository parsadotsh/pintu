package totp

import (
	"errors"
	"sync"
	"time"

	"github.com/parsadotsh/session-gate/internal/store"
)

const settingKey = "totp"

type state struct {
	Secret     []byte    `json:"secret"`
	LastStep   int64     `json:"last_step"`
	EnrolledAt time.Time `json:"enrolled_at"`
}

// Authenticator is the owner's enrolled authenticator app, persisted in the
// encrypted store. It is independent of passkeys and Touch ID: all can be
// set up at once.
type Authenticator struct {
	db  *store.DB
	now func() time.Time

	mu      sync.Mutex
	pending []byte // secret shown for enrolment, not yet confirmed
	pendExp time.Time
}

// NewAuthenticator returns the authenticator backed by db.
func NewAuthenticator(db *store.DB, now func() time.Time) *Authenticator {
	if now == nil {
		now = time.Now
	}
	return &Authenticator{db: db, now: now}
}

func (a *Authenticator) load() (state, bool, error) {
	var st state
	err := a.db.Get(store.KindSetting, settingKey, &st)
	if errors.Is(err, store.ErrNotFound) {
		return st, false, nil
	}
	return st, err == nil, err
}

// Enrolled reports whether an authenticator app is set up.
func (a *Authenticator) Enrolled() bool {
	_, ok, _ := a.load()
	return ok
}

// EnrolledAt returns when the authenticator was set up (zero if not).
func (a *Authenticator) EnrolledAt() time.Time {
	st, _, _ := a.load()
	return st.EnrolledAt
}

// Verify checks a code. Each time step is accepted at most once, across
// restarts.
func (a *Authenticator) Verify(code string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, ok, err := a.load()
	if err != nil || !ok {
		return false, err
	}
	step, valid := Verify(st.Secret, code, a.now(), st.LastStep)
	if !valid {
		return false, nil
	}
	st.LastStep = step
	if err := a.db.Put(store.KindSetting, settingKey, st); err != nil {
		// Without recording the step the code could be replayed: fail closed.
		return false, err
	}
	return true, nil
}

// BeginEnrollment creates a new secret to show to the owner. It replaces
// the current one only once confirmed with ConfirmEnrollment.
func (a *Authenticator) BeginEnrollment() (secret []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending = NewSecret()
	a.pendExp = a.now().Add(10 * time.Minute)
	return a.pending
}

// ErrNoEnrollment means there is no enrolment in progress.
var ErrNoEnrollment = errors.New("no authenticator setup in progress; start again")

// ErrWrongCode means the confirmation code did not match.
var ErrWrongCode = errors.New("that code doesn't match; check the time on your phone and try the current code")

// ConfirmEnrollment completes enrolment with a code from the new secret.
func (a *Authenticator) ConfirmEnrollment(code string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil || a.now().After(a.pendExp) {
		return ErrNoEnrollment
	}
	step, ok := Verify(a.pending, code, a.now(), 0)
	if !ok {
		return ErrWrongCode
	}
	st := state{Secret: a.pending, LastStep: step, EnrolledAt: a.now()}
	if err := a.db.Put(store.KindSetting, settingKey, st); err != nil {
		return err
	}
	a.pending = nil
	return nil
}

// Remove deletes the enrolled authenticator.
func (a *Authenticator) Remove() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.db.Delete(store.KindSetting, settingKey)
}
