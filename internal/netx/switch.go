package netx

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// Network is how Sesame is reachable: Tailscale Funnel, the owner's own
// tunnel or proxy, or local development.
type Network interface {
	Status() Status
	Watch(Watcher)
	Run(context.Context, http.Handler) error
	Logout(context.Context) error
}

// Switch runs one Network at a time and can change to another without a
// restart (choosing another way to go online, moving to a new address).
type Switch struct {
	mu      sync.Mutex
	cur     Network
	notify  Watcher
	ctx     context.Context
	h       http.Handler
	stopCur context.CancelFunc
	done    chan struct{}
}

// NewSwitch starts with n.
func NewSwitch(n Network) *Switch { return &Switch{cur: n} }

// Current is the network in use.
func (s *Switch) Current() Network {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// Status is the current network's status.
func (s *Switch) Status() Status { return s.Current().Status() }

// Watch sets the status callback (for this and every later network).
func (s *Switch) Watch(w Watcher) {
	s.mu.Lock()
	s.notify = w
	cur := s.cur
	s.mu.Unlock()
	cur.Watch(w)
}

// Logout signs the current network out (Tailscale).
func (s *Switch) Logout(ctx context.Context) error { return s.Current().Logout(ctx) }

// Run serves h on the current network until ctx is done, following
// switches. A network that fails keeps its error in its status; Run only
// returns when ctx is done.
func (s *Switch) Run(ctx context.Context, h http.Handler) error {
	s.mu.Lock()
	s.ctx, s.h = ctx, h
	s.startLocked()
	s.mu.Unlock()
	<-ctx.Done()
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	if done != nil {
		<-done
	}
	return nil
}

func (s *Switch) startLocked() {
	cctx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	s.stopCur, s.done = cancel, done
	n, h := s.cur, s.h
	go func() {
		defer close(done)
		n.Run(cctx, h)
	}()
}

// Use stops the current network and starts n. It waits (up to 15 s) for
// the old one to let go of its listeners.
func (s *Switch) Use(n Network) {
	s.mu.Lock()
	stop, done := s.stopCur, s.done
	s.cur = n
	if s.notify != nil {
		n.Watch(s.notify)
	}
	running := s.ctx != nil
	s.mu.Unlock()
	if stop != nil {
		stop()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
	}
	if !running {
		return
	}
	s.mu.Lock()
	if s.ctx.Err() == nil {
		s.startLocked()
	}
	notify := s.notify
	s.mu.Unlock()
	if notify != nil {
		notify(n.Status())
	}
}
