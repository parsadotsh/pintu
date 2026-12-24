package gate

import (
	"context"
	"errors"
	"fmt"
	"github.com/parsadotsh/pintu/internal/localauth"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

type memPersister struct {
	mu      sync.Mutex
	saved   map[string]SessionRecord
	saves   int
	failing bool
}

func (m *memPersister) SaveSession(r SessionRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failing {
		return errors.New("disk full")
	}
	m.saves++
	m.saved[r.ID] = r
	return nil
}

func (m *memPersister) DeleteSession(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.saved, id)
	return nil
}

var (
	claude  = App{ID: "grant_claude", Name: "Claude"}
	chatgpt = App{ID: "grant_chatgpt", Name: "ChatGPT"}
)

func setup(t *testing.T) (*Gate, *clock, *memPersister, *[]Event) {
	t.Helper()
	c := &clock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	p := &memPersister{saved: map[string]SessionRecord{}}
	cfg := DefaultConfig()
	cfg.IdlePresets = [2]time.Duration{15 * time.Minute, time.Hour} // the numbers these tests use
	g := New(cfg, c.now, p, nil)
	var mu sync.Mutex // events come from whichever goroutine caused them
	var evs []Event
	g.OnEvent = func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		evs = append(evs, e)
	}
	return g, c, p, &evs
}

// unlocked runs the whole request path for app and returns its unlock.
func unlocked(t *testing.T, g *Gate, app App, idle time.Duration) Session {
	t.Helper()
	r, err := g.CreateRequest(app, "test", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Approve(r.ID, MethodPasskey, idle); err != nil {
		t.Fatal(err)
	}
	res, err := g.Claim(r.ID)
	if err != nil || res.Session == nil {
		t.Fatalf("claim: %+v %v", res, err)
	}
	return *res.Session
}

func locked(t *testing.T, g *Gate, app App) EndReason {
	t.Helper()
	_, err := g.Authorize(app)
	var le *LockedError
	if !errors.As(err, &le) {
		t.Fatalf("%s: want locked, got %v", app.Name, err)
	}
	return le.Reason
}

func TestHappyPath(t *testing.T) {
	g, _, p, evs := setup(t)
	r, err := g.CreateRequest(claude, "  fix the build  ", "1.2.3.4")
	if err != nil || r.State != StatePending || r.Reason != "fix the build" || r.App != claude {
		t.Fatalf("create: %+v %v", r, err)
	}
	if res, err := g.Claim(r.ID); err != nil || res.Request.State != StatePending || res.Session != nil {
		t.Fatalf("claim while pending: %+v %v", res, err)
	}
	locked(t, g, claude)
	// Approving unlocks right away, and says so (OnClaimed: where the chat
	// that asked becomes a chat).
	var claimed []string
	g.OnClaimed = func(r Request, s Session, started bool) {
		claimed = append(claimed, fmt.Sprint(r.Code, s.RequestCode, started))
	}
	if a, err := g.Approve(r.ID, MethodPasskey, 0); err != nil || a.State != StateClaimed {
		t.Fatalf("approve: %+v %v", a, err)
	}
	if len(claimed) != 1 || claimed[0] != fmt.Sprint(r.Code, r.Code, true) {
		t.Fatalf("OnClaimed: %v", claimed)
	}
	// The chat's next call works; claiming (unlock with request_id) returns
	// the same unlock.
	res, err := g.Claim(r.ID)
	if err != nil || res.Started || res.Session.App != claude || res.Session.IdleSeconds != 15*60 || res.Session.RequestCode != r.Code {
		t.Fatalf("claim: %+v %v", res, err)
	}
	if _, ok := p.saved[res.Session.ID]; !ok {
		t.Fatal("unlock not persisted")
	}
	if s, err := g.Authorize(claude); err != nil || s.ID != res.Session.ID {
		t.Fatalf("authorize: %+v %v", s, err)
	}
	// Only the app that asked is unlocked.
	if reason := locked(t, g, chatgpt); reason != "" {
		t.Fatalf("reason %q", reason)
	}
	var kinds []string
	for _, e := range *evs {
		kinds = append(kinds, string(e.Kind))
	}
	if got := strings.Join(kinds, ","); got != "request_created,request_updated,request_updated,session_started" {
		t.Fatalf("events: %s", got)
	}
}

func TestClaimAgainAndAfterLock(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	g.Approve(r.ID, MethodPasskey, 0)
	first, _ := g.Claim(r.ID)
	again, err := g.Claim(r.ID)
	if err != nil || again.Started || again.Session.ID != first.Session.ID {
		t.Fatalf("claim again: %+v %v", again, err)
	}
	g.Lock(claude.ID)
	if _, err := g.Claim(r.ID); !errors.Is(err, ErrRelocked) {
		t.Fatalf("claim after lock: %v", err)
	}
}

func TestConcurrentClaimsStartOneUnlock(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	var wg sync.WaitGroup
	var mu sync.Mutex
	started, ids := 0, map[string]bool{}
	claim := func() {
		defer wg.Done()
		if res, err := g.Claim(r.ID); err == nil && res.Session != nil {
			mu.Lock()
			ids[res.Session.ID] = true
			if res.Started {
				started++
			}
			mu.Unlock()
		}
	}
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go claim()
	}
	g.Approve(r.ID, MethodPasskey, 0) // while claims race it
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go claim()
	}
	wg.Wait()
	if started > 1 || len(ids) != 1 {
		t.Fatalf("started %d, distinct unlocks %d", started, len(ids))
	}
}

