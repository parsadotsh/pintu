// Package gate implements approval requests and session tokens: the core
// decision of whether a tool call is allowed.
//
// Lifecycle of a request:
//
//	pending ──approve──▶ approved ──claim──▶ claimed (a session now exists)
//	   │                    │
//	   └─deny/expire─▶ denied/expired   └─claim TTL─▶ expired
//
// A session token is minted exactly once, when an approved request is
// claimed. Only the SHA-256 of a token is kept.
package gate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Method is how a request was approved.
type Method string

const (
	MethodPasskey Method = "passkey"
	MethodTOTP    Method = "totp"
	MethodLocal   Method = "local"
)

// Describe returns a phrase like "with a passkey" for messages.
func (m Method) Describe() string {
	switch m {
	case MethodPasskey:
		return "with a passkey"
	case MethodTOTP:
		return "with an authenticator code"
	case MethodLocal:
		return "on the computer (Touch ID)"
	}
	return ""
}

// State of an approval request.
type State string

const (
	StatePending  State = "pending"
	StateApproved State = "approved"
	StateDenied   State = "denied"
	StateExpired  State = "expired"
	StateClaimed  State = "claimed"
)

// Config holds the gate's timing and limits.
type Config struct {
	PendingTTL      time.Duration // how long a request waits for approval
	ClaimTTL        time.Duration // how long an approval waits to be claimed
	IdleTimeout     time.Duration // session ends after this long without a call
	MaxLifetime     time.Duration // session ends this long after it started, regardless
	MaxPending      int           // concurrent pending requests
	MaxCodeAttempts int           // wrong TOTP codes before a request is denied
}

// DefaultConfig returns the defaults documented in docs/architecture.md.
func DefaultConfig() Config {
	return Config{
		PendingTTL:      10 * time.Minute,
		ClaimTTL:        10 * time.Minute,
		IdleTimeout:     60 * time.Minute,
		MaxLifetime:     12 * time.Hour,
		MaxPending:      3,
		MaxCodeAttempts: 3,
	}
}

// Request is a snapshot of an approval request.
type Request struct {
	ID          string    `json:"id"`
	Code        string    `json:"code"`   // verification code shown to the user, e.g. "K7Q-4MZ"
	Reason      string    `json:"reason"` // free text from Claude
	Origin      string    `json:"origin"` // where the request came from (source IP)
	State       State     `json:"state"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"` // deadline of the current state
	ApprovedVia Method    `json:"approved_via,omitempty"`
	SessionID   string    `json:"session_id,omitempty"`
}

// Outcome describes the request's state for messages, e.g. "already
// approved with a passkey". All approval methods can be active at once; the
// first one to act wins and the others then see this.
func (r Request) Outcome() string {
	switch r.State {
	case StatePending:
		return "still waiting for approval"
	case StateApproved, StateClaimed:
		return "already approved " + r.ApprovedVia.Describe()
	case StateDenied:
		return "denied"
	case StateExpired:
		return "expired"
	}
	return string(r.State)
}

// Session is a snapshot of an active session.
type Session struct {
	ID          string    `json:"id"`
	RequestCode string    `json:"request_code"`
	Reason      string    `json:"reason"`
	ApprovedVia Method    `json:"approved_via"`
	CreatedAt   time.Time `json:"created_at"`
	LastUsedAt  time.Time `json:"last_used_at"`
	// EndsAt is the absolute end of the session (CreatedAt + MaxLifetime).
	EndsAt time.Time `json:"ends_at"`
	// IdleExpiresAt is when the session ends if it is not used again.
	IdleExpiresAt time.Time `json:"idle_expires_at"`
}

// SessionRecord is what gets persisted. It never contains the token.
type SessionRecord struct {
	Session
	TokenHash [32]byte `json:"token_hash"`
}

// Persister stores sessions so they survive restarts.
type Persister interface {
	SaveSession(SessionRecord) error
	DeleteSession(id string) error
}

// EventKind classifies gate events.
type EventKind string

const (
	EventRequestCreated EventKind = "request_created"
	EventRequestUpdated EventKind = "request_updated" // approved, denied, expired or claimed
	EventSessionStarted EventKind = "session_started"
	EventSessionEnded   EventKind = "session_ended"
)

// Event is delivered to the OnEvent callback outside the gate's lock.
type Event struct {
	Kind    EventKind
	Request *Request
	Session *Session
	// EndReason is set for EventSessionEnded.
	EndReason EndReason
}

// EndReason says why a session ended.
type EndReason string

