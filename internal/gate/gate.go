// Package gate decides whether a tool call is allowed. Pintu is locked
// until the owner unlocks it for one of the connected apps (an OAuth grant,
// such as Claude); it locks again after a while without use, at its maximum
// time, or when the owner or the app locks it. Each unlock is a session.
//
// An app asks with a request:
//
//	pending ──approve──▶ approved ──claim──▶ claimed (the app is unlocked)
//	   │                    │
//	   └─deny/expire─▶ denied/expired   └─claim TTL─▶ expired
//
// The owner can also unlock an app directly (Unlock), e.g. from the menu
// bar. There are no tokens: an unlock applies to every request the app
// makes (all of its chats), which is what the owner is told.
package gate

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"github.com/parsadotsh/pintu/internal/localauth"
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
		return "on the computer (" + localauth.Name + ")"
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
	PendingTTL time.Duration // how long a request waits for approval
	ClaimTTL   time.Duration // how long an approval waits to be claimed
	// IdlePresets are the two "lock after idle" choices offered when
	// unlocking; the first is the default (also for unlocks that don't
	// choose, like an authenticator code).
	IdlePresets [2]time.Duration
	// MaxLifetime: an unlock ends this long after it started, regardless
	// (or after its idle window, if the owner chose a longer one).
	MaxLifetime     time.Duration
	MaxPending      int // concurrent pending requests
	MaxCodeAttempts int // wrong TOTP codes before a request is denied
}

// DefaultConfig returns the defaults documented in docs/architecture.md.
func DefaultConfig() Config {
	return Config{
		PendingTTL:      10 * time.Minute,
		ClaimTTL:        10 * time.Minute,
		IdlePresets:     [2]time.Duration{5 * time.Minute, 15 * time.Minute},
		MaxLifetime:     8 * time.Hour,
		MaxPending:      3,
		MaxCodeAttempts: 3,
	}
}

// App is a connected app: an OAuth grant (one per app the owner connected),
// or the connector itself when it doesn't use OAuth.
type App struct {
	ID   string `json:"id"`
	Name string `json:"name"` // e.g. "Claude"
}

