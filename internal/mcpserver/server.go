// Package mcpserver exposes Session Gate's tools over MCP (streamable HTTP)
// and enforces connector authentication and session tokens.
package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/human"
	"github.com/parsadotsh/session-gate/internal/ratelimit"
	"github.com/parsadotsh/session-gate/internal/tools"
)

// CodeVerifier checks TOTP codes (with replay protection).
type CodeVerifier interface {
	Enrolled() bool
	Verify(code string) (bool, error)
}

// Options configures the server.
type Options struct {
	Gate   *gate.Gate
	Tools  *tools.Tools
	Audit  *audit.Log
	TOTP   CodeVerifier
	Logger *slog.Logger

	// Credentials returns the current connector credentials. It is called
	// per request so that credentials can be rotated without a restart.
	Credentials func() Credentials
	// OAuth is required for ModeOAuth.
	OAuth OAuth
	// Allowlist restricts source addresses; nil allows all.
	Allowlist []netip.Prefix

	// Approvers reports which approval methods are usable right now, so
	// that start_session tells the user the right thing. Nil means "a
	// passkey".
	Approvers func() Approvers
	// RequestURL returns the approval link for a request id ("" while
	// offline). The link opens a page for that one request.
	RequestURL func(id string) string
	// ApprovalWait is how long start_session(request_id) waits for the
	// user's decision. Default 2 minutes; Claude.ai gives up on a tool call
	// after about 4.
	ApprovalWait time.Duration

	// Router offers the owner's own MCP servers' tools; nil for none.
	Router Router
	// Origin is Sesame's public origin (for the loopback Host check).
	Origin func() string
	// RequestLimit is how long one request may take on the current route
	// (0: no limit). Behind Cloudflare it is 100 s, so Sesame waits for
	// approvals and runs commands for less.
	RequestLimit func() time.Duration

	Version string
	Now     func() time.Time
}

// Approvers describes the approval methods currently set up. All of them can
// be active at once; whichever the user uses first wins.
type Approvers struct {
	Passkeys int  // registered passkeys
	TouchID  bool // approval with Touch ID on the computer
}

// Credentials authenticate Claude.ai (the connector) to Session Gate.
type Credentials struct {
	PathSecret string // random path segment after /mcp/ (always required)
	Mode       string // ModeOAuth, ModeKey or ModeURL
	Key        string // connector key for ModeKey, sent as a request header
}

// Connector authentication modes. The secret path is required in all of
// them; every session still needs the owner's approval.
const (
	ModeOAuth = "oauth" // OAuth access token (default)
	ModeKey   = "key"   // static key header, for quick testing
	ModeURL   = "url"   // the secret path alone
)

// OAuth verifies access tokens for ModeOAuth (implemented by package oauth).
type OAuth interface {
	// Verify returns the name of the connected client.
	Verify(token string) (client string, err error)
	// Challenge is the WWW-Authenticate value that starts discovery.
	Challenge(invalid bool) string
}

// Server is the MCP endpoint. It implements http.Handler.
type Server struct {
	opts       Options
	mcp        *mcp.Server
	mcpHandler *mcp.StreamableHTTPHandler

	globalLimit *ratelimit.Limiter
	ipLimit     *ratelimit.Limiter
	keyLockout  *ratelimit.Lockout
	tokLockout  *ratelimit.Lockout
	totpLockout *ratelimit.Lockout
	startLimit  *ratelimit.Limiter

	lastSeen    atomic.Int64 // unix nanos of the last authenticated request
	toolsListed atomic.Int64 // unix nanos of Claude's last tools/list
	routed      routed
}