const (
	EndedByClient  EndReason = "ended by Claude (end_session)"
	EndedByOwner   EndReason = "revoked by the owner"
	EndedIdle      EndReason = "expired after being idle"
	EndedLifetime  EndReason = "reached its maximum lifetime"
	EndedOnRestore EndReason = "expired while Session Gate was not running"
)

// Errors. Messages are written to be shown to Claude, which relays them.
var (
	ErrUnknownRequest = errors.New("unknown request_id; call start_session without request_id to request a new approval")
	ErrTooManyPending = errors.New("too many approval requests are already waiting; ask the user to approve or deny them first")
	ErrNotPending     = errors.New("this request is no longer waiting for approval")
	ErrDenied         = errors.New("the user denied this session request")
	ErrRequestExpired = errors.New("this approval request expired; call start_session to request a new one")
	ErrAlreadyClaimed = errors.New("the session token for this request was already issued; use that token, or call start_session to request a new session")
	ErrInvalidToken   = errors.New("invalid session token; call start_session to request a new session")
	ErrUnknownSession = errors.New("no such session")
	ErrPersist        = errors.New("could not save session state")
	errBadState       = errors.New("internal: request in unexpected state")
)

const (
	tokenPrefix = "sgs_"
	// Ended sessions are remembered (by token hash) so that a late call gets
	// "session expired/revoked" rather than "invalid token".
	tombstoneRetention = 24 * time.Hour
	maxTombstones      = 1000
)

// SessionEndedError is returned by Authorize when the token belonged to a
// session that has ended, so the caller can say why.
type SessionEndedError struct{ Reason EndReason }

func (e *SessionEndedError) Error() string {
	return fmt.Sprintf("this session has ended (%s); call start_session to request a new one", e.Reason)
}

type request struct {
	Request
	codeFailures int
}

type session struct {
	Session
	tokenHash     [32]byte
	lastPersisted time.Time
}

type tombstone struct {
	reason EndReason
	at     time.Time
}

// Gate is the session authority. Create with New.
type Gate struct {
	cfg     Config
	now     func() time.Time
	persist Persister

	// OnEvent, if set, is called (synchronously, outside the lock) for every
	// state change. Set it before the gate is used.
	OnEvent func(Event)

	// changed is closed (and replaced) whenever a request changes, so that
	// Wait can block until a decision.
	chMu    sync.Mutex
	changed chan struct{}

	mu         sync.Mutex
	requests   map[string]*request
	sessions   map[[32]byte]*session // by token hash
	byID       map[string]*session
	tombstones map[[32]byte]tombstone
}

// New creates a gate. restored sessions (from a previous run) are reinstated
// if still valid; expired ones are deleted from the persister.
func New(cfg Config, now func() time.Time, p Persister, restored []SessionRecord) *Gate {
	if now == nil {
		now = time.Now
	}
	g := &Gate{
		cfg: cfg, now: now, persist: p,
		changed:    make(chan struct{}),
		requests:   map[string]*request{},
		sessions:   map[[32]byte]*session{},
		byID:       map[string]*session{},
		tombstones: map[[32]byte]tombstone{},
	}
	t := now()
	for _, r := range restored {
		s := &session{Session: r.Session, tokenHash: r.TokenHash, lastPersisted: r.LastUsedAt}
		if g.endReasonLocked(s, t) != "" {
			g.tombstones[r.TokenHash] = tombstone{reason: EndedOnRestore, at: t}
			if p != nil {
				_ = p.DeleteSession(r.ID)
			}
			continue
		}
		g.sessions[r.TokenHash] = s
		g.byID[r.ID] = s
	}
	return g
}

// Config returns the gate's configuration.
func (g *Gate) Config() Config { return g.cfg }

func (g *Gate) emit(evs []Event) {
	for _, e := range evs {
		if e.Request != nil {
			g.chMu.Lock()
			close(g.changed)
			g.changed = make(chan struct{})
			g.chMu.Unlock()
			break
		}
	}
	if g.OnEvent == nil {
		return
	}
	for _, e := range evs {
		g.OnEvent(e)
	}
}

// Wait blocks until the request is no longer pending (approved, denied or
// expired), ctx is done, or the request is unknown. It returns the latest
// snapshot and whether the request exists.
func (g *Gate) Wait(ctx context.Context, id string) (Request, bool) {
	for {
		g.chMu.Lock()
		ch := g.changed
		g.chMu.Unlock()
		r, ok := g.Request(id) // also sweeps, so expiry is noticed
		if !ok || r.State != StatePending {
			return r, ok
		}
		t := time.NewTimer(max(time.Until(r.ExpiresAt), 0) + 50*time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return r, true
		case <-ch:
		case <-t.C:
		}
		t.Stop()
	}
}