// Unlocked from the menu bar while a request waited: the request joins it.
func TestRequestJoinsExistingUnlock(t *testing.T) {
	g, _, _, evs := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	s, err := g.Unlock(claude, "Unlocked from the menu bar", MethodLocal, 0)
	if err != nil {
		t.Fatal(err)
	}
	g.Approve(r.ID, MethodPasskey, 0)
	n := len(*evs)
	res, err := g.Claim(r.ID)
	if err != nil || res.Started || res.Session.ID != s.ID || res.Request.SessionID != s.ID {
		t.Fatalf("%+v %v", res, err)
	}
	for _, e := range (*evs)[n:] {
		if e.Kind == EventSessionStarted {
			t.Fatal("a second unlock started")
		}
	}
}

// Unlocking an app directly (menu bar, phone) answers its waiting requests:
// a chat waiting on one gets the unlock at once. Other apps' requests stay.
func TestDirectUnlockAnswersWaitingRequests(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	other, _ := g.CreateRequest(chatgpt, "", "")
	got := make(chan Request, 1)
	go func() { w, _ := g.Wait(context.Background(), r.ID); got <- w }()
	time.Sleep(20 * time.Millisecond)
	s, err := g.Unlock(claude, "Unlocked from the phone", MethodPasskey, 0)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-got:
		if w.State != StateClaimed || w.SessionID != s.ID {
			t.Fatalf("waiter got %+v", w)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting request wasn't answered")
	}
	res, err := g.Claim(r.ID)
	if err != nil || res.Started || res.Session == nil || res.Session.ID != s.ID {
		t.Fatalf("claim: %+v %v", res, err)
	}
	if o, _ := g.Request(other.ID); o.State != StatePending {
		t.Fatalf("ChatGPT's request: %s", o.State)
	}
	if len(g.Pending()) != 1 {
		t.Fatalf("pending: %d", len(g.Pending()))
	}
}

func TestAppsAreIndependent(t *testing.T) {
	g, _, _, _ := setup(t)
	unlocked(t, g, claude, 0)
	locked(t, g, chatgpt)
	unlocked(t, g, chatgpt, 0)
	if _, ok := g.Lock(claude.ID); !ok {
		t.Fatal("lock claude")
	}
	locked(t, g, claude)
	if _, err := g.Authorize(chatgpt); err != nil {
		t.Fatal("locking Claude locked ChatGPT")
	}
	if len(g.Sessions()) != 1 {
		t.Fatalf("%d unlocks", len(g.Sessions()))
	}
}