// Request is a snapshot of an unlock request.
type Request struct {
	ID          string    `json:"id"`
	App         App       `json:"app"`                    // the app asking
	Code        string    `json:"code"`                   // verification code shown to the user, e.g. "K7Q-4MZ"
	Reason      string    `json:"reason"`                 // free text from Claude
	Origin      string    `json:"origin"`                 // where the request came from (source IP)
	IdleSeconds int64     `json:"idle_seconds,omitempty"` // chosen when approving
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

// Session is a snapshot of an unlock.
type Session struct {
	ID          string `json:"id"`
	App         App    `json:"app"`
	RequestCode string `json:"request_code,omitempty"` // "" when unlocked directly
	RequestID   string `json:"request_id,omitempty"`   // the request that started it
	Reason      string `json:"reason"`
	ApprovedVia Method `json:"approved_via"`
	// IdleSeconds: it locks after this long without a call.
	IdleSeconds int64     `json:"idle_seconds"`
	CreatedAt   time.Time `json:"created_at"`
	LastUsedAt  time.Time `json:"last_used_at"`
	// EndsAt is the absolute end (CreatedAt + MaxLifetime).
	EndsAt time.Time `json:"ends_at"`
	// IdleExpiresAt is when it locks if it is not used again.
	IdleExpiresAt time.Time `json:"idle_expires_at"`
}

// SessionRecord is what gets persisted.
type SessionRecord struct {
	Session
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
	// Claimed: an EventRequestUpdated whose request was answered by an
	// unlock (Session); Started says whether the request started it.
	Claimed, Started bool
	// EndReason is set for EventSessionEnded.
	EndReason EndReason
}

// EndReason says why a session ended.
type EndReason string

const (
	EndedByClient  EndReason = "locked by the app"
	EndedByOwner   EndReason = "locked by the owner"
	EndedIdle      EndReason = "locked after being idle"
	EndedLifetime  EndReason = "reached its maximum unlock time"
	EndedOnRestore EndReason = "locked while Pintu was not running"
)

// Errors. Messages are written to be shown to Claude, which relays them.
var (
	ErrUnknownRequest = errors.New("unknown request_id; call unlock without request_id to ask the user again")
	ErrTooManyPending = errors.New("too many unlock requests are already waiting; ask the user to unlock or deny them first")
	ErrNotPending     = errors.New("this request is no longer waiting for the user")
	ErrDenied         = errors.New("the user denied this unlock request")
	ErrRequestExpired = errors.New("this unlock request expired; call unlock to ask again")
	ErrRelocked       = errors.New("this request was approved, but Pintu has locked again since; call unlock to ask again")
	ErrUnknownSession = errors.New("no such unlock")
	ErrPersist        = errors.New("could not save the unlock")
	errBadState       = errors.New("internal: request in unexpected state")
)

// Locks are remembered per app for a day, so that a call after one gets
// "locked after being idle" rather than just "locked".
const lockMemory = 24 * time.Hour

// LockedError is returned by Authorize when the app isn't unlocked. Reason
// says how its last unlock ended ("" if there was none recently).
type LockedError struct {
	App    App
	Reason EndReason
}

func (e *LockedError) Error() string {
	if e.Reason == "" {
		return "Pintu is locked"
	}
	return "Pintu is locked (" + string(e.Reason) + ")"
}

type request struct {
	Request
	codeFailures int
}

type session struct {
	Session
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
	// OnClaimed, if set, is told (outside the lock) when a request is
	// answered by an unlock: its approval (started), or a direct unlock
	// while it waited. It is where the chat that asked becomes a chat.
	OnClaimed func(r Request, s Session, started bool)

	// changed is closed (and replaced) whenever a request changes, so that
	// Wait can block until a decision.
	chMu    sync.Mutex
	changed chan struct{}

	mu         sync.Mutex
	requests   map[string]*request
	byApp      map[string]*session // the unlock of each app
	byID       map[string]*session
	tombstones map[string]tombstone // by app: how its last unlock ended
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
		byApp:      map[string]*session{},
		byID:       map[string]*session{},
		tombstones: map[string]tombstone{},
	}
	t := now()
	for _, r := range restored {
		s := &session{Session: r.Session, lastPersisted: r.LastUsedAt}
		// Sessions from before unlocks were per app (no app) end too.
		if r.App.ID == "" || g.byApp[r.App.ID] != nil || g.endReasonLocked(s, t) != "" {
			if r.App.ID != "" {
				g.tombstones[r.App.ID] = tombstone{reason: EndedOnRestore, at: t}
			}
			if p != nil {
				_ = p.DeleteSession(r.ID)
			}
			continue
		}
		g.byApp[r.App.ID] = s
		g.byID[r.ID] = s
	}
	return g
}

// Config returns the gate's configuration.
func (g *Gate) Config() Config {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg
}

// MaxIdle is the longest idle window an owner can choose.
const MaxIdle = 999 * time.Minute

// SetIdlePresets changes the two "lock after idle" choices (each between a
// minute and MaxIdle). Unlocks already running keep theirs.
func (g *Gate) SetIdlePresets(p [2]time.Duration) error {
	for _, d := range p {
		if d < time.Minute || d > MaxIdle {
			return fmt.Errorf("idle presets must be between 1 and %d minutes", int(MaxIdle/time.Minute))
		}
	}
	g.mu.Lock()
	g.cfg.IdlePresets = p
	g.mu.Unlock()
	return nil
}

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
	for _, e := range evs {
		if e.Claimed && g.OnClaimed != nil {
			g.OnClaimed(*e.Request, *e.Session, e.Started)
		}
		if g.OnEvent != nil {
			g.OnEvent(e)
		}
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

// CreateRequest creates a pending unlock request from app.
func (g *Gate) CreateRequest(app App, reason, origin string) (Request, error) {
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
		App:       app,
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

// Approve approves a pending request and unlocks its app right away: the
// chat that asked simply carries on (its next call works). idle is how long
// the unlock lasts without use (0: the default). If the unlock can't be
// started (the store failed), the request stays approved and a claim
// retries.
func (g *Gate) Approve(id string, via Method, idle time.Duration) (Request, error) {
	r, err := g.transition(id, func(r *request, now time.Time) error {
		r.State = StateApproved
		r.ApprovedVia = via
		r.IdleSeconds = int64(g.idle(idle) / time.Second)
		r.ExpiresAt = now.Add(g.cfg.ClaimTTL)
		return nil
	})
	if err != nil {
		return r, err
	}
	if res, err := g.Claim(id); err == nil {
		r = res.Request
	}
	return r, nil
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
	// Session is the app's unlock, once the request is approved. Started
	// says whether this call started it (rather than it being unlocked
	// already).
	Session *Session
	Started bool
}

// Claim turns an approved request into its app's unlock. For a request that
// is still pending it returns the request (State == StatePending) and no
// error. Claiming again returns the same unlock while it lasts.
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
		if s := g.byApp[r.App.ID]; s != nil && s.ID == r.SessionID {
			ss := s.Session
			return ClaimResult{Request: r.Request, Session: &ss}, nil
		}
		return ClaimResult{Request: r.Request}, ErrRelocked
	case StateApproved:
	default:
		return ClaimResult{}, errBadState
	}
	// Already unlocked (say, from the menu bar while the request waited):
	// this request joins that unlock.
	if s := g.byApp[r.App.ID]; s != nil {
		r.State, r.SessionID, r.ExpiresAt = StateClaimed, s.ID, now
		rs, ss := r.Request, s.Session
		*evs = append(*evs, Event{Kind: EventRequestUpdated, Request: &rs, Session: &ss, Claimed: true})
		return ClaimResult{Request: rs, Session: &ss}, nil
	}
	s, err := g.startLocked(r.App, r.Reason, r.Code, r.ApprovedVia, time.Duration(r.IdleSeconds)*time.Second, now, r.ID)
	if err != nil {
		return ClaimResult{Request: r.Request}, err
	}
	r.State, r.SessionID, r.ExpiresAt = StateClaimed, s.ID, now
	rs, ss := r.Request, s.Session
	*evs = append(*evs,
		Event{Kind: EventRequestUpdated, Request: &rs, Session: &ss, Claimed: true, Started: true},
		Event{Kind: EventSessionStarted, Session: &ss})
	return ClaimResult{Request: rs, Session: &ss, Started: true}, nil
}

