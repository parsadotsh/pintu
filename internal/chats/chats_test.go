package chats

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/parsadotsh/session-gate/internal/gate"
)

type mem struct {
	saved   map[string]Chat
	saves   int
	failing bool
}

func (m *mem) SaveChat(c Chat) error {
	if m.failing {
		return errors.New("disk full")
	}
	m.saves++
	m.saved[c.ID] = c
	return nil
}
func (m *mem) DeleteChat(id string) error { delete(m.saved, id); return nil }

var (
	claude  = gate.App{ID: "grant_claude", Name: "Claude"}
	chatgpt = gate.App{ID: "grant_gpt", Name: "ChatGPT"}
)

func TestChats(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	p := &mem{saved: map[string]Chat{}}
	r := New(clock, p, nil)

	c := r.Start(claude, "  Fix the build  ")
	if !regexp.MustCompile(`^c[a-z2-7]{8}$`).MatchString(c.ID) || c.Title != "Fix the build" || c.App != claude {
		t.Fatalf("start: %+v", c)
	}
	if _, ok := p.saved[c.ID]; !ok {
		t.Fatal("not persisted")
	}
	// Its own app can use it; another app, a made-up ID or garbage can't.
	if got, ok := r.Use(" "+c.ID+" ", claude); !ok || got.ID != c.ID {
		t.Fatalf("use: %+v %v", got, ok)
	}
	for _, bad := range []struct {
		id  string
		app gate.App
	}{{c.ID, chatgpt}, {"cabcdefgh", claude}, {"", claude}} {
		if _, ok := r.Use(bad.id, bad.app); ok {
			t.Fatalf("accepted %q for %s", bad.id, bad.app.Name)
		}
	}

	// Last use is persisted at most every 30 seconds.
	base := p.saves
	now = now.Add(10 * time.Second)
	r.Use(c.ID, claude)
	if p.saves != base {
		t.Fatal("persisted within 30 s")
	}
	now = now.Add(30 * time.Second)
	r.Use(c.ID, claude)
	if p.saves != base+1 {
		t.Fatal("not persisted after 30 s")
	}

	// A chat without a title gets the first one it gives.
	u := r.Start(claude, "")
	r.Retitle(u.ID, "Clean up Downloads")
	r.Retitle(u.ID, "Something else")
	if got, _ := r.Get(u.ID); got.Title != "Clean up Downloads" {
		t.Fatalf("retitle: %q", got.Title)
	}

	// Most recently used first.
	now = now.Add(time.Minute)
	r.Use(c.ID, claude)
	if l := r.List(time.Time{}); len(l) != 2 || l[0].ID != c.ID {
		t.Fatalf("list: %+v", l)
	}

	// IDs survive a restart; chats unused for a week are forgotten.
	var restored []Chat
	for _, x := range p.saved {
		restored = append(restored, x)
	}
	now = now.Add(Retention - time.Hour)
	r2 := New(clock, p, restored)
	if _, ok := r2.Use(c.ID, claude); !ok {
		t.Fatal("chat lost across restart")
	}
	now = now.Add(2 * time.Hour)
	if l := r2.List(time.Time{}); len(l) != 1 || l[0].ID != c.ID {
		t.Fatalf("after a week: %+v", l)
	}
	if _, ok := p.saved[u.ID]; ok {
		t.Fatal("forgotten chat still persisted")
	}

	if long := r.Start(claude, strings.Repeat("é", 100)); !strings.HasSuffix(long.Title, "…") {
		t.Fatalf("long title: %q", long.Title)
	}
}