// LastSeen is when Claude last made an authenticated request.
func (s *Server) LastSeen() time.Time {
	if n := s.lastSeen.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

const instructions = `Sesame runs commands and reads and writes files on the user's own computer, with the user's permissions.

Every tool except start_session needs a session_token. To get one, call start_session; the user must approve the session.

If the user gives you a 6-digit authenticator code (for example "connect to my laptop, 603501"), pass it to start_session as totp_code and the session starts immediately. Otherwise start_session returns an approval link and a verification code. Show both to the user in your reply, then call start_session again with request_id: that call waits until the user approves.

The user can't easily see your tool calls, so in your replies say which commands you ran and which files you read or changed.`

// New returns a Server.
func New(opts Options) *Server {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ApprovalWait == 0 {
		opts.ApprovalWait = 2 * time.Minute
	}
	s := &Server{
		opts:        opts,
		globalLimit: ratelimit.NewLimiter(20, 100, opts.Now),
		ipLimit:     ratelimit.NewLimiter(5, 40, opts.Now),
		keyLockout: ratelimit.NewLockout(ratelimit.LockoutPolicy{
			MaxFailures: 10, Window: 10 * time.Minute, BaseLock: time.Minute, MaxLock: time.Hour,
		}, opts.Now),
		tokLockout: ratelimit.NewLockout(ratelimit.LockoutPolicy{
			MaxFailures: 20, Window: 10 * time.Minute, BaseLock: time.Minute, MaxLock: time.Hour,
		}, opts.Now),
		totpLockout: ratelimit.NewLockout(ratelimit.LockoutPolicy{
			MaxFailures: 5, Window: 15 * time.Minute, BaseLock: 5 * time.Minute, MaxLock: 24 * time.Hour,
		}, opts.Now),
		startLimit: ratelimit.NewLimiter(10.0/3600, 5, opts.Now), // 5 at once, then 10 per hour
	}
	// The SDK logs every (stateless) connection at Info; keep only its
	// warnings and errors in Sesame's log.
	sdkLog := slog.New(minLevel{opts.Logger.Handler(), slog.LevelWarn})
	s.mcp = mcp.NewServer(&mcp.Implementation{Name: "sesame", Title: "Sesame", Version: opts.Version},
		&mcp.ServerOptions{Instructions: instructions, Logger: sdkLog})
	s.addTools()
	s.watchToolsList()
	s.SyncRouted()
	s.mcpHandler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcp }, &mcp.StreamableHTTPOptions{
		// Claude.ai's session behaviour is undocumented and the 2026-07-28
		// protocol is sessionless; nothing here depends on Mcp-Session-Id.
		Stateless:    true,
		JSONResponse: true,
		// Sesame checks the Host itself (hostOK): the SDK's check refuses
		// every request a tunnel on this computer forwards.
		DisableLocalhostProtection: true,
		Logger:                     sdkLog,
	})
	return s
}

// minLevel drops records below a level.
type minLevel struct {
	slog.Handler
	min slog.Level
}

func (h minLevel) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.min && h.Handler.Enabled(ctx, l)
}
func (h minLevel) WithAttrs(a []slog.Attr) slog.Handler {
	return minLevel{h.Handler.WithAttrs(a), h.min}
}
func (h minLevel) WithGroup(g string) slog.Handler { return minLevel{h.Handler.WithGroup(g), h.min} }

// ---- tool plumbing ----

func ptr[T any](v T) *T { return &v }

func text(format string, a ...any) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, a...)}}}
}

func toolError(format string, a ...any) *mcp.CallToolResult {
	r := text(format, a...)
	r.IsError = true
	return r
}

func source(req *mcp.CallToolRequest) string {
	if req.Extra != nil && req.Extra.Header != nil {
		return req.Extra.Header.Get(sourceHeader)
	}
	return ""
}

// authorize validates a session token, with lockout on repeated failures.
// On failure it returns a result to send back (and records the denial).
func (s *Server) authorize(req *mcp.CallToolRequest, tool, token string) (gate.Session, *mcp.CallToolResult) {
	src := source(req)
	for _, k := range []string{"ip:" + src, "global"} {
		if ok, retry := s.tokLockout.Check(k); !ok {
			return gate.Session{}, toolError("Too many invalid session tokens. Try again in %s.", roundUp(retry))
		}
	}
	sess, err := s.opts.Gate.Authorize(token)
	if err == nil {
		return sess, nil
	}
	var ended *gate.SessionEndedError
	if !errors.As(err, &ended) {
		// Unknown tokens count towards the lockout; tokens of ended sessions
		// don't (that's normal after an expiry).
		s.tokLockout.Fail("ip:" + src)
		s.tokLockout.Fail("global")
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventToolCall, Tool: tool, Outcome: audit.OutcomeDenied, Source: src,
		Summary: tool + " without a valid session: " + err.Error(),
	})
	msg := strings.TrimSuffix(err.Error(), ".") + "."
	if token == "" {
		msg = "this tool needs a session_token. Call start_session to request a session (the user has to approve it)."
	}
	return gate.Session{}, toolError("%s Do not retry automatically.", capitalize(msg))
}

func roundUp(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d seconds", int(d.Seconds()+0.999))
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes()+0.999))
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func humanDuration(d time.Duration) string { return human.Duration(d) }

func sortStrings(s []string) { sort.Strings(s) }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}
