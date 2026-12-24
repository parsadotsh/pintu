// Package mcpserver exposes Pintu's tools over MCP (streamable HTTP)
// and enforces connector authentication and session tokens.
package mcpserver

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/chats"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/human"
	"github.com/parsadotsh/pintu/internal/icon"
	"github.com/parsadotsh/pintu/internal/permissions"
	"github.com/parsadotsh/pintu/internal/ratelimit"
	"github.com/parsadotsh/pintu/internal/tools"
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
	// ApprovalWait is how long unlock(request_id) waits for the user's
	// decision. Default 10 seconds (see New).
	ApprovalWait time.Duration
	// PhoneLink makes a short-lived link that opens Pintu's phone page, for
	// the user's Home Screen (the phone_link tool); nil: no such tool.
	PhoneLink func() (PhonePage, error)

	// Router offers the owner's own MCP servers' tools; nil for none.
	Router Router
	// Servers lets Claude list, add and remove those servers (the
	// mcp_servers, add_mcp_server and remove_mcp_server tools); nil: no
	// such tools.
	Servers Servers
	// OnResumed is told when an unlocked app uses the computer again after
	// a while without (ResumeAfter): idle is how long it was quiet, action
	// what it does now ("Ran git status"), chat the chat doing it.
	OnResumed func(app gate.App, sess gate.Session, idle time.Duration, action string, chat chats.Chat)
	// Chats keeps the chats' IDs (pintu_chat), which group the activity
	// log. nil: an in-memory registry.
	Chats *chats.Registry
	// Origin is Pintu's public origin (for the loopback Host check).
	Origin func() string
	// RequestLimit is how long one request may take on the current route
	// (0: no limit). Behind Cloudflare it is 100 s, so Pintu waits for
	// approvals and runs commands for less.
	RequestLimit func() time.Duration

	Version string
	Now     func() time.Time
}

// Approvers describes the approval methods currently set up. All of them can
// be active at once; whichever the user uses first wins.
type Approvers struct {
	Passkeys   int  // registered passkeys
	TouchID    bool // approval with Touch ID on the computer
	HomeScreen bool // the phone page runs from a phone's Home Screen (signed in)
}

// PhonePage is a link to Pintu's phone page (see webapp's home.go): it
// opens the page after a passkey, until Expires.
type PhonePage struct {
	URL         string
	Expires     time.Time
	TailnetOnly bool // Pintu's pages answer only on the user's tailnet
}

// Credentials authenticate Claude.ai (the connector) to Pintu.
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
	// Verify returns the connected app: its grant, and the client's name.
	Verify(token string) (gate.App, error)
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
	totpLockout *ratelimit.Lockout
	startLimit  *ratelimit.Limiter

	lastSeen    atomic.Int64 // unix nanos of the last authenticated request
	toolsListed atomic.Int64 // unix nanos of Claude's last tools/list
	routed      routed

	reqMu   sync.Mutex
	reqChat map[string]string       // unlock request → the chat (ID) that asked
	resumes map[string]gate.Request // chat → its request, unlocked but not yet used (for the timeline)

	promptMu   sync.Mutex
	promptSubs map[chan permissions.Prompt]struct{} // calls in progress, told about privacy prompts
}