// CreateRequest creates a pending approval request.
func (g *Gate) CreateRequest(reason, origin string) (Request, error) {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	pending := 0
	for _, r := range g.requests {
		if r.State == StatePending {
			pending++
		}
	}
	if pending >= g.cfg.MaxPending {
		g.mu.Unlock()
		g.emit(evs)
		return Request{}, ErrTooManyPending
	}
	r := &request{Request: Request{
		ID:        "req_" + randomID(16),
		Code:      verificationCode(),
		Reason:    truncate(strings.TrimSpace(reason), 300),
		Origin:    origin,
		State:     StatePending,
		CreatedAt: now,
		ExpiresAt: now.Add(g.cfg.PendingTTL),
	}}
	g.requests[r.ID] = r
	snap := r.Request
	evs = append(evs, Event{Kind: EventRequestCreated, Request: &snap})
	g.mu.Unlock()
	g.emit(evs)
	return snap, nil
}

// Request returns a snapshot of the request with the given id.
func (g *Gate) Request(id string) (Request, bool) {
	g.mu.Lock()
	evs := g.sweepLocked(g.now())
	r, ok := g.requests[id]
	var snap Request
	if ok {
		snap = r.Request
	}
	g.mu.Unlock()
	g.emit(evs)
	return snap, ok
}