func TestUnlockDirectly(t *testing.T) {
	g, _, p, evs := setup(t)
	s, err := g.Unlock(claude, "Unlocked from the menu bar", MethodLocal, time.Hour)
	if err != nil || s.IdleSeconds != 3600 || s.RequestCode != "" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, ok := p.saved[s.ID]; !ok {
		t.Fatal("not persisted")
	}
	for _, e := range *evs {
		if e.Kind == EventRequestCreated {
			t.Fatal("a direct unlock must not announce a request")
		}
	}
	// Unlocking again renews the same unlock with the new idle window.
	again, err := g.Unlock(claude, "", MethodLocal, 0)
	if err != nil || again.ID != s.ID || again.IdleSeconds != 15*60 {
		t.Fatalf("again: %+v %v", again, err)
	}
	// Direct unlocks don't take pending slots.
	for i := 0; i < g.cfg.MaxPending; i++ {
		if _, err := g.CreateRequest(chatgpt, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.Unlock(chatgpt, "", MethodTOTP, 0); err != nil {
		t.Fatalf("blocked by the pending limit: %v", err)
	}
	p.failing = true
	g.Lock(claude.ID)
	if _, err := g.Unlock(claude, "", MethodLocal, 0); !errors.Is(err, ErrPersist) {
		t.Fatalf("persist failure: %v", err)
	}
	locked(t, g, claude)
}

func TestIdleChoices(t *testing.T) {
	g, c, _, _ := setup(t)
	s := unlocked(t, g, claude, time.Hour)
	if s.IdleSeconds != 3600 {
		t.Fatalf("idle %d", s.IdleSeconds)
	}
	c.advance(59 * time.Minute)
	if _, err := g.Authorize(claude); err != nil {
		t.Fatal("locked before its hour")
	}
	c.advance(time.Hour)
	if reason := locked(t, g, claude); reason != EndedIdle {
		t.Fatalf("reason %q", reason)
	}
	// Choices are kept between a minute and 999 minutes.
	if s := unlocked(t, g, chatgpt, time.Second); s.IdleSeconds != 60 {
		t.Fatalf("short idle %d", s.IdleSeconds)
	}
	g.Lock(chatgpt.ID)
	if s := unlocked(t, g, chatgpt, 100*time.Hour); s.IdleSeconds != int64(MaxIdle/time.Second) {
		t.Fatalf("long idle %d", s.IdleSeconds)
	}
}

// The two "lock after idle" choices: the first is the default; an idle
// window longer than the maximum unlock time stretches that unlock's
// maximum to match (it never locks "after 10 hours idle, or 8 at most").
func TestIdlePresets(t *testing.T) {
	g, c, _, _ := setup(t)
	if err := g.SetIdlePresets([2]time.Duration{5 * time.Minute, 15 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if s := unlocked(t, g, claude, 0); s.IdleSeconds != 300 {
		t.Fatalf("default: %d", s.IdleSeconds)
	}
	for _, bad := range [][2]time.Duration{{0, time.Minute}, {time.Minute, MaxIdle + time.Minute}} {
		if g.SetIdlePresets(bad) == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	if g.Config().IdlePresets[0] != 5*time.Minute {
		t.Fatal("a refused change was applied")
	}
	g.Lock(claude.ID)
	s := unlocked(t, g, claude, 10*time.Hour)
	if s.EndsAt.Sub(s.CreatedAt) != 10*time.Hour || s.IdleExpiresAt.Sub(s.LastUsedAt) != 10*time.Hour {
		t.Fatalf("long idle: ends %v, idle ends %v", s.EndsAt.Sub(s.CreatedAt), s.IdleExpiresAt.Sub(s.LastUsedAt))
	}
	c.advance(9 * time.Hour) // past the usual 8-hour maximum
	if _, err := g.Authorize(claude); err != nil {
		t.Fatal("locked at the usual maximum despite a 10-hour idle window")
	}
}

func TestIdleExpiry(t *testing.T) {
	g, c, _, evs := setup(t)
	unlocked(t, g, claude, 0)
	c.advance(14 * time.Minute)
	if _, err := g.Authorize(claude); err != nil {
		t.Fatal(err)
	}
	c.advance(14 * time.Minute) // used 14 minutes ago: still unlocked
	if _, err := g.Authorize(claude); err != nil {
		t.Fatal(err)
	}
	c.advance(15 * time.Minute)
	if reason := locked(t, g, claude); reason != EndedIdle {
		t.Fatalf("reason %q", reason)
	}
	last := (*evs)[len(*evs)-1]
	if last.Kind != EventSessionEnded || last.EndReason != EndedIdle {
		t.Fatalf("last event %+v", last)
	}
}

func TestMaxLifetime(t *testing.T) {
	g, c, _, _ := setup(t)
	unlocked(t, g, claude, 0)
	for elapsed := time.Duration(0); elapsed < g.cfg.MaxLifetime-10*time.Minute; elapsed += 10 * time.Minute {
		c.advance(10 * time.Minute)
		if _, err := g.Authorize(claude); err != nil {
			t.Fatalf("locked after %v: %v", elapsed, err)
		}
	}
	c.advance(10 * time.Minute)
	if reason := locked(t, g, claude); reason != EndedLifetime {
		t.Fatalf("reason %q", reason)
	}
}

func TestIdleExpiresAtNeverExceedsEndsAt(t *testing.T) {
	g, c, _, _ := setup(t)
	unlocked(t, g, claude, 0)
	c.advance(g.cfg.MaxLifetime - 5*time.Minute)
	g.Unlock(claude, "", MethodLocal, 0) // keep it alive
	s, err := g.Authorize(claude)
	if err != nil || s.IdleExpiresAt.After(s.EndsAt) {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestLockAndRevoke(t *testing.T) {
	g, _, p, _ := setup(t)
	s := unlocked(t, g, claude, 0)
	if _, ok := g.Lock(claude.ID); !ok {
		t.Fatal("lock")
	}
	if _, ok := g.Lock(claude.ID); ok {
		t.Fatal("locked twice")
	}
	if reason := locked(t, g, claude); reason != EndedByClient {
		t.Fatalf("reason %q", reason)
	}
	if _, ok := p.saved[s.ID]; ok {
		t.Fatal("still persisted")
	}
	s = unlocked(t, g, claude, 0)
	if err := g.Revoke(s.ID); err != nil {
		t.Fatal(err)
	}
	if reason := locked(t, g, claude); reason != EndedByOwner {
		t.Fatalf("reason %q", reason)
	}
	if err := g.Revoke(s.ID); !errors.Is(err, ErrUnknownSession) {
		t.Fatal(err)
	}
}

func TestRevokeAllAlsoDeniesPending(t *testing.T) {
	g, _, _, _ := setup(t)
	unlocked(t, g, claude, 0)
	unlocked(t, g, chatgpt, 0)
	r, _ := g.CreateRequest(claude, "", "")
	if n := g.RevokeAll(); n != 2 {
		t.Fatalf("revoked %d", n)
	}
	locked(t, g, claude)
	locked(t, g, chatgpt)
	if got, _ := g.Request(r.ID); got.State != StateDenied {
		t.Fatalf("pending request: %s", got.State)
	}
}

func TestDeny(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	if _, err := g.Deny(r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Claim(r.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("claim denied: %v", err)
	}
	if _, err := g.Approve(r.ID, MethodPasskey, 0); !errors.Is(err, ErrNotPending) {
		t.Fatalf("approve denied: %v", err)
	}
}

func TestPendingExpires(t *testing.T) {
	g, c, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	c.advance(g.cfg.PendingTTL)
	if _, err := g.Approve(r.ID, MethodPasskey, 0); !errors.Is(err, ErrRequestExpired) {
		t.Fatalf("approve expired: %v", err)
	}
	if _, err := g.Claim(r.ID); !errors.Is(err, ErrRequestExpired) {
		t.Fatalf("claim expired: %v", err)
	}
}

// An approval whose unlock couldn't start (the store failed) must be
// claimed in time.
func TestApprovalMustBeClaimedInTime(t *testing.T) {
	g, c, p, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	p.failing = true
	if a, err := g.Approve(r.ID, MethodPasskey, 0); err != nil || a.State != StateApproved {
		t.Fatalf("approve with failing store: %+v %v", a, err)
	}
	p.failing = false
	c.advance(g.cfg.ClaimTTL)
	if _, err := g.Claim(r.ID); !errors.Is(err, ErrRequestExpired) {
		t.Fatalf("late claim: %v", err)
	}
	locked(t, g, claude)
}

func TestUnknownRequest(t *testing.T) {
	g, _, _, _ := setup(t)
	if _, err := g.Claim("req_nope"); !errors.Is(err, ErrUnknownRequest) {
		t.Fatal(err)
	}
	if _, err := g.Approve("req_nope", MethodPasskey, 0); !errors.Is(err, ErrUnknownRequest) {
		t.Fatal(err)
	}
}

func TestMaxPending(t *testing.T) {
	g, _, _, _ := setup(t)
	for i := 0; i < g.cfg.MaxPending; i++ {
		if _, err := g.CreateRequest(claude, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.CreateRequest(claude, "", ""); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestCodeFailuresDenyRequest(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	for i := 1; i < g.cfg.MaxCodeAttempts; i++ {
		got, err := g.RecordCodeFailure(r.ID)
		if err != nil || got.State != StatePending {
			t.Fatalf("failure %d: %+v %v", i, got, err)
		}
	}
	if got, _ := g.RecordCodeFailure(r.ID); got.State != StateDenied {
		t.Fatalf("state after max failures: %s", got.State)
	}
}

func TestPersistFailureFailsClosed(t *testing.T) {
	g, _, p, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	p.failing = true
	g.Approve(r.ID, MethodPasskey, 0)
	if res, err := g.Claim(r.ID); !errors.Is(err, ErrPersist) || res.Session != nil {
		t.Fatalf("claim with failing store: %+v, %v", res, err)
	}
	locked(t, g, claude)
	// Once storage recovers the approval can still be claimed.
	p.failing = false
	if res, err := g.Claim(r.ID); err != nil || !res.Started {
		t.Fatalf("retry claim: %+v, %v", res, err)
	}
}

func TestLastUsedPersistenceIsThrottled(t *testing.T) {
	g, c, p, _ := setup(t)
	unlocked(t, g, claude, 0)
	base := p.saves
	for i := 0; i < 10; i++ {
		c.advance(time.Second)
		g.Authorize(claude)
	}
	if p.saves != base {
		t.Fatalf("persisted %d times within 10s", p.saves-base)
	}
	c.advance(30 * time.Second)
	g.Authorize(claude)
	if p.saves != base+1 {
		t.Fatalf("expected one flush after 30s, got %d", p.saves-base)
	}
}

func TestRestoreAcrossRestart(t *testing.T) {
	g, c, p, _ := setup(t)
	s := unlocked(t, g, claude, 0)
	expired := unlocked(t, g, chatgpt, 0)
	// ChatGPT's unlock was last used long ago; one record is from before
	// unlocks were per app (no app).
	rec := p.saved[expired.ID]
	rec.LastUsedAt = c.t.Add(-time.Hour)
	p.saved[expired.ID] = rec
	p.saved["ses_old"] = SessionRecord{Session: Session{ID: "ses_old", CreatedAt: c.t, LastUsedAt: c.t, IdleSeconds: 900}}

	var restored []SessionRecord
	for _, r := range p.saved {
		restored = append(restored, r)
	}
	c.advance(time.Minute)
	g2 := New(g.cfg, c.now, p, restored)
	if got, err := g2.Authorize(claude); err != nil || got.ID != s.ID {
		t.Fatalf("restored unlock: %+v, %v", got, err)
	}
	if reason := locked(t, g2, chatgpt); reason != EndedOnRestore {
		t.Fatalf("expired on restore: %q", reason)
	}
	if _, ok := p.saved[expired.ID]; ok {
		t.Fatal("expired unlock not deleted on restore")
	}
	if _, ok := p.saved["ses_old"]; ok {
		t.Fatal("a session without an app was kept")
	}
	if len(g2.Sessions()) != 1 {
		t.Fatalf("%d unlocks restored", len(g2.Sessions()))
	}
}

func TestSweepEmitsExpiryWithoutTraffic(t *testing.T) {
	g, c, _, evs := setup(t)
	unlocked(t, g, claude, 0)
	g.CreateRequest(chatgpt, "", "")
	n := len(*evs)
	c.advance(g.cfg.PendingTTL + g.cfg.IdlePresets[0])
	g.Sweep()
	var ended, expired bool
	for _, e := range (*evs)[n:] {
		if e.Kind == EventSessionEnded {
			ended = true
		}
		if e.Kind == EventRequestUpdated && e.Request.State == StateExpired {
			expired = true
		}
	}
	if !ended || !expired {
		t.Fatalf("sweep events: ended=%v expired=%v", ended, expired)
	}
}

func TestReasonTruncatedOnRuneBoundary(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, strings.Repeat("é", 400), "")
	if !strings.HasSuffix(r.Reason, "…") || len(r.Reason) > 304 {
		t.Fatalf("reason len %d", len(r.Reason))
	}
	for _, rr := range r.Reason {
		if rr == '�' {
			t.Fatal("invalid UTF-8 after truncation")
		}
	}
}

func TestVerificationCodesAreUniform(t *testing.T) {
	seen := map[byte]int{}
	for i := 0; i < 3000; i++ {
		c := verificationCode()
		for j := 0; j < len(c); j++ {
			if c[j] != '-' {
				seen[c[j]]++
			}
		}
	}
	if len(seen) != len(codeAlphabet) {
		t.Fatalf("saw %d distinct characters, want %d", len(seen), len(codeAlphabet))
	}
}

func TestFirstApprovalWins(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest(claude, "", "")
	if _, err := g.Approve(r.ID, MethodLocal, 0); err != nil {
		t.Fatal(err)
	}
	got, err := g.Approve(r.ID, MethodPasskey, 0)
	if !errors.Is(err, ErrNotPending) || got.ApprovedVia != MethodLocal {
		t.Fatalf("second approval: %+v %v", got, err)
	}
	if got.Outcome() != "already approved on the computer ("+localauth.Name+")" {
		t.Fatalf("outcome %q", got.Outcome())
	}
	if _, err := g.Deny(r.ID); !errors.Is(err, ErrNotPending) {
		t.Fatalf("deny after approval: %v", err)
	}
}