func (g *Gate) startLocked(app App, reason, code string, via Method, idle time.Duration, now time.Time, requestID string) (*session, error) {
	s := &session{
		Session: Session{
			ID:          "ses_" + randomID(10),
			App:         app,
			RequestCode: code,
			RequestID:   requestID,
			Reason:      reason,
			ApprovedVia: via,
			IdleSeconds: int64(g.idle(idle) / time.Second),
			CreatedAt:   now,
			LastUsedAt:  now,
		},
		lastPersisted: now,
	}
	g.fillExpiry(&s.Session)
	if g.persist != nil {
		if err := g.persist.SaveSession(SessionRecord{Session: s.Session}); err != nil {
			// Fail closed: an unlock we cannot persist could not be ended
			// across a restart reliably, and the store is likely broken.
			return nil, fmt.Errorf("%w: %v", ErrPersist, err)
		}
	}
	g.byApp[app.ID] = s
	g.byID[s.ID] = s
	return s, nil
}

// idle is the idle window for a choice (0: the default), kept between a
// minute and the maximum unlock time.
func (g *Gate) idle(d time.Duration) time.Duration {
	if d <= 0 {
		d = g.cfg.IdlePresets[0]
	}
	return min(max(d, time.Minute), MaxIdle)
}

// Unlock unlocks app directly: by the owner (menu bar, phone) or with an
// authenticator code passed up front. If it is unlocked already, the unlock
// is renewed with the new idle window. No request (and so no notification)
// is involved.
func (g *Gate) Unlock(app App, reason string, via Method, idle time.Duration) (Session, error) {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	if s := g.byApp[app.ID]; s != nil {
		s.LastUsedAt = now
		s.IdleSeconds = int64(g.idle(idle) / time.Second)
		g.fillExpiry(&s.Session)
		if g.persist != nil {
			_ = g.persist.SaveSession(SessionRecord{Session: s.Session})
		}
		g.joinPendingLocked(s, now, &evs)
		snap := s.Session
		g.mu.Unlock()
		g.emit(evs)
		return snap, nil
	}
	s, err := g.startLocked(app, truncate(strings.TrimSpace(reason), 300), "", via, idle, now, "")
	if err != nil {
		g.mu.Unlock()
		g.emit(evs)
		return Session{}, err
	}
	snap := s.Session
	evs = append(evs, Event{Kind: EventSessionStarted, Session: &snap})
	g.joinPendingLocked(s, now, &evs)
	g.mu.Unlock()
	g.emit(evs)
	return snap, nil
}

