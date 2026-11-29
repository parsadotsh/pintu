// Package ratelimit provides a keyed token-bucket limiter and a failure
// lockout with exponential backoff. Both are safe for concurrent use and take
// an injectable clock so they can be tested deterministically.
package ratelimit

import (
	"sync"
	"time"
)

// Clock returns the current time.
type Clock func() time.Time

// maxKeys bounds memory use when keys are attacker-controlled (e.g. IPs).
const maxKeys = 10000

// Limiter is a keyed token bucket.
type Limiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	now     Clock
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewLimiter returns a limiter that allows ratePerSec events per second per
// key with bursts of up to burst events.
func NewLimiter(ratePerSec float64, burst int, now Clock) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{rate: ratePerSec, burst: float64(burst), now: now, buckets: map[string]*bucket{}}
}

// Allow reports whether an event for key may happen now, consuming a token if so.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxKeys {
			l.pruneLocked(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = min(l.burst, b.tokens+el*l.rate)
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// pruneLocked drops full buckets (indistinguishable from absent ones). If
// that is not enough, it drops everything: failing open on memory pressure
// for a rate limiter is preferable to unbounded growth; the global limiter
// and lockouts still apply.
func (l *Limiter) pruneLocked(now time.Time) {
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) >= maxKeys {
		clear(l.buckets)
	}
}

// LockoutPolicy configures a Lockout.
type LockoutPolicy struct {
	// MaxFailures within Window trigger a lock.
	MaxFailures int
	Window      time.Duration
	// BaseLock is the first lock duration; each subsequent lock doubles it
	// up to MaxLock. Success resets the escalation.
	BaseLock time.Duration
	MaxLock  time.Duration
}

// Lockout tracks failures per key and locks keys that fail too often.
type Lockout struct {
	mu      sync.Mutex
	p       LockoutPolicy
	now     Clock
	entries map[string]*lockEntry
}

type lockEntry struct {
	failures    int
	windowStart time.Time
	lockedUntil time.Time
	level       int // number of locks so far (for escalation)
	lastLock    time.Time
}

// NewLockout returns a Lockout using policy p.
func NewLockout(p LockoutPolicy, now Clock) *Lockout {
	if now == nil {
		now = time.Now
	}
	if p.MaxFailures < 1 {
		p.MaxFailures = 1
	}
	if p.MaxLock < p.BaseLock {
		p.MaxLock = p.BaseLock
	}
	return &Lockout{p: p, now: now, entries: map[string]*lockEntry{}}
}

// Check reports whether key is currently allowed to attempt, and if not, how
// long until it is.
func (l *Lockout) Check(key string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, found := l.entries[key]
	if !found {
		return true, 0
	}
	now := l.now()
	if now.Before(e.lockedUntil) {
		return false, e.lockedUntil.Sub(now)
	}
	return true, 0
}

// Fail records a failed attempt for key. It reports whether this failure
// caused the key to become locked.
func (l *Lockout) Fail(key string) (lockedNow bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e, ok := l.entries[key]
	if !ok {
		if len(l.entries) >= maxKeys {
			l.pruneLocked(now)
		}
		e = &lockEntry{windowStart: now}
		l.entries[key] = e
	}
	if now.Before(e.lockedUntil) {
		return false // already locked; attempts while locked are rejected before reaching here
	}
	// Escalation decays: if the last lock was long ago, start over.
	if e.level > 0 && now.Sub(e.lastLock) > 24*time.Hour+l.p.MaxLock {
		e.level = 0
	}
	if now.Sub(e.windowStart) > l.p.Window {
		e.failures = 0
		e.windowStart = now
	}
	e.failures++
	if e.failures < l.p.MaxFailures {
		return false
	}
	d := l.p.BaseLock
	for i := 0; i < e.level && d < l.p.MaxLock; i++ {
		d *= 2
	}
	d = min(d, l.p.MaxLock)
	e.lockedUntil = now.Add(d)
	e.lastLock = now
	e.level++
	e.failures = 0
	e.windowStart = now
	return true
}

// Succeed clears failure state for key.
func (l *Lockout) Succeed(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

func (l *Lockout) pruneLocked(now time.Time) {
	for k, e := range l.entries {
		if !now.Before(e.lockedUntil) && now.Sub(e.windowStart) > l.p.Window && e.level == 0 {
			delete(l.entries, k)
		}
	}
	// Never drop locked entries: an attacker must not be able to unlock
	// themselves by flooding new keys. If still full, drop unlocked ones.
	if len(l.entries) >= maxKeys {
		for k, e := range l.entries {
			if !now.Before(e.lockedUntil) {
				delete(l.entries, k)
			}
		}
	}
}
