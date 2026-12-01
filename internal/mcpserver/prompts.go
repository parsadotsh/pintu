package mcpserver

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/permissions"
)

// Prompted is told about a macOS privacy prompt Pintu (or a command it
// runs) has caused: the calls in progress stop waiting on it and tell
// Claude, instead of hanging until a timeout while the prompt sits on a Mac
// nobody is looking at.
func (s *Server) Prompted(p permissions.Prompt) {
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	for ch := range s.promptSubs {
		select {
		case ch <- p:
		default:
		}
	}
}

// untilPrompt runs f; if a privacy prompt appears meanwhile, it cancels f's
// context (a command is stopped) and returns the prompt without waiting
// long for f (a file read blocked on the prompt can't be interrupted; it
// ends once the prompt is answered).
func (s *Server) untilPrompt(ctx context.Context, f func(context.Context)) *permissions.Prompt {
	ch := make(chan permissions.Prompt, 1)
	s.promptMu.Lock()
	s.promptSubs[ch] = struct{}{}
	s.promptMu.Unlock()
	defer func() {
		s.promptMu.Lock()
		delete(s.promptSubs, ch)
		s.promptMu.Unlock()
	}()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(cctx)
	}()
	select {
	case <-done:
		return nil
	case p := <-ch:
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
		return &p
	}
}

// stoppedByPrompt records a call stopped by a privacy prompt and tells
// Claude what to tell the user.
func (s *Server) stoppedByPrompt(entry audit.Entry, p permissions.Prompt) *mcp.CallToolResult {
	entry.Outcome = audit.OutcomeError
	if entry.Detail == nil {
		entry.Detail = map[string]any{}
	}
	entry.Detail["error"] = "stopped: macOS asked on the Mac for access to " + p.What
	s.opts.Audit.Record(entry)
	return toolError("macOS is showing a permission prompt on the user's Mac asking whether Pintu may access %s, so this stopped. Tell the user to click Allow on their Mac, then retry this command.", p.What)
}
