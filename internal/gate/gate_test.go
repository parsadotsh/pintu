package gate

import (
	"errors"
	"regexp"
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

func setup(t *testing.T) (*Gate, *clock, *memPersister, *[]Event) {
	t.Helper()
	c := &clock{t: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	p := &memPersister{saved: map[string]SessionRecord{}}
	g := New(DefaultConfig(), c.now, p, nil)
	var evs []Event
	g.OnEvent = func(e Event) { evs = append(evs, e) }
	return g, c, p, &evs
}

// approvedSession runs the whole happy path and returns the token.
func approvedSession(t *testing.T, g *Gate) (string, Session) {
	t.Helper()
	r, err := g.CreateRequest("test", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Approve(r.ID, MethodPasskey); err != nil {
		t.Fatal(err)
	}
	res, err := g.Claim(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return res.Token, *res.Session
}

func TestHappyPath(t *testing.T) {
	g, _, p, evs := setup(t)
	r, err := g.CreateRequest("  deploy the thing  ", "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StatePending || r.Reason != "deploy the thing" {
		t.Fatalf("unexpected request %+v", r)
	}
	if !regexp.MustCompile(`^[A-HJ-KMNP-Z2-9]{3}-[A-HJ-KMNP-Z2-9]{3}$`).MatchString(r.Code) {
		t.Fatalf("bad verification code %q", r.Code)
	}

	// Claiming before approval reports pending, no token.
	res, err := g.Claim(r.ID)
	if err != nil || res.Token != "" || res.Request.State != StatePending {
		t.Fatalf("claim while pending: %+v, %v", res, err)
	}

	if _, err := g.Approve(r.ID, MethodPasskey); err != nil {
		t.Fatal(err)
	}
	res, err = g.Claim(r.ID)
	if err != nil || !strings.HasPrefix(res.Token, "sgs_") || res.Session == nil {
		t.Fatalf("claim after approval: %+v, %v", res, err)
	}
	if res.Session.ApprovedVia != MethodPasskey {
		t.Fatalf("approved via %q", res.Session.ApprovedVia)
	}

	s, err := g.Authorize(res.Token)
	if err != nil || s.ID != res.Session.ID {
		t.Fatalf("authorize: %+v, %v", s, err)
	}

	// The persister has the session but never the token.
	rec, ok := p.saved[s.ID]
	if !ok {
		t.Fatal("session not persisted")
	}
	if strings.Contains(string(rec.TokenHash[:]), res.Token) {
		t.Fatal("token stored in plaintext")
	}

	kinds := []EventKind{}
	for _, e := range *evs {
		kinds = append(kinds, e.Kind)
	}
	want := []EventKind{EventRequestCreated, EventRequestUpdated, EventRequestUpdated, EventSessionStarted}
	if strings.Join(toStrings(kinds), ",") != strings.Join(toStrings(want), ",") {
		t.Fatalf("events %v, want %v", kinds, want)
	}
}

func toStrings(ks []EventKind) []string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return out
}

func TestTokenIssuedOnlyOnce(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	g.Approve(r.ID, MethodLocal)
	if _, err := g.Claim(r.ID); err != nil {
		t.Fatal(err)
	}
	res, err := g.Claim(r.ID)
	if !errors.Is(err, ErrAlreadyClaimed) || res.Token != "" {
		t.Fatalf("second claim: %+v, %v", res, err)
	}
}

func TestConcurrentClaimsMintOneToken(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	g.Approve(r.ID, MethodPasskey)
	var wg sync.WaitGroup
	var mu sync.Mutex
	tokens := 0
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := g.Claim(r.ID); err == nil && res.Token != "" {
				mu.Lock()
				tokens++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if tokens != 1 {
		t.Fatalf("minted %d tokens", tokens)
	}
}

func TestDeny(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	if _, err := g.Deny(r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Claim(r.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("claim after deny: %v", err)
	}
	if _, err := g.Approve(r.ID, MethodPasskey); !errors.Is(err, ErrNotPending) {
		t.Fatalf("approve after deny: %v", err)
	}
}

func TestPendingExpires(t *testing.T) {
	g, c, _, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	c.advance(g.cfg.PendingTTL)
	if _, err := g.Approve(r.ID, MethodPasskey); !errors.Is(err, ErrRequestExpired) {
		t.Fatalf("approve after pending TTL: %v", err)
	}
	if _, err := g.Claim(r.ID); !errors.Is(err, ErrRequestExpired) {
		t.Fatalf("claim after pending TTL: %v", err)
	}
}

func TestApprovalMustBeClaimedInTime(t *testing.T) {
	g, c, _, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	c.advance(g.cfg.PendingTTL - time.Second) // approve at the last moment
	if _, err := g.Approve(r.ID, MethodPasskey); err != nil {
		t.Fatal(err)
	}
	c.advance(g.cfg.ClaimTTL - time.Second)
	if _, err := g.Claim(r.ID); err != nil {
		t.Fatalf("claim within claim TTL: %v", err)
	}

	r2, _ := g.CreateRequest("", "")
	g.Approve(r2.ID, MethodPasskey)
	c.advance(g.cfg.ClaimTTL)
	if _, err := g.Claim(r2.ID); !errors.Is(err, ErrRequestExpired) {
		t.Fatalf("claim after claim TTL: %v", err)
	}
}

func TestUnknownRequest(t *testing.T) {
	g, _, _, _ := setup(t)
	if _, err := g.Claim("req_nope"); !errors.Is(err, ErrUnknownRequest) {
		t.Fatal(err)
	}
	if _, err := g.Approve("req_nope", MethodPasskey); !errors.Is(err, ErrUnknownRequest) {
		t.Fatal(err)
	}
}

func TestMaxPending(t *testing.T) {
	g, c, _, _ := setup(t)
	for i := 0; i < g.cfg.MaxPending; i++ {
		if _, err := g.CreateRequest("", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.CreateRequest("", ""); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("want ErrTooManyPending, got %v", err)
	}
	c.advance(g.cfg.PendingTTL)
	if _, err := g.CreateRequest("", ""); err != nil {
		t.Fatalf("expired requests must free slots: %v", err)
	}
}

func TestIdleExpiry(t *testing.T) {
	g, c, _, evs := setup(t)
	tok, _ := approvedSession(t, g)
	// Use it just before the idle deadline: refreshes the timer.
	c.advance(g.cfg.IdleTimeout - time.Second)
	if _, err := g.Authorize(tok); err != nil {
		t.Fatalf("authorize before idle timeout: %v", err)
	}
	c.advance(g.cfg.IdleTimeout - time.Second)
	if _, err := g.Authorize(tok); err != nil {
		t.Fatalf("use must refresh idle timer: %v", err)
	}
	c.advance(g.cfg.IdleTimeout)
	_, err := g.Authorize(tok)
	var ended *SessionEndedError
	if !errors.As(err, &ended) || ended.Reason != EndedIdle {
		t.Fatalf("want idle expiry, got %v", err)
	}
	last := (*evs)[len(*evs)-1]
	if last.Kind != EventSessionEnded || last.EndReason != EndedIdle {
		t.Fatalf("last event %+v", last)
	}
}

func TestMaxLifetime(t *testing.T) {
	g, c, _, _ := setup(t)
	tok, s := approvedSession(t, g)
	if want := s.CreatedAt.Add(g.cfg.MaxLifetime); !s.EndsAt.Equal(want) {
		t.Fatalf("EndsAt %v want %v", s.EndsAt, want)
	}
	for el := time.Duration(0); el < g.cfg.MaxLifetime-time.Minute; el += 30 * time.Minute {
		c.advance(30 * time.Minute)
		if _, err := g.Authorize(tok); err != nil && el+30*time.Minute < g.cfg.MaxLifetime {
			t.Fatalf("authorize at %v: %v", el, err)
		}
	}
	c.t = s.CreatedAt.Add(g.cfg.MaxLifetime)
	_, err := g.Authorize(tok)
	var ended *SessionEndedError
	if !errors.As(err, &ended) || ended.Reason != EndedLifetime {
		t.Fatalf("want lifetime expiry, got %v", err)
	}
}

func TestIdleExpiresAtNeverExceedsEndsAt(t *testing.T) {
	g, c, _, _ := setup(t)
	tok, s := approvedSession(t, g)
	var got Session
	for c.t.Before(s.EndsAt.Add(-time.Minute)) {
		c.advance(min(50*time.Minute, s.EndsAt.Add(-time.Minute).Sub(c.t)))
		var err error
		if got, err = g.Authorize(tok); err != nil {
			t.Fatal(err)
		}
	}
	if got.IdleExpiresAt.After(got.EndsAt) {
		t.Fatalf("idle expiry %v after end %v", got.IdleExpiresAt, got.EndsAt)
	}
}

func TestRevoke(t *testing.T) {
	g, _, p, _ := setup(t)
	tok, s := approvedSession(t, g)
	if err := g.Revoke(s.ID); err != nil {
		t.Fatal(err)
	}
	var ended *SessionEndedError
	if _, err := g.Authorize(tok); !errors.As(err, &ended) || ended.Reason != EndedByOwner {
		t.Fatalf("after revoke: %v", err)
	}
	if _, ok := p.saved[s.ID]; ok {
		t.Fatal("revoked session still persisted")
	}
	if err := g.Revoke(s.ID); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("double revoke: %v", err)
	}
}

func TestRevokeAllAlsoDeniesPending(t *testing.T) {
	g, _, _, _ := setup(t)
	tok1, _ := approvedSession(t, g)
	tok2, _ := approvedSession(t, g)
	pending, _ := g.CreateRequest("", "")
	approved, _ := g.CreateRequest("", "")
	g.Approve(approved.ID, MethodPasskey)
	if n := g.RevokeAll(); n != 2 {
		t.Fatalf("revoked %d", n)
	}
	for _, tok := range []string{tok1, tok2} {
		if _, err := g.Authorize(tok); err == nil {
			t.Fatal("session survived RevokeAll")
		}
	}
	for _, id := range []string{pending.ID, approved.ID} {
		if _, err := g.Claim(id); !errors.Is(err, ErrDenied) {
			t.Fatalf("request %s after RevokeAll: %v", id, err)
		}
	}
	if len(g.Sessions()) != 0 || len(g.Pending()) != 0 {
		t.Fatal("state not cleared")
	}
}

func TestEndByToken(t *testing.T) {
	g, _, _, _ := setup(t)
	tok, _ := approvedSession(t, g)
	if _, err := g.EndByToken(tok); err != nil {
		t.Fatal(err)
	}
	var ended *SessionEndedError
	if _, err := g.Authorize(tok); !errors.As(err, &ended) || ended.Reason != EndedByClient {
		t.Fatalf("after end: %v", err)
	}
}

func TestInvalidTokens(t *testing.T) {
	g, _, _, _ := setup(t)
	tok, _ := approvedSession(t, g)
	for _, bad := range []string{"", "sgs_", "nope", tok[:len(tok)-1], tok + "x", strings.ToUpper(tok), "sgs_" + strings.Repeat("a", 200)} {
		if _, err := g.Authorize(bad); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("Authorize(%q) = %v, want ErrInvalidToken", bad, err)
		}
	}
	// Surrounding whitespace (copy/paste) is tolerated.
	if _, err := g.Authorize(" " + tok + "\n"); err != nil {
		t.Fatalf("whitespace: %v", err)
	}
}

func TestCodeFailuresDenyRequest(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	for i := 1; i < g.cfg.MaxCodeAttempts; i++ {
		got, err := g.RecordCodeFailure(r.ID)
		if err != nil || got.State != StatePending {
			t.Fatalf("failure %d: %+v %v", i, got, err)
		}
	}
	got, _ := g.RecordCodeFailure(r.ID)
	if got.State != StateDenied {
		t.Fatalf("state after max failures: %s", got.State)
	}
}

func TestPersistFailureFailsClosed(t *testing.T) {
	g, _, p, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	g.Approve(r.ID, MethodPasskey)
	p.failing = true
	res, err := g.Claim(r.ID)
	if !errors.Is(err, ErrPersist) || res.Token != "" {
		t.Fatalf("claim with failing store: %+v, %v", res, err)
	}
	if len(g.Sessions()) != 0 {
		t.Fatal("session exists despite persist failure")
	}
	// Once storage recovers the approval can still be claimed.
	p.failing = false
	if res, err := g.Claim(r.ID); err != nil || res.Token == "" {
		t.Fatalf("retry claim: %+v, %v", res, err)
	}
}

func TestLastUsedPersistenceIsThrottled(t *testing.T) {
	g, c, p, _ := setup(t)
	tok, _ := approvedSession(t, g)
	base := p.saves
	for i := 0; i < 10; i++ {
		c.advance(time.Second)
		g.Authorize(tok)
	}
	if p.saves != base {
		t.Fatalf("persisted %d times within 10s", p.saves-base)
	}
	c.advance(30 * time.Second)
	g.Authorize(tok)
	if p.saves != base+1 {
		t.Fatalf("expected one flush after 30s, got %d", p.saves-base)
	}
}

func TestRestoreAcrossRestart(t *testing.T) {
	g, c, p, _ := setup(t)
	tok, s := approvedSession(t, g)
	expiredTok, expired := approvedSession(t, g)
	_ = expiredTok

	// Simulate: the second session was last used long ago.
	rec := p.saved[expired.ID]
	rec.LastUsedAt = c.t.Add(-2 * g.cfg.IdleTimeout)
	p.saved[expired.ID] = rec

	var restored []SessionRecord
	for _, r := range p.saved {
		restored = append(restored, r)
	}
	c.advance(time.Minute)
	g2 := New(g.cfg, c.now, p, restored)
	if got, err := g2.Authorize(tok); err != nil || got.ID != s.ID {
		t.Fatalf("restored session: %+v, %v", got, err)
	}
	var ended *SessionEndedError
	if _, err := g2.Authorize(expiredTok); !errors.As(err, &ended) || ended.Reason != EndedOnRestore {
		t.Fatalf("expired-on-restore session: %v", err)
	}
	if _, ok := p.saved[expired.ID]; ok {
		t.Fatal("expired session not deleted on restore")
	}
}

func TestSweepEmitsExpiryWithoutTraffic(t *testing.T) {
	g, c, _, evs := setup(t)
	approvedSession(t, g)
	g.CreateRequest("", "")
	n := len(*evs)
	c.advance(g.cfg.IdleTimeout)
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
	r, _ := g.CreateRequest(strings.Repeat("é", 400), "")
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

func TestStartDirect(t *testing.T) {
	g, _, p, evs := setup(t)
	res, err := g.StartDirect("voice chat", "1.2.3.4", MethodTOTP)
	if err != nil || res.Token == "" || res.Session.ApprovedVia != MethodTOTP {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := g.Authorize(res.Token); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.saved[res.Session.ID]; !ok {
		t.Fatal("not persisted")
	}
	for _, e := range *evs {
		if e.Kind == EventRequestCreated {
			t.Fatal("a direct session must not announce a pending request (no push)")
		}
	}
	if len(g.Pending()) != 0 {
		t.Fatal("direct session left a pending request")
	}
	// Direct sessions don't consume pending slots.
	for i := 0; i < g.cfg.MaxPending; i++ {
		if _, err := g.CreateRequest("", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.StartDirect("", "", MethodTOTP); err != nil {
		t.Fatalf("direct session blocked by pending limit: %v", err)
	}
}

func TestStartDirectPersistFailure(t *testing.T) {
	g, _, p, _ := setup(t)
	p.failing = true
	if res, err := g.StartDirect("", "", MethodTOTP); !errors.Is(err, ErrPersist) || res.Token != "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestFirstApprovalWins(t *testing.T) {
	g, _, _, _ := setup(t)
	r, _ := g.CreateRequest("", "")
	if _, err := g.Approve(r.ID, MethodLocal); err != nil {
		t.Fatal(err)
	}
	got, err := g.Approve(r.ID, MethodPasskey)
	if !errors.Is(err, ErrNotPending) || got.ApprovedVia != MethodLocal {
		t.Fatalf("second approval: %+v %v", got, err)
	}
	if got.Outcome() != "already approved on the computer (Touch ID)" {
		t.Fatalf("outcome %q", got.Outcome())
	}
	if _, err := g.Deny(r.ID); !errors.Is(err, ErrNotPending) {
		t.Fatalf("deny after approval: %v", err)
	}
}
