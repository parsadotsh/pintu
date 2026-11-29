// Package audit records everything that happens: every tool call (allowed or
// not), approvals, revocations and authentication failures. Entries are
// sealed in the database like all other records.
package audit

import (
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/parsadotsh/session-gate/internal/store"
)

// Event names.
const (
	EventToolCall         = "tool_call"
	EventSessionRequested = "session_requested"
	EventSessionApproved  = "session_approved"
	EventSessionDenied    = "session_denied"
	EventSessionStarted   = "session_started"
	EventSessionEnded     = "session_ended"
	EventAuthFailed       = "auth_failed"
	EventLockout          = "lockout"
	EventSetup            = "setup"
	EventConnection       = "connection" // OAuth: Claude connected, refused or disconnected
)

// Outcomes.
const (
	OutcomeOK     = "ok"
	OutcomeError  = "error"
	OutcomeDenied = "denied"
)

// Entry is one audit log entry.
type Entry struct {
	Time       time.Time      `json:"time"`
	Event      string         `json:"event"`
	Outcome    string         `json:"outcome"`
	Summary    string         `json:"summary"`
	Tool       string         `json:"tool,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
	RequestID  string         `json:"request_id,omitempty"`
	Source     string         `json:"source,omitempty"`
	DurationMS int64          `json:"duration_ms,omitempty"`
	Detail     map[string]any `json:"detail,omitempty"`
}

// Item is an entry with its sequence number.
type Item struct {
	Seq int64 `json:"seq"`
	Entry
}

// Log is the audit log.
type Log struct {
	db      *store.DB
	now     func() time.Time
	logger  *slog.Logger
	keep    int
	appends atomic.Int64
}

// New returns a log that keeps the newest keep entries.
func New(db *store.DB, logger *slog.Logger, keep int) *Log {
	return &Log{db: db, now: time.Now, logger: logger, keep: keep}
}

// Record appends e. It never fails the caller: if the database write fails
// the entry goes to the process log instead.
func (l *Log) Record(e Entry) {
	if e.Time.IsZero() {
		e.Time = l.now()
	}
	if _, err := l.db.AppendAudit(e); err != nil {
		b, _ := json.Marshal(e)
		l.logger.Error("audit log write failed", "err", err, "entry", string(b))
		return
	}
	if n := l.appends.Add(1); n%500 == 0 {
		if err := l.db.PruneAudit(l.keep); err != nil {
			l.logger.Warn("audit log prune failed", "err", err)
		}
	}
}

// Page returns up to limit entries older than before (0 = newest), newest first.
func (l *Log) Page(before int64, limit int) ([]Item, error) {
	rows, err := l.db.Audit(before, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		var e Entry
		if err := json.Unmarshal(r.Data, &e); err != nil {
			return nil, err
		}
		out = append(out, Item{Seq: r.Seq, Entry: e})
	}
	return out, nil
}
