package localui

import (
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/gate"
)

// Unlock history for the dashboard: current unlocks (from the gate) and
// recent ones that have locked, rebuilt from the activity log, each with
// what the app did while unlocked. (Internally an unlock is a session.)

// SessionSummary is one unlock in the dashboard's list.
type SessionSummary struct {
	ID          string     `json:"id"`
	App         string     `json:"app,omitempty"` // the app's name, e.g. "Claude"
	IdleSeconds int64      `json:"idle_seconds,omitempty"`
	RequestID   string     `json:"request_id,omitempty"`
	Code        string     `json:"code"`
	Reason      string     `json:"reason"`
	ApprovedVia string     `json:"approved_via,omitempty"`
	Started     time.Time  `json:"started"`
	LastUsed    time.Time  `json:"last_used"`
	Ended       *time.Time `json:"ended,omitempty"`
	Active      bool       `json:"active"`
	IdleEndsAt  *time.Time `json:"idle_ends_at,omitempty"`
	EndsAt      *time.Time `json:"ends_at,omitempty"`
	Commands    int        `json:"commands"`
	Tools       int        `json:"tools"` // calls to the owner's own MCP servers
	Reads       int        `json:"reads"`
	Writes      int        `json:"writes"`
}

const historyScan = 5000 // newest activity entries looked at

var (
	reRequested = regexp.MustCompile(`^Session requested \(([A-Z0-9-]+)\): (.*)$`)
	reStarted   = regexp.MustCompile(`^Session ([A-Z0-9-]+) started \(approved (.+)\)$`)
)

func viaFromPhrase(p string) string {
	switch {
	case strings.Contains(p, "passkey"):
		return string(gate.MethodPasskey)
	case strings.Contains(p, "authenticator"):
		return string(gate.MethodTOTP)
	case strings.Contains(p, "Touch ID"), strings.Contains(p, "password"), strings.Contains(p, "computer"):
		return string(gate.MethodLocal)
	}
	return ""
}

// recentActivity returns up to historyScan newest entries.
func (s *Server) recentActivity() ([]audit.Item, error) {
	var out []audit.Item
	var before int64
	for len(out) < historyScan {
		page, err := s.d.Audit.Page(before, 500)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < 500 {
			break
		}
		before = page[len(page)-1].Seq
	}
	return out, nil
}

