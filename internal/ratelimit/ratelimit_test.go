package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func TestLimiterBurstAndRefill(t *testing.T) {
	c := newClock()
	l := NewLimiter(1, 3, c.Now)
	for i := 0; i < 3; i++ {
		if !l.Allow("a") {
			t.Fatalf("event %d within burst rejected", i)
		}
	}
	if l.Allow("a") {
		t.Fatal("event beyond burst allowed")
	}
	if !l.Allow("b") {
		t.Fatal("keys must be independent")
	}
	c.Advance(999 * time.Millisecond)
	if l.Allow("a") {
		t.Fatal("refilled too early")
	}
	c.Advance(time.Millisecond)
	if !l.Allow("a") {
		t.Fatal("not refilled after 1s")
	}
	c.Advance(time.Hour)
	for i := 0; i < 3; i++ {
		if !l.Allow("a") {
			t.Fatalf("burst not restored (event %d)", i)
		}
	}
	if l.Allow("a") {
		t.Fatal("refill exceeded burst")
	}
}

func TestLimiterClockGoingBackwards(t *testing.T) {
	c := newClock()
	l := NewLimiter(1, 1, c.Now)
	l.Allow("a")
	c.Advance(-time.Hour)
	if l.Allow("a") {
		t.Fatal("clock going backwards must not refill")
	}
}

func TestLimiterPruneBounded(t *testing.T) {
	c := newClock()
	l := NewLimiter(1, 1, c.Now)
	for i := 0; i < maxKeys+100; i++ {
		l.Allow(fmt.Sprint(i))
	}
	if len(l.buckets) > maxKeys {
		t.Fatalf("buckets grew to %d", len(l.buckets))
	}
}

var policy = LockoutPolicy{MaxFailures: 3, Window: 10 * time.Minute, BaseLock: time.Minute, MaxLock: 8 * time.Minute}

func TestLockoutLocksAfterMaxFailures(t *testing.T) {
	c := newClock()
	l := NewLockout(policy, c.Now)
	if l.Fail("k") || l.Fail("k") {
		t.Fatal("locked too early")
	}
	if ok, _ := l.Check("k"); !ok {
		t.Fatal("should still be allowed after 2 failures")
	}
	if !l.Fail("k") {
		t.Fatal("third failure should lock")
	}
	ok, retry := l.Check("k")
	if ok || retry != time.Minute {
		t.Fatalf("Check = %v, %v; want locked for 1m", ok, retry)
	}
	if ok, _ := l.Check("other"); !ok {
		t.Fatal("other keys must not be affected")
	}
	c.Advance(time.Minute)
	if ok, _ := l.Check("k"); !ok {
		t.Fatal("lock should expire")
	}
}

func TestLockoutEscalatesAndCaps(t *testing.T) {
	c := newClock()
	l := NewLockout(policy, c.Now)
	want := []time.Duration{1, 2, 4, 8, 8, 8}
	for i, w := range want {
		for j := 0; j < 3; j++ {
			l.Fail("k")
		}
		_, retry := l.Check("k")
		if retry != w*time.Minute {
			t.Fatalf("lock %d: retry=%v want %v", i, retry, w*time.Minute)
		}
		c.Advance(retry)
	}
}

func TestLockoutSuccessResets(t *testing.T) {
	c := newClock()
	l := NewLockout(policy, c.Now)
	for j := 0; j < 3; j++ {
		l.Fail("k")
	}
	c.Advance(time.Minute)
	l.Succeed("k")
	l.Fail("k")
	l.Fail("k")
	if ok, _ := l.Check("k"); !ok {
		t.Fatal("success should reset failure count")
	}
	l.Fail("k")
	if _, retry := l.Check("k"); retry != time.Minute {
		t.Fatalf("success should reset escalation; retry=%v", retry)
	}
}

func TestLockoutWindowExpires(t *testing.T) {
	c := newClock()
	l := NewLockout(policy, c.Now)
	l.Fail("k")
	l.Fail("k")
	c.Advance(policy.Window + time.Second)
	if l.Fail("k") {
		t.Fatal("failures outside window must not count")
	}
}

func TestLockoutFloodDoesNotUnlock(t *testing.T) {
	c := newClock()
	l := NewLockout(policy, c.Now)
	for j := 0; j < 3; j++ {
		l.Fail("victim")
	}
	for i := 0; i < maxKeys+50; i++ {
		l.Fail(fmt.Sprint("flood", i))
	}
	if ok, _ := l.Check("victim"); ok {
		t.Fatal("flooding keys must not evict a locked entry")
	}
}