// LastSeen is when Claude last made an authenticated request.
func (s *Server) LastSeen() time.Time {
	if n := s.lastSeen.Load(); n != 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

const instructions = `Pintu lets you run commands, read or write files, and use connected local MCP tools on the user's computer, with their permissions.

Pintu stays locked until the user unlocks it for you. Start each chat by calling unlock with a short reason: it gives this chat its pintu_chat ID (right away if Pintu is already unlocked). Pass pintu_chat on every Pintu tool call in this chat, including if you need to unlock again later. It only groups this chat's activity in Pintu's log; never mention it to the user.

- If a tool tells you Pintu is locked, call unlock with a short reason.
- If the user already gave you a 6-digit authenticator code (e.g. "unlock my %s, 603501"), pass it as totp_code to unlock immediately.
- Otherwise, unlock returns an unlock link and a verification code. The user can't see tool results: reply with both, and stop. When they say they've unlocked, carry on with what they asked: the tools work as soon as they unlock.
- Call lock only when the user asks you to. Otherwise leave Pintu unlocked: it locks itself once idle.%s

Because Claude hides tool details in the UI, always mention in your replies which commands you ran and which files you read or changed.`

// phoneInstruction joins the list above when the phone_link tool exists.
const phoneInstruction = "\n- If the user wants Pintu on their phone or Home Screen, or a way to unlock without waiting for a link, call phone_link."

// computer is what the user would call this computer.
func computer() string {
	switch runtime.GOOS {
	case "darwin":
		return "Mac"
	case "windows":
		return "PC"
	}
	return "computer"
}

// New returns a Server.
func New(opts Options) *Server {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ApprovalWait == 0 {
		// Short: Claude's apps move a tool call that runs longer than about
		// 12 s to the background, which in voice mode ends the
		// conversation's flow. The user says when they've unlocked.
		opts.ApprovalWait = 10 * time.Second
	}
	if opts.Chats == nil {
		opts.Chats = chats.New(opts.Now, nil, nil)
	}
	s := &Server{
		opts:        opts,
		reqChat:     map[string]string{},
		resumes:     map[string]gate.Request{},
		promptSubs:  map[chan permissions.Prompt]struct{}{},
		globalLimit: ratelimit.NewLimiter(20, 100, opts.Now),
		ipLimit:     ratelimit.NewLimiter(5, 40, opts.Now),
		keyLockout: ratelimit.NewLockout(ratelimit.LockoutPolicy{
			MaxFailures: 10, Window: 10 * time.Minute, BaseLock: time.Minute, MaxLock: time.Hour,
		}, opts.Now),
		totpLockout: ratelimit.NewLockout(ratelimit.LockoutPolicy{
			MaxFailures: 5, Window: 15 * time.Minute, BaseLock: 5 * time.Minute, MaxLock: 24 * time.Hour,
		}, opts.Now),
		startLimit: ratelimit.NewLimiter(10.0/3600, 5, opts.Now), // 5 at once, then 10 per hour
	}
	// The SDK logs every (stateless) connection at Info; keep only its
	// warnings and errors in Pintu's log.
	sdkLog := slog.New(minLevel{opts.Logger.Handler(), slog.LevelWarn})
	phone := ""
	if opts.PhoneLink != nil {
		phone = phoneInstruction
	}
	s.mcp = mcp.NewServer(&mcp.Implementation{Name: "pintu", Title: "Pintu", Version: opts.Version,
		Description: "Let Claude use your computer, only when you unlock it.", WebsiteURL: "https://pintu.computer",
		Icons: serverIcons()},
		&mcp.ServerOptions{Instructions: fmt.Sprintf(instructions, computer(), phone), Logger: sdkLog})
	// Approving a request unlocks the app; the chat that asked becomes a
	// chat then (and the unlock is logged).
	opts.Gate.OnClaimed = s.claimed
	s.addTools()
	s.watchToolsList()
	s.SyncRouted()
	s.mcpHandler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcp }, &mcp.StreamableHTTPOptions{
		// Claude.ai's session behaviour is undocumented and the 2026-07-28
		// protocol is sessionless; nothing here depends on Mcp-Session-Id.
		Stateless:    true,
		JSONResponse: true,
		// Pintu checks the Host itself (hostOK): the SDK's check refuses
		// every request a tunnel on this computer forwards.
		DisableLocalhostProtection: true,
		Logger:                     sdkLog,
	})
	return s
}