// Pending returns all pending requests, oldest first.
func (g *Gate) Pending() []Request {
	g.mu.Lock()
	evs := g.sweepLocked(g.now())
	var out []Request
	for _, r := range g.requests {
		if r.State == StatePending {
			out = append(out, r.Request)
		}
	}
	g.mu.Unlock()
	g.emit(evs)
	slices.SortFunc(out, func(a, b Request) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// Approve approves a pending request.
func (g *Gate) Approve(id string, via Method) (Request, error) {
	return g.transition(id, func(r *request, now time.Time) error {
		r.State = StateApproved
		r.ApprovedVia = via
		r.ExpiresAt = now.Add(g.cfg.ClaimTTL)
		return nil
	})
}

// Deny denies a pending request.
func (g *Gate) Deny(id string) (Request, error) {
	return g.transition(id, func(r *request, now time.Time) error {
		r.State = StateDenied
		r.ExpiresAt = now
		return nil
	})
}

// RecordCodeFailure counts a wrong TOTP code against a pending request and
// denies it after Config.MaxCodeAttempts failures.
func (g *Gate) RecordCodeFailure(id string) (Request, error) {
	return g.transition(id, func(r *request, now time.Time) error {
		r.codeFailures++
		if r.codeFailures >= g.cfg.MaxCodeAttempts {
			r.State = StateDenied
			r.ExpiresAt = now
		}
		return nil
	})
}

func (g *Gate) transition(id string, f func(*request, time.Time) error) (Request, error) {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	r, ok := g.requests[id]
	var err error
	switch {
	case !ok:
		err = ErrUnknownRequest
	case r.State == StateExpired:
		err = ErrRequestExpired
	case r.State != StatePending:
		err = ErrNotPending
	default:
		before := r.State
		err = f(r, now)
		if err == nil && r.State != before {
			snap := r.Request
			evs = append(evs, Event{Kind: EventRequestUpdated, Request: &snap})
		}
	}
	var snap Request
	if ok {
		snap = r.Request
	}
	g.mu.Unlock()
	g.emit(evs)
	return snap, err
}

// ClaimResult is the outcome of Claim.
type ClaimResult struct {
	Request Request
	// Token and Session are set only when this call minted the session.
	Token   string
	Session *Session
}

// Claim exchanges an approved request for a session token. For a request
// that is still pending it returns the request (State == StatePending) and no
// error. The token is returned exactly once.
func (g *Gate) Claim(id string) (ClaimResult, error) {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	res, err := g.claimLocked(id, now, &evs)
	g.mu.Unlock()
	g.emit(evs)
	return res, err
}

func (g *Gate) claimLocked(id string, now time.Time, evs *[]Event) (ClaimResult, error) {
	r, ok := g.requests[id]
	if !ok {
		return ClaimResult{}, ErrUnknownRequest
	}
	switch r.State {
	case StatePending:
		return ClaimResult{Request: r.Request}, nil
	case StateDenied:
		return ClaimResult{Request: r.Request}, ErrDenied
	case StateExpired:
		return ClaimResult{Request: r.Request}, ErrRequestExpired
	case StateClaimed:
		return ClaimResult{Request: r.Request}, ErrAlreadyClaimed
	case StateApproved:
	default:
		return ClaimResult{}, errBadState
	}

	token := tokenPrefix + randomID(32)
	h := sha256.Sum256([]byte(token))
	s := &session{
		Session: Session{
			ID:          "ses_" + randomID(10),
			RequestCode: r.Code,
			Reason:      r.Reason,
			ApprovedVia: r.ApprovedVia,
			CreatedAt:   now,
			LastUsedAt:  now,
		},
		tokenHash:     h,
		lastPersisted: now,
	}
	g.fillExpiry(&s.Session)
	if g.persist != nil {
		if err := g.persist.SaveSession(SessionRecord{Session: s.Session, TokenHash: h}); err != nil {
			// Fail closed: a session we cannot persist could not be revoked
			// across a restart reliably, and the store is likely broken.
			return ClaimResult{Request: r.Request}, fmt.Errorf("%w: %v", ErrPersist, err)
		}
	}
	g.sessions[h] = s
	g.byID[s.ID] = s
	r.State = StateClaimed
	r.SessionID = s.ID
	r.ExpiresAt = now
	rs, ss := r.Request, s.Session
	*evs = append(*evs,
		Event{Kind: EventRequestUpdated, Request: &rs},
		Event{Kind: EventSessionStarted, Session: &ss})
	return ClaimResult{Request: rs, Token: token, Session: &ss}, nil
}

// StartDirect opens a session without a pending phase, for approvals that
// arrive together with the request (an authenticator code passed to
// start_session up front). No EventRequestCreated is emitted, so no push
// notification is sent.
func (g *Gate) StartDirect(reason, origin string, via Method) (ClaimResult, error) {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	r := &request{Request: Request{
		ID:          "req_" + randomID(16),
		Code:        verificationCode(),
		Reason:      truncate(strings.TrimSpace(reason), 300),
		Origin:      origin,
		State:       StateApproved,
		ApprovedVia: via,
		CreatedAt:   now,
		ExpiresAt:   now.Add(g.cfg.ClaimTTL),
	}}
	g.requests[r.ID] = r
	res, err := g.claimLocked(r.ID, now, &evs)
	if err != nil {
		delete(g.requests, r.ID)
	}
	g.mu.Unlock()
	g.emit(evs)
	return res, err
}

// Authorize checks a session token and records the use. It returns
// ErrInvalidToken or *SessionEndedError on failure.
func (g *Gate) Authorize(token string) (Session, error) {
	h, ok := hashToken(token)
	if !ok {
		return Session{}, ErrInvalidToken
	}
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	s, ok := g.sessions[h]
	if !ok {
		var err error = ErrInvalidToken
		if ts, ok := g.tombstones[h]; ok {
			err = &SessionEndedError{Reason: ts.reason}
		}
		g.mu.Unlock()
		g.emit(evs)
		return Session{}, err
	}
	s.LastUsedAt = now
	g.fillExpiry(&s.Session)
	if g.persist != nil && now.Sub(s.lastPersisted) >= 30*time.Second {
		// Best effort: the in-memory copy is authoritative. A stale DB copy
		// only makes a restored session look more idle, never less.
		if err := g.persist.SaveSession(SessionRecord{Session: s.Session, TokenHash: h}); err == nil {
			s.lastPersisted = now
		}
	}
	snap := s.Session
	g.mu.Unlock()
	g.emit(evs)
	return snap, nil
}

// EndByToken ends the session identified by token (end_session).
func (g *Gate) EndByToken(token string) (Session, error) {
	h, ok := hashToken(token)
	if !ok {
		return Session{}, ErrInvalidToken
	}
	g.mu.Lock()
	evs := g.sweepLocked(g.now())
	s, ok := g.sessions[h]
	if !ok {
		var err error = ErrInvalidToken
		if ts, ok := g.tombstones[h]; ok {
			err = &SessionEndedError{Reason: ts.reason}
		}
		g.mu.Unlock()
		g.emit(evs)
		return Session{}, err
	}
	evs = append(evs, g.endLocked(s, EndedByClient, g.now()))
	snap := s.Session
	g.mu.Unlock()
	g.emit(evs)
	return snap, nil
}

// Revoke ends a session by its public id.
func (g *Gate) Revoke(sessionID string) error {
	g.mu.Lock()
	evs := g.sweepLocked(g.now())
	s, ok := g.byID[sessionID]
	if !ok {
		g.mu.Unlock()
		g.emit(evs)
		return ErrUnknownSession
	}
	evs = append(evs, g.endLocked(s, EndedByOwner, g.now()))
	g.mu.Unlock()
	g.emit(evs)
	return nil
}

// RevokeAll ends every session and denies every pending request. It returns
// the number of sessions ended.
func (g *Gate) RevokeAll() int {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	n := 0
	for _, s := range g.byID {
		evs = append(evs, g.endLocked(s, EndedByOwner, now))
		n++
	}
	for _, r := range g.requests {
		if r.State == StatePending || r.State == StateApproved {
			r.State = StateDenied
			r.ExpiresAt = now
			snap := r.Request
			evs = append(evs, Event{Kind: EventRequestUpdated, Request: &snap})
		}
	}
	g.mu.Unlock()
	g.emit(evs)
	return n
}

// Sessions returns all active sessions, oldest first.
func (g *Gate) Sessions() []Session {
	g.mu.Lock()
	evs := g.sweepLocked(g.now())
	out := make([]Session, 0, len(g.byID))
	for _, s := range g.byID {
		out = append(out, s.Session)
	}
	g.mu.Unlock()
	g.emit(evs)
	slices.SortFunc(out, func(a, b Session) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// Sweep expires stale requests and sessions. Call it periodically so that
// expiry events are emitted (and the tray updates) even without traffic.
func (g *Gate) Sweep() {
	g.mu.Lock()
	evs := g.sweepLocked(g.now())
	g.mu.Unlock()
	g.emit(evs)
}

func (g *Gate) sweepLocked(now time.Time) []Event {
	var evs []Event
	for id, r := range g.requests {
		switch r.State {
		case StatePending, StateApproved:
			if !now.Before(r.ExpiresAt) {
				r.State = StateExpired
				snap := r.Request
				evs = append(evs, Event{Kind: EventRequestUpdated, Request: &snap})
			}
		default:
			// Keep finished requests around for a while so that a late
			// start_session(request_id) gets a meaningful answer.
			if now.Sub(r.ExpiresAt) > time.Hour {
				delete(g.requests, id)
			}
		}
	}
	for _, s := range g.byID {
		if reason := g.endReasonLocked(s, now); reason != "" {
			evs = append(evs, g.endLocked(s, reason, now))
		}
	}
	for h, ts := range g.tombstones {
		if now.Sub(ts.at) > tombstoneRetention {
			delete(g.tombstones, h)
		}
	}
	return evs
}

func (g *Gate) endReasonLocked(s *session, now time.Time) EndReason {
	switch {
	case !now.Before(s.CreatedAt.Add(g.cfg.MaxLifetime)):
		return EndedLifetime
	case !now.Before(s.LastUsedAt.Add(g.cfg.IdleTimeout)):
		return EndedIdle
	}
	return ""
}

func (g *Gate) endLocked(s *session, reason EndReason, now time.Time) Event {
	delete(g.sessions, s.tokenHash)
	delete(g.byID, s.ID)
	if len(g.tombstones) >= maxTombstones {
		for h := range g.tombstones { // drop an arbitrary one
			delete(g.tombstones, h)
			break
		}
	}
	g.tombstones[s.tokenHash] = tombstone{reason: reason, at: now}
	if g.persist != nil {
		// If this fails the session would be restored on the next start;
		// New() re-checks expiry, and revocation is also recorded in the
		// tombstone for this run. Surface the error via the audit log.
		_ = g.persist.DeleteSession(s.ID)
	}
	snap := s.Session
	return Event{Kind: EventSessionEnded, Session: &snap, EndReason: reason}
}

func (g *Gate) fillExpiry(s *Session) {
	s.EndsAt = s.CreatedAt.Add(g.cfg.MaxLifetime)
	s.IdleExpiresAt = s.LastUsedAt.Add(g.cfg.IdleTimeout)
	if s.IdleExpiresAt.After(s.EndsAt) {
		s.IdleExpiresAt = s.EndsAt
	}
}

func hashToken(token string) ([32]byte, bool) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, tokenPrefix) || len(token) > 128 {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(token)), true
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func randomID(n int) string {
	return strings.ToLower(b32.EncodeToString(randomBytes(n)))
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return b
}

// codeAlphabet omits characters that are easy to confuse (0/O, 1/I/L).
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// NewCode returns a verification code like "K7Q-4MZ". Other approval flows
// (OAuth consent) use the same format.
func NewCode() string { return verificationCode() }

// verificationCode returns a code like "K7Q-4MZ" (~29.7 bits). It is not a
// secret: it lets the owner match the request on the phone with the one
// Claude reported.
func verificationCode() string {
	out := make([]byte, 0, 7)
	for len(out) < 7 {
		if len(out) == 3 {
			out = append(out, '-')
			continue
		}
		c := int(randomBytes(1)[0])
		if c >= 256-256%len(codeAlphabet) { // rejection sampling avoids modulo bias
			continue
		}
		out = append(out, codeAlphabet[c%len(codeAlphabet)])
	}
	return string(out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