// history lists active sessions and those that ended after since, newest
// first.
func (s *Server) history(since time.Time) ([]SessionSummary, error) {
	items, err := s.recentActivity()
	if err != nil {
		return nil, err
	}
	reasons := map[string][2]string{} // request id → code, reason
	byID := map[string]*SessionSummary{}
	var bulkEnds []time.Time // "all sessions ended" entries without a session id
	// Oldest first, so later entries update earlier state.
	for i := len(items) - 1; i >= 0; i-- {
		e := items[i].Entry
		switch e.Event {
		case audit.EventSessionRequested:
			code, reason := str(e.Detail, "code"), str(e.Detail, "reason")
			if m := reRequested.FindStringSubmatch(e.Summary); code == "" && m != nil {
				code, reason = m[1], strings.TrimSuffix(m[2], "—")
			}
			reasons[e.RequestID] = [2]string{code, reason}
		case audit.EventSessionStarted:
			if e.SessionID == "" {
				continue
			}
			ss := &SessionSummary{ID: e.SessionID, RequestID: e.RequestID, Started: e.Time, LastUsed: e.Time,
				Code: str(e.Detail, "code"), Reason: str(e.Detail, "reason"), ApprovedVia: str(e.Detail, "approved_via"), App: str(e.Detail, "app")}
			if m := reStarted.FindStringSubmatch(e.Summary); m != nil {
				if ss.Code == "" {
					ss.Code = m[1]
				}
				if ss.ApprovedVia == "" {
					ss.ApprovedVia = viaFromPhrase(m[2])
				}
			}
			if r, ok := reasons[e.RequestID]; ok {
				if ss.Code == "" {
					ss.Code = r[0]
				}
				if ss.Reason == "" {
					ss.Reason = r[1]
				}
			}
			byID[e.SessionID] = ss
		case audit.EventToolCall:
			if ss := byID[e.SessionID]; ss != nil {
				ss.LastUsed = e.Time
				switch e.Tool {
				case "run_command":
					ss.Commands++
				case "read_file":
					ss.Reads++
				case "write_file":
					ss.Writes++
				default:
					if e.Detail["server"] != nil && e.Outcome != audit.OutcomeDenied {
						ss.Tools++
					}
				}
			}
		case audit.EventSessionEnded:
			if e.SessionID == "" {
				bulkEnds = append(bulkEnds, e.Time)
			} else if ss := byID[e.SessionID]; ss != nil && ss.Ended == nil {
				t := e.Time
				ss.Ended = &t
			}
		}
	}

	active := map[string]gate.Session{}
	for _, sess := range s.d.Gate.Sessions() {
		active[sess.ID] = sess
	}
	var out []SessionSummary
	for id, ss := range byID {
		if sess, ok := active[id]; ok {
			ss.Active, ss.Ended = true, nil
			ss.LastUsed = sess.LastUsedAt
			idle, end := sess.IdleExpiresAt, sess.EndsAt
			ss.IdleEndsAt, ss.EndsAt = &idle, &end
			if ss.Reason == "" {
				ss.Reason = sess.Reason
			}
			ss.App, ss.IdleSeconds = sess.App.Name, sess.IdleSeconds
			delete(active, id)
		} else if ss.Ended == nil {
			// Ended without its own entry (e.g. "end all sessions"): the
			// first such entry after it was last used, or its last use.
			t := ss.LastUsed
			for _, b := range bulkEnds {
				if !b.Before(ss.LastUsed) {
					t = b
					break
				}
			}
			ss.Ended = &t
		}
		if ss.Active || ss.Ended.After(since) {
			out = append(out, *ss)
		}
	}
	// Active sessions older than the scanned activity.
	for _, sess := range active {
		idle, end := sess.IdleExpiresAt, sess.EndsAt
		out = append(out, SessionSummary{ID: sess.ID, App: sess.App.Name, IdleSeconds: sess.IdleSeconds, Code: sess.RequestCode, Reason: sess.Reason,
			ApprovedVia: string(sess.ApprovedVia), Started: sess.CreatedAt, LastUsed: sess.LastUsedAt,
			Active: true, IdleEndsAt: &idle, EndsAt: &end})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	return out, nil
}

// sessionActivity is the log of one session: its request, approval and
// everything done in it, newest first.
func (s *Server) sessionActivity(id string) ([]audit.Item, error) {
	items, err := s.recentActivity()
	if err != nil {
		return nil, err
	}
	var requestID string
	for _, it := range items {
		if it.SessionID == id && it.RequestID != "" {
			requestID = it.RequestID
			break
		}
	}
	var out []audit.Item
	for _, it := range items {
		if it.SessionID == id || (requestID != "" && it.RequestID == requestID) {
			out = append(out, it)
		}
	}
	return out, nil
}

// ChatSummary is one chat in the dashboard's list: what it said it was
// doing, and what it did.
type ChatSummary struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	App      string    `json:"app"`
	Started  time.Time `json:"started"`
	LastUsed time.Time `json:"last_used"`
	Commands int       `json:"commands"`
	Reads    int       `json:"reads"`
	Writes   int       `json:"writes"`
	Tools    int       `json:"tools"`
}

// chatSummaries lists the chats used since since, most recent first.
func (s *Server) chatSummaries(since time.Time) ([]ChatSummary, error) {
	if s.d.Chats == nil {
		return []ChatSummary{}, nil
	}
	list := s.d.Chats.List(since)
	out := make([]ChatSummary, 0, len(list))
	idx := map[string]int{}
	for i, c := range list {
		out = append(out, ChatSummary{ID: c.ID, Title: c.Title, App: c.App.Name, Started: c.CreatedAt, LastUsed: c.LastUsedAt})
		idx[c.ID] = i
	}
	items, err := s.recentActivity()
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		i, ok := idx[str(it.Detail, "chat")]
		if !ok || it.Event != audit.EventToolCall || it.Outcome == audit.OutcomeDenied {
			continue
		}
		switch it.Tool {
		case "run_command":
			out[i].Commands++
		case "read_file":
			out[i].Reads++
		case "write_file":
			out[i].Writes++
		default:
			out[i].Tools++
		}
	}
	return out, nil
}

// chatActivity is the log of one chat, newest first: its unlock requests
// and everything it did.
func (s *Server) chatActivity(id string) ([]audit.Item, error) {
	items, err := s.recentActivity()
	if err != nil {
		return nil, err
	}
	var out []audit.Item
	for _, it := range items {
		if str(it.Detail, "chat") == id {
			out = append(out, it)
		}
	}
	return out, nil
}

func str(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return v
}