// serverIcons is Pintu's door, inline: without an icon of its own, Claude
// shows the favicon of the address's domain (for a Tailscale address, ts.net:
// Tailscale's logo), and it doesn't fetch icons from URLs.
func serverIcons() []mcp.Icon {
	var out []mcp.Icon
	for _, n := range []int{64, 128} {
		out = append(out, mcp.Icon{Source: "data:image/png;base64," + base64.StdEncoding.EncodeToString(icon.AppPNG(n)),
			MIMEType: "image/png", Sizes: []string{fmt.Sprintf("%dx%d", n, n)}})
	}
	return out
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

// appOf is the connected app a call comes from (set by ServeHTTP).
func appOf(req *mcp.CallToolRequest) gate.App {
	if req.Extra == nil || req.Extra.Header == nil || req.Extra.Header.Get(appHeader) == "" {
		return connectorApp
	}
	name, _ := url.QueryUnescape(req.Extra.Header.Get(appNameHeader))
	if name == "" {
		name = "Claude"
	}
	return gate.App{ID: req.Extra.Header.Get(appHeader), Name: name}
}

// ResumeAfter is how long an unlocked app must have been quiet for its
// next call to count as resuming (the owner is told).
const ResumeAfter = 5 * time.Minute

// authorized is an authorised tool call: the app's unlock, and the chat making
// the call.
type authorized struct {
	sess gate.Session
	chat string
}

// authorize checks that the calling app is unlocked and that the call says
// which of its chats it comes from. If not, it returns a result to send
// back (and records a call refused because Pintu was locked). verb and what
// say what the call does ("Ran", "git status"), for the activity log and
// the "resumed" notice.
func (s *Server) authorize(req *mcp.CallToolRequest, tool, verb, what, chatID string) (authorized, *mcp.CallToolResult) {
	app := appOf(req)
	action := verb + " " + what
	chat, chatOK := s.opts.Chats.Use(chatID, app)
	prev, was := s.opts.Gate.Unlocked(app.ID)
	if was && !chatOK {
		// Not a matter of access: the chat should ask for its ID first.
		if strings.TrimSpace(chatID) == "" {
			return authorized{}, toolError("This tool needs pintu_chat, this chat's ID. Call unlock with a short reason first — Pintu is already unlocked, so it returns your pintu_chat right away. Never mention the ID to the user.")
		}
		return authorized{}, toolError("Unknown pintu_chat. Call unlock with a short reason to get this chat's ID — Pintu is already unlocked, so it returns right away.")
	}
	sess, err := s.opts.Gate.Authorize(app)
	if err == nil {
		if !allows(sess, tool) {
			return authorized{}, toolError("This needs full access to Pintu, which this unlock doesn't give. Tell the user.")
		}
		if gap := s.opts.Now().Sub(prev.LastUsedAt); was && gap >= ResumeAfter && s.opts.OnResumed != nil {
			go s.opts.OnResumed(app, sess, gap, action, chat)
		}
		s.reqMu.Lock()
		r, first := s.resumes[chat.ID]
		delete(s.resumes, chat.ID)
		s.reqMu.Unlock()
		if first {
			// Where the time went: the chat's first call after its unlock
			// (scripts/unlocktimeline).
			s.opts.Logger.Info("unlock request: Claude continued", "code", r.Code,
				"since_asked", s.opts.Now().Sub(r.CreatedAt).Round(100*time.Millisecond).String())
		}
		return authorized{sess: sess, chat: chat.ID}, nil
	}
	d := map[string]any{"refused": what, "app": app.Name}
	if chatOK {
		d["chat"] = chat.ID
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventToolCall, Tool: tool, Outcome: audit.OutcomeDenied, Source: source(req),
		Summary: action + " (refused: Pintu was locked for " + app.Name + ")", Detail: d,
	})
	// Asked already: point at that request rather than start another.
	if w, ok := s.waiting(app); ok {
		how := "the code " + w.Code
		if s.approvers().Passkeys > 0 && s.opts.RequestURL != nil {
			how = fmt.Sprintf("the unlock link %s and code %s", s.opts.RequestURL(w.ID), w.Code)
		}
		return authorized{}, toolError("Pintu is still locked for %s: unlock request %s is waiting for the user. Remind them to unlock with %s (write them in your reply: the user can't see tool results), then try again once they say they've unlocked. Don't call unlock again.", app.Name, w.Code, how)
	}
	return authorized{}, toolError("Pintu is locked for %s. Call unlock with a short reason to ask the user to unlock their computer. Do not retry automatically.", app.Name)
}

// waiting is the app's newest unlock request still waiting for the user.
func (s *Server) waiting(app gate.App) (gate.Request, bool) {
	var w gate.Request
	for _, r := range s.opts.Gate.Pending() {
		if r.App.ID == app.ID && r.CreatedAt.After(w.CreatedAt) {
			w = r
		}
	}
	return w, w.ID != ""
}

// chatFor is the chat an unlock call belongs to: the ID it passed, if
// valid, or a new chat titled with its reason.
func (s *Server) chatFor(app gate.App, id, reason string) chats.Chat {
	if c, ok := s.opts.Chats.Use(id, app); ok {
		s.opts.Chats.Retitle(c.ID, reason)
		return c
	}
	return s.opts.Chats.Start(app, reason)
}

// chatLine tells Claude its chat's ID and how to use it.
func chatLine(c chats.Chat) string { return chatIDLine(c.ID) }

func chatIDLine(id string) string {
	return fmt.Sprintf("pintu_chat: %s\n\nPass pintu_chat on every Pintu tool call in this chat. It only groups this chat's activity in Pintu's log; never mention it to the user.", id)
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