// joinPendingLocked settles the app's pending requests with its unlock: once
// the owner unlocks the app directly, a chat waiting on a request gets the
// unlock right away instead of waiting for an approval that won't come.
func (g *Gate) joinPendingLocked(s *session, now time.Time, evs *[]Event) {
	for _, r := range g.requests {
		if r.State == StatePending && r.App.ID == s.App.ID {
			r.State, r.SessionID, r.ExpiresAt = StateClaimed, s.ID, now
			rs, ss := r.Request, s.Session
			*evs = append(*evs, Event{Kind: EventRequestUpdated, Request: &rs, Session: &ss, Claimed: true})
		}
	}
}

// Unlocked returns app's unlock, if it has one (without counting as use).
func (g *Gate) Unlocked(appID string) (Session, bool) {
	g.mu.Lock()
	evs := g.sweepLocked(g.now())
	s, ok := g.byApp[appID]
	var snap Session
	if ok {
		snap = s.Session
	}
	g.mu.Unlock()
	g.emit(evs)
	return snap, ok
}

// Authorize checks that app is unlocked and records the use. It returns a
// *LockedError when it isn't.
func (g *Gate) Authorize(app App) (Session, error) {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	s, ok := g.byApp[app.ID]
	if !ok {
		err := &LockedError{App: app, Reason: g.tombstones[app.ID].reason}
		g.mu.Unlock()
		g.emit(evs)
		return Session{}, err
	}
	s.LastUsedAt = now
	g.fillExpiry(&s.Session)
	if g.persist != nil && now.Sub(s.lastPersisted) >= 30*time.Second {
		// Best effort: the in-memory copy is authoritative. A stale DB copy
		// only makes a restored unlock look more idle, never less.
		if err := g.persist.SaveSession(SessionRecord{Session: s.Session}); err == nil {
			s.lastPersisted = now
		}
	}
	snap := s.Session
	g.mu.Unlock()
	g.emit(evs)
	return snap, nil
}

// Lock locks app (the lock tool). It returns false if it wasn't unlocked.
func (g *Gate) Lock(appID string) (Session, bool) {
	g.mu.Lock()
	now := g.now()
	evs := g.sweepLocked(now)
	s, ok := g.byApp[appID]
	var snap Session
	if ok {
		snap = s.Session
		evs = append(evs, g.endLocked(s, EndedByClient, now))
	}
	g.mu.Unlock()
	g.emit(evs)
	return snap, ok
}

// Revoke ends an unlock by its id (the owner's Lock).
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

// RevokeAll locks every app and denies every pending request. It returns
// the number of unlocks ended.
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

// Sessions returns all unlocks, oldest first.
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
	for app, ts := range g.tombstones {
		if now.Sub(ts.at) > lockMemory {
			delete(g.tombstones, app)
		}
	}
	return evs
}

func (g *Gate) endReasonLocked(s *session, now time.Time) EndReason {
	switch {
	case !now.Before(s.CreatedAt.Add(g.lifetime(s.Session))):
		return EndedLifetime
	case !now.Before(s.LastUsedAt.Add(time.Duration(s.IdleSeconds) * time.Second)):
		return EndedIdle
	}
	return ""
}

func (g *Gate) endLocked(s *session, reason EndReason, now time.Time) Event {
	delete(g.byApp, s.App.ID)
	delete(g.byID, s.ID)
	g.tombstones[s.App.ID] = tombstone{reason: reason, at: now}
	if g.persist != nil {
		// If this fails the unlock would be restored on the next start;
		// New() re-checks expiry.
		_ = g.persist.DeleteSession(s.ID)
	}
	snap := s.Session
	return Event{Kind: EventSessionEnded, Session: &snap, EndReason: reason}
}

// lifetime is how long an unlock can last: the maximum, or its idle window
// if the owner chose a longer one (an unlock never says "locks after 10
// hours idle, or 8 hours at most").
func (g *Gate) lifetime(s Session) time.Duration {
	return max(g.cfg.MaxLifetime, time.Duration(s.IdleSeconds)*time.Second)
}

func (g *Gate) fillExpiry(s *Session) {
	if s.IdleSeconds <= 0 {
		s.IdleSeconds = int64(g.cfg.IdlePresets[0] / time.Second)
	}
	s.EndsAt = s.CreatedAt.Add(g.lifetime(*s))
	s.IdleExpiresAt = s.LastUsedAt.Add(time.Duration(s.IdleSeconds) * time.Second)
	if s.IdleExpiresAt.After(s.EndsAt) {
		s.IdleExpiresAt = s.EndsAt
	}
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
