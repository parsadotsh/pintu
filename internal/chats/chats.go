// Package chats keeps the chats that use Pintu, so that the activity log
// can be grouped by chat. Each chat gets an ID from the unlock tool and
// passes it (pintu_chat) on every call.
//
// A chat ID groups activity; it grants nothing. Access is per app (package
// gate): while Claude is unlocked, any of its chats can use the computer,
// whatever ID it passes. An ID belongs to the app it was given to, so one
// app can't file its calls under another's chats.
package chats

import (
	"crypto/rand"
	"encoding/base32"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/parsadotsh/session-gate/internal/gate"
)

// Chat is one chat that has used Pintu.
type Chat struct {
	ID         string    `json:"id"`
	App        gate.App  `json:"app"`
	Title      string    `json:"title"` // what it said it wanted when it asked ("" if nothing)
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// Persister stores chats so their IDs keep working across restarts.
type Persister interface {
	SaveChat(Chat) error
	DeleteChat(id string) error
}

// Retention: a chat unused for this long is forgotten (its ID stops
// working; its activity stays in the log).
const Retention = 7 * 24 * time.Hour

// Registry is the set of known chats. Create with New.
type Registry struct {
	now     func() time.Time
	persist Persister

	mu    sync.Mutex
	byID  map[string]*Chat
	saved map[string]time.Time // when each chat was last persisted
}

// New creates a registry with the chats restored from a previous run.
func New(now func() time.Time, p Persister, restored []Chat) *Registry {
	if now == nil {
		now = time.Now
	}
	r := &Registry{now: now, persist: p, byID: map[string]*Chat{}, saved: map[string]time.Time{}}
	t := now()
	for _, c := range restored {
		if c.ID == "" || t.Sub(c.LastUsedAt) > Retention {
			if p != nil {
				_ = p.DeleteChat(c.ID)
			}
			continue
		}
		c := c
		r.byID[c.ID] = &c
		r.saved[c.ID] = c.LastUsedAt
	}
	return r
}

// Start begins a chat for app, titled with what it asked for.
func (r *Registry) Start(app gate.App, title string) Chat { return r.StartAs(NewID(), app, title) }

// StartAs begins a chat with an ID reserved earlier (NewID): a chat that
// asked to unlock gets its ID with the request, but only becomes a chat
// once the unlock succeeds. If the chat exists already, it is returned.
func (r *Registry) StartAs(id string, app gate.App, title string) Chat {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.byID[id]; ok && c.App.ID == app.ID {
		return *c
	}
	t := r.now()
	c := &Chat{ID: id, App: app, Title: truncate(strings.TrimSpace(title), 120), CreatedAt: t, LastUsedAt: t}
	r.byID[c.ID] = c
	r.saveLocked(c, true)
	return *c
}

// Use looks up the chat with this ID for app and records the use. ok is
// false for an ID Pintu never gave out, one that was forgotten, or one that
// belongs to another app.
func (r *Registry) Use(id string, app gate.App) (Chat, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.byID[strings.TrimSpace(id)]
	if !ok || c.App.ID != app.ID {
		return Chat{}, false
	}
	c.LastUsedAt = r.now()
	r.saveLocked(c, false)
	return *c, true
}

// Retitle gives a chat a title if it has none yet (a chat that first asked
// without a reason, then said what it was doing).
func (r *Registry) Retitle(id, title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.byID[id]; ok && c.Title == "" && strings.TrimSpace(title) != "" {
		c.Title = truncate(strings.TrimSpace(title), 120)
		r.saveLocked(c, true)
	}
}

// Get returns a chat by ID.
func (r *Registry) Get(id string) (Chat, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.byID[id]
	if !ok {
		return Chat{}, false
	}
	return *c, true
}

// List returns the chats used since since, most recently used first.
func (r *Registry) List(since time.Time) []Chat {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked()
	var out []Chat
	for _, c := range r.byID {
		if !c.LastUsedAt.Before(since) {
			out = append(out, *c)
		}
	}
	slices.SortFunc(out, func(a, b Chat) int { return b.LastUsedAt.Compare(a.LastUsedAt) })
	return out
}

func (r *Registry) sweepLocked() {
	t := r.now()
	for id, c := range r.byID {
		if t.Sub(c.LastUsedAt) > Retention {
			delete(r.byID, id)
			delete(r.saved, id)
			if r.persist != nil {
				_ = r.persist.DeleteChat(id)
			}
		}
	}
}

// saveLocked persists a chat: always when it changes, at most every 30
// seconds for its last use (a stale copy only makes it look less recent).
func (r *Registry) saveLocked(c *Chat, force bool) {
	if r.persist == nil || (!force && c.LastUsedAt.Sub(r.saved[c.ID]) < 30*time.Second) {
		return
	}
	if r.persist.SaveChat(*c) == nil {
		r.saved[c.ID] = c.LastUsedAt
	}
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewID returns a new chat ID like "c7kq2m4xb": short enough for Claude to
// repeat exactly, never a secret.
func NewID() string {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "c" + strings.ToLower(b32.EncodeToString(b))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
