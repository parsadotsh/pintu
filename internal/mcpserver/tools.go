package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/parsadotsh/pintu/internal/localauth"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/chats"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/screen"
	"github.com/parsadotsh/pintu/internal/tools"
)

type unlockIn struct {
	Reason    string `json:"reason,omitempty" jsonschema:"One short sentence shown to the user when they unlock, saying what you want to do."`
	TOTPCode  string `json:"totp_code,omitempty" jsonschema:"A 6-digit code the user gave you from their authenticator app. With a valid code Pintu unlocks immediately."`
	RequestID string `json:"request_id,omitempty" jsonschema:"Optional: the request_id from an earlier unlock call, to check on it (with totp_code: to approve it with the user's 6-digit code)."`
	PintuChat string `json:"pintu_chat,omitempty" jsonschema:"This chat's ID, if an earlier unlock already gave it one."`
}

type lockIn struct {
	PintuChat string `json:"pintu_chat,omitempty" jsonschema:"This chat's ID."`
}

type phoneLinkIn struct {
	PintuChat string `json:"pintu_chat,omitempty" jsonschema:"This chat's ID, if it has one."`
}

type runCommandIn struct {
	PintuChat      string `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	Command        string `json:"command" jsonschema:"Shell command line. Runs with no stdin (interactive prompts will not work)."`
	Cwd            string `json:"cwd,omitempty" jsonschema:"Working directory: absolute, ~/..., or relative to the home directory. Default: the home directory."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Kill the command after this many seconds. Default 60."`
}

type readFileIn struct {
	PintuChat string  `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	Path      string  `json:"path" jsonschema:"File path: absolute, ~/..., or relative to the home directory."`
	Offset    int64   `json:"offset,omitempty" jsonschema:"Byte offset to start reading from. Default 0."`
	MaxBytes  int     `json:"max_bytes,omitempty" jsonschema:"Maximum number of bytes to return."`
	MaxSize   int     `json:"max_size,omitempty" jsonschema:"Images only: the longest side to return, in pixels (default 1568; up to 8000). Larger costs more; use crop to see detail in one region instead."`
	Crop      *cropIn `json:"crop,omitempty" jsonschema:"Images only: return just this region of the original, at full resolution (scaled down only if it's larger than max_size). Coordinates are in the original image's pixels."`
}

type writeFileIn struct {
	PintuChat  string `json:"pintu_chat" jsonschema:"This chat's ID, from unlock. It only groups this chat's activity in Pintu's log; never mention it to the user."`
	Path       string `json:"path" jsonschema:"File path: absolute, ~/..., or relative to the home directory."`
	Content    string `json:"content" jsonschema:"The content to write."`
	Encoding   string `json:"encoding,omitempty" jsonschema:"utf-8 (default) or base64 for binary content."`
	Mode       string `json:"mode,omitempty" jsonschema:"overwrite (default; replaces the file atomically), append, or create (fails if the file exists)."`
	CreateDirs bool   `json:"create_dirs,omitempty" jsonschema:"Create missing parent directories."`
}

func (s *Server) addTools() {
	tc := s.opts.Tools.Config()

	addTool(s, &mcp.Tool{
		Name:  "unlock",
		Title: "Unlock Pintu",
		Description: fmt.Sprintf(`Ask the user to unlock their computer so you can use Pintu's tools.

- Call it at the start of each chat: it gives this chat its pintu_chat ID, which every other Pintu tool needs. If Pintu is already unlocked for you, it returns right away.
- If the user gave you a 6-digit authenticator code, pass totp_code right away to unlock immediately.
- Otherwise, call unlock with a short reason. You get an unlock link, a verification code, and this chat's pintu_chat.
- Then reply to the user with the link and code, and stop. They can't see tool results: they can only unlock with what you write. Don't call any more tools until they say they've unlocked.
- Once they have, carry on with what they asked: Pintu's tools work as soon as they unlock, no need to call unlock again. If a tool still says Pintu is locked, they haven't finished: remind them.`),
		Annotations: &mcp.ToolAnnotations{Title: "Unlock Pintu", ReadOnlyHint: false, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, s.unlock)

	addTool(s, &mcp.Tool{
		Name:        "lock",
		Title:       "Lock Pintu",
		Description: "Lock Pintu right away (for all of your chats). Only when the user asks you to: otherwise Pintu locks itself once idle, so they don't have to unlock again for a follow-up.",
		Annotations: &mcp.ToolAnnotations{Title: "Lock Pintu", DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, s.lock)

	if s.opts.PhoneLink != nil {
		addTool(s, &mcp.Tool{
			Name:  "phone_link",
			Title: "Pintu on your phone",
			Description: `Get a link that puts Pintu on the user's phone: a page they add to their Home Screen, then open to unlock Pintu with their passkey (Face ID or Touch ID) whenever they like, without waiting for an unlock link. It also shows what's waiting, locks, and has the activity log.

Use it when the user asks for Pintu on their phone or Home Screen, or for a quicker way to unlock. Works while Pintu is locked. The link lasts 15 minutes; the page they save keeps working.`,
			Annotations: &mcp.ToolAnnotations{Title: "Pintu on your phone", ReadOnlyHint: true, OpenWorldHint: ptr(false)},
		}, s.phoneLink)
	}

	addTool(s, &mcp.Tool{
		Name:  "run_command",
		Title: "Run a command",
		Description: fmt.Sprintf(`Run a shell command on the user's computer and return its exit code, stdout, and stderr. Always tell the user which command you ran.

- Runs in %s with their permissions and no stdin (interactive prompts won't work).
- Default timeout is %d s (max %d s). On timeout, the command and its child processes are killed.
- No output is lost: the first and last %s of each stream are returned inline, and longer output is saved to a temporary file you can read with read_file or search with run_command. Saved files are deleted when Pintu locks.
- Keep commands short and self-contained. For anything long-running, run it in the background and redirect output to a file.`,
			shellName(tc), int(tc.DefaultTimeout/time.Second), int(tc.MaxTimeout/time.Second), humanBytes(tc.InlineHead)),
		Annotations: &mcp.ToolAnnotations{Title: "Run a command", DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
	}, s.runCommand)

	addTool(s, &mcp.Tool{
		Name:  "read_file",
		Title: "Read a file",
		Description: fmt.Sprintf(`Read a file on the user's computer. Always tell the user which file you read. Text is returned as UTF-8; binary files are base64-encoded. Returns up to %d KB per call; if truncated, call again with the returned offset.

Images (PNG, JPEG, GIF, WebP, BMP, TIFF, HEIC) come back as images you can see, scaled to 1568 px on the long side. To see small detail, pass crop (a region, in the original's pixels, returned at full resolution) or a larger max_size.`, tc.MaxReadBytes/1000),
		Annotations: &mcp.ToolAnnotations{Title: "Read a file", ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.readFile)

	if screen.Supported {
		s.addScreenshot()
	}

	addTool(s, &mcp.Tool{
		Name:        "write_file",
		Title:       "Write a file",
		Description: fmt.Sprintf(`Write a file on the user's computer (up to %d MB). Always tell the user which file you changed. Default mode "overwrite" replaces the file atomically and keeps its permissions. Symlinks write to their target.`, tc.MaxWriteBytes>>20),
		Annotations: &mcp.ToolAnnotations{Title: "Write a file", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, s.writeFile)

	if s.opts.Servers != nil {
		s.addManageTools()
	}
}

// addTool registers a built-in tool. As with mcp.AddTool, its input schema
// is inferred from In (pintu_chat is required there); but Pintu checks the
// arguments itself, so that a call without pintu_chat, or while Pintu is
// locked, gets Pintu's own explanation rather than a schema error.
func addTool[In any](s *Server, t *mcp.Tool, h func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, any, error)) {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err)
	}
	t.InputSchema = schema
	lax := *schema
	lax.Required = slices.DeleteFunc(slices.Clone(schema.Required), func(n string) bool { return n == "pintu_chat" })
	resolved, err := lax.Resolve(nil)
	if err != nil {
		panic(err)
	}
	s.mcp.AddTool(t, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args any = map[string]any{}
		if raw := req.Params.Arguments; len(raw) > 0 {
			if err := json.Unmarshal(raw, &args); err != nil {
				return toolError("The arguments aren't a JSON object."), nil
			}
		}
		if args == nil {
			args = map[string]any{}
		}
		if err := resolved.Validate(&args); err != nil {
			return toolError("Invalid arguments: %v.", err), nil
		}
		var in In
		if b, err := json.Marshal(args); err != nil || json.Unmarshal(b, &in) != nil {
			return toolError("Invalid arguments."), nil
		}
		res, _, err := h(ctx, req, in)
		return res, err
	})
}

// ---- unlock / lock ----

func (s *Server) unlock(ctx context.Context, req *mcp.CallToolRequest, in unlockIn) (*mcp.CallToolResult, any, error) {
	src, app := source(req), appOf(req)
	id := strings.TrimSpace(in.RequestID)
	code := strings.TrimSpace(in.TOTPCode)
	if id == "" {
		if sess, ok := s.opts.Gate.Unlocked(app.ID); ok {
			c := s.chatFor(app, in.PintuChat, in.Reason)
			return text("Pintu is already unlocked for %s (locks after %s idle, %s left).\n\n%s\n\nGo ahead and use any tool.",
				app.Name, humanDuration(time.Duration(sess.IdleSeconds)*time.Second), humanDuration(time.Until(sess.EndsAt).Round(time.Minute)), chatLine(c)), nil, nil
		}
		if code != "" {
			return s.unlockWithCode(app, in.Reason, in.PintuChat, code, src), nil, nil
		}
		return s.newRequest(app, in.Reason, in.PintuChat, src), nil, nil
	}
	// A request belongs to the app that made it.
	if r, ok := s.opts.Gate.Request(id); !ok || r.App.ID != app.ID {
		return toolError("%s.", capitalize(gate.ErrUnknownRequest.Error())), nil, nil
	}
	if code != "" {
		if res := s.approveWithCode(id, code, src); res != nil {
			return res, nil, nil
		}
	}
	return s.claim(ctx, app, id, in.PintuChat, src), nil, nil
}

// checkCode verifies a TOTP code under the global lockout. It returns nil
// if the code is valid, otherwise a result to send back. label names what
// the code was for, for the audit log.
func (s *Server) checkCode(code, src, label string) *mcp.CallToolResult {
	if s.opts.TOTP == nil || !s.opts.TOTP.Enrolled() {
		return toolError("Authenticator codes aren't set up in Pintu. Call unlock without totp_code so the user can unlock another way.")
	}
	if ok, retry := s.totpLockout.Check("totp"); !ok {
		return toolError("Too many wrong codes. Authenticator unlock is paused for %s. Call unlock without totp_code so the user can unlock another way.", roundUp(retry))
	}
	valid, err := s.opts.TOTP.Verify(code)
	if err != nil {
		s.opts.Logger.Error("totp verification", "err", err)
		return toolError("Could not check the code (internal error). Call unlock without totp_code so the user can unlock another way.")
	}
	if valid {
		s.totpLockout.Succeed("totp")
		return nil
	}
	locked := s.totpLockout.Fail("totp")
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventAuthFailed, Outcome: audit.OutcomeDenied, Source: src,
		Summary: "Wrong or reused authenticator code (" + label + ")",
	})
	if locked {
		s.opts.Audit.Record(audit.Entry{Event: audit.EventLockout, Outcome: audit.OutcomeDenied, Source: src,
			Summary: "Too many wrong authenticator codes; code entry locked"})
	}
	return toolError("Wrong code.")
}

const wrongCode = "That code didn't work (it may be wrong, expired, or already used). Codes last about 30 seconds and work once. Don't retry automatically: ask the user for the current code, or call unlock without totp_code to unlock another way."

// unlockWithCode unlocks immediately with an authenticator code given up
// front. No request is created and no notification is sent.
func (s *Server) unlockWithCode(app gate.App, reason, chatID, code, src string) *mcp.CallToolResult {
	if res := s.checkCode(code, src, "unlock"); res != nil {
		if textOf(res) == "Wrong code." {
			return toolError(wrongCode)
		}
		return res
	}
	sess, err := s.opts.Gate.Unlock(app, reason, gate.MethodTOTP, 0)
	if err != nil {
		return toolError("%s.", capitalize(err.Error()))
	}
	return s.unlocked(app, sess, "", s.chatFor(app, chatID, reason), src)
}

func textOf(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

func (s *Server) newRequest(app gate.App, reason, chatID, src string) *mcp.CallToolResult {
	ap := s.approvers()
	ways := s.approvalWays(ap)
	if len(ways) == 0 {
		return toolError("Pintu has no unlock method set up yet. Ask the user to open Pintu on that computer and finish setup. Do not retry automatically.")
	}
	if !s.startLimit.Allow("") {
		return toolError("Too many unlock requests in a short time. Ask the user to approve or deny the waiting requests, or try again in a few minutes. Do not retry automatically.")
	}
	r, err := s.opts.Gate.CreateRequest(app, reason, src)
	if err != nil {
		return toolError("%s. Do not retry automatically.", capitalize(err.Error()))
	}
	s.opts.Logger.Info("unlock requested", "app", app.Name, "code", r.Code)
	// The chat that asked: its own ID, or one reserved for it, which
	// becomes a chat only if the unlock succeeds (a denied request leaves
	// no empty chat behind).
	cid := chats.NewID()
	if c, ok := s.opts.Chats.Use(chatID, app); ok {
		cid = c.ID
	}
	s.reqMu.Lock()
	s.reqChat[r.ID] = cid
	s.reqMu.Unlock()
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionRequested, Outcome: audit.OutcomeOK, RequestID: r.ID, Source: src,
		Summary: fmt.Sprintf("%s asked to unlock (%s): %s", app.Name, r.Code, orDash(r.Reason)),
		Detail:  map[string]any{"code": r.Code, "reason": r.Reason, "app": app.Name, "chat": cid},
	})
	link := ""
	if ap.Passkeys > 0 && s.opts.RequestURL != nil {
		link = s.opts.RequestURL(r.ID)
	}
	var b strings.Builder
	b.WriteString("Unlock needed. The user can't see this result: they can only unlock with what you write in your reply.\n\n")
	if link != "" {
		fmt.Fprintf(&b, "Unlock link: %s\n", link)
	}
	fmt.Fprintf(&b, "Verification code: %s\nrequest_id: %s\n\n%s\n\n", r.Code, r.ID, chatIDLine(cid))
	// Claude replies with the link and stops, rather than waiting in the
	// same turn: Claude's voice mode leaves links out of what it says
	// while it works, and shows them when it answers.
	if link != "" {
		fmt.Fprintf(&b, "Now reply to the user with the link and code as a Markdown link, like: [Unlock Pintu](%s), code %s. Let them know they can unlock %s. In voice, say the code but not the link (it shows in the chat). ", link, r.Code, joinOr(ways))
	} else {
		fmt.Fprintf(&b, "Now tell the user the code %s, and ask them to unlock %s. ", r.Code, joinOr(ways))
	}
	// No second call: approving unlocks Claude, so its next call works.
	b.WriteString("Then stop: don't call any more tools in this reply. When they say they've unlocked, carry on with what they asked: Pintu's tools work as soon as they unlock.")
	if s.opts.TOTP != nil && s.opts.TOTP.Enrolled() {
		b.WriteString(" If they give you a 6-digit authenticator code instead, call unlock with it as totp_code.")
	}
	fmt.Fprintf(&b, "\nExpires in %s.", humanDuration(time.Until(r.ExpiresAt).Round(time.Minute)))
	return text("%s", b.String())
}

func (s *Server) approvers() Approvers {
	if s.opts.Approvers != nil {
		return s.opts.Approvers()
	}
	return Approvers{Passkeys: 1}
}

// approvalWays lists, for Claude to relay, how the user can unlock.
func (s *Server) approvalWays(ap Approvers) []string {
	var ways []string
	if ap.Passkeys > 0 && ap.HomeScreen {
		ways = append(ways, "from Pintu on their phone's Home Screen")
	}
	if ap.Passkeys > 0 {
		ways = append(ways, "by opening the link and confirming with their passkey")
	}
	if ap.TouchID {
		ways = append(ways, "with "+localauth.Their+" "+localWhere())
	}
	if s.opts.TOTP != nil && s.opts.TOTP.Enrolled() {
		ways = append(ways, "by giving you the 6-digit code from their authenticator app")
	}
	return ways
}

func joinOr(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + ", or " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + ", or " + items[len(items)-1]
}

// approveWithCode verifies a TOTP code for a pending request. It returns a
// result only on failure; on success the caller proceeds to claim.
func (s *Server) approveWithCode(id, code, src string) *mcp.CallToolResult {
	r, ok := s.opts.Gate.Request(id)
	if !ok {
		return toolError("%s.", capitalize(gate.ErrUnknownRequest.Error()))
	}
	if r.State != gate.StatePending {
		return nil // already approved (another method won), denied or expired: claim reports it
	}
	if res := s.checkCode(code, src, "request "+r.Code); res != nil {
		if textOf(res) != "Wrong code." {
			return res
		}
		r, _ = s.opts.Gate.RecordCodeFailure(id)
		if r.State == gate.StateDenied {
			return toolError("Wrong code. Request %s was cancelled after %d failed tries. Start a new request when the user is ready.", r.Code, s.opts.Gate.Config().MaxCodeAttempts)
		}
		return toolError(wrongCode)
	}
	if _, err := s.opts.Gate.Approve(id, gate.MethodTOTP, 0); err != nil {
		return nil // another method approved it in the meantime; claim reports it
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: id, Source: src,
		Summary: fmt.Sprintf("Request %s approved with an authenticator code", r.Code),
	})
	return nil
}

func (s *Server) claim(ctx context.Context, app gate.App, id, chatID, src string) *mcp.CallToolResult {
	called := time.Now()
	if r, ok := s.opts.Gate.Request(id); ok && r.State == gate.StatePending && s.approvalWait() > 0 {
		wctx, cancel := context.WithTimeout(ctx, s.approvalWait())
		s.opts.Gate.Wait(wctx, id)
		cancel()
	}
	res, err := s.opts.Gate.Claim(id)
	// Where the time went: when Claude came back for the request, how long
	// this call waited, and the state it found.
	s.opts.Logger.Info("unlock request: Claude asked for the result", "code", res.Request.Code, "state", string(res.Request.State),
		"since_asked", time.Since(res.Request.CreatedAt).Round(100*time.Millisecond).String(),
		"waited", time.Since(called).Round(100*time.Millisecond).String())
	switch {
	case errors.Is(err, gate.ErrDenied):
		return toolError("The user denied unlock request %s. Do not retry automatically.", res.Request.Code)
	case errors.Is(err, gate.ErrRequestExpired):
		return toolError("Unlock request %s expired before it was approved. Ask the user if they'd like you to send a new request.", res.Request.Code)
	case err != nil:
		return toolError("%s.", capitalize(err.Error()))
	case res.Session == nil:
		how := "the code " + res.Request.Code
		if s.approvers().Passkeys > 0 && s.opts.RequestURL != nil {
			how = fmt.Sprintf("the unlock link %s and code %s", s.opts.RequestURL(res.Request.ID), res.Request.Code)
		}
		return text(`Request %s is still waiting for the user to unlock.

Do not retry on your own. Ask the user to unlock with %s (write them in your reply again if you haven't yet: the user can't see tool results), or to give you a 6-digit code. When they say they've unlocked, carry on with what they asked.`, res.Request.Code, how)
	}
	// The chat: the ID it passes, or the one that asked (a chat from now on).
	c, ok := s.opts.Chats.Use(chatID, app)
	if !ok {
		s.reqMu.Lock()
		reserved := s.reqChat[id]
		s.reqMu.Unlock()
		if reserved != "" {
			c = s.opts.Chats.StartAs(reserved, app, res.Request.Reason)
		} else {
			c = s.opts.Chats.Start(app, res.Request.Reason)
		}
	}
	return unlockedText(s, app, *res.Session, c)
}

// unlocked tells Claude it can go ahead, and records the unlock (one made
// right away with an authenticator code).
func (s *Server) unlocked(app gate.App, sess gate.Session, requestID string, c chats.Chat, src string) *mcp.CallToolResult {
	s.recordUnlock(app, sess, requestID, c, src)
	return unlockedText(s, app, sess, c)
}

func (s *Server) recordUnlock(app gate.App, sess gate.Session, requestID string, c chats.Chat, src string) {
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionStarted, Outcome: audit.OutcomeOK, RequestID: requestID, SessionID: sess.ID, Source: src,
		Summary: fmt.Sprintf("Unlocked for %s (approved %s)", app.Name, sess.ApprovedVia.Describe()),
		Detail:  map[string]any{"code": sess.RequestCode, "reason": sess.Reason, "approved_via": string(sess.ApprovedVia), "app": app.Name, "chat": c.ID},
	})
}

// claimed: a request was answered by an unlock (approved, or a direct
// unlock while it waited). The chat that asked becomes a chat, and an
// unlock the request started goes in the activity log.
func (s *Server) claimed(r gate.Request, sess gate.Session, started bool) {
	s.reqMu.Lock()
	cid := s.reqChat[r.ID]
	s.reqMu.Unlock()
	var c chats.Chat
	if cid != "" {
		c = s.opts.Chats.StartAs(cid, r.App, r.Reason)
		s.reqMu.Lock()
		for k, x := range s.resumes { // never used: forget after an hour
			if s.opts.Now().Sub(x.CreatedAt) > time.Hour {
				delete(s.resumes, k)
			}
		}
		s.resumes[cid] = r
		s.reqMu.Unlock()
	}
	if started {
		s.recordUnlock(r.App, sess, r.ID, c, r.Origin)
	}
}

// unlockedText tells Claude it can go ahead.
func unlockedText(s *Server, app gate.App, sess gate.Session, c chats.Chat) *mcp.CallToolResult {
	return text(`Pintu is unlocked for %s (approved %s).

%s

You can now call run_command, read_file, write_file, and any enabled MCP tools. Locks automatically after %s idle, at most %s (%s), or when locked by the user.`,
		app.Name, sess.ApprovedVia.Describe(), chatLine(c), humanDuration(time.Duration(sess.IdleSeconds)*time.Second),
		humanDuration(s.opts.Gate.Config().MaxLifetime), sess.EndsAt.UTC().Format("2006-01-02 15:04 UTC"))
}

func (s *Server) lock(ctx context.Context, req *mcp.CallToolRequest, in lockIn) (*mcp.CallToolResult, any, error) {
	app := appOf(req)
	sess, ok := s.opts.Gate.Lock(app.ID)
	if !ok {
		return text("Pintu was already locked."), nil, nil
	}
	d := map[string]any{"app": app.Name}
	if c, ok := s.opts.Chats.Use(in.PintuChat, app); ok {
		d["chat"] = c.ID
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: sess.ID, Source: source(req),
		Summary: app.Name + " locked Pintu", Detail: d,
	})
	return text("Pintu is now locked for %s.", app.Name), nil, nil
}

// phoneLink hands Claude a short-lived link to Pintu's phone page. It needs
// no unlock: the page asks for the user's passkey, and the link never adds
// one (a connected app that could add a passkey could unlock by itself).
func (s *Server) phoneLink(ctx context.Context, req *mcp.CallToolRequest, in phoneLinkIn) (*mcp.CallToolResult, any, error) {
	app := appOf(req)
	if s.approvers().Passkeys == 0 {
		return toolError("Pintu has no passkey yet, so the phone page can't open. Ask the user to add their phone in Pintu on their computer: Settings → Ways to unlock → Connect a phone. That opens Pintu's page on the phone, ready to add to the Home Screen."), nil, nil
	}
	p, err := s.opts.PhoneLink()
	if err != nil {
		return toolError("%s. Try again in a minute.", capitalize(err.Error())), nil, nil
	}
	d := map[string]any{"app": app.Name}
	if c, ok := s.opts.Chats.Use(in.PintuChat, app); ok {
		d["chat"] = c.ID
	}
	s.opts.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: source(req),
		Summary: app.Name + " asked for a link to Pintu's phone page", Detail: d})
	var b strings.Builder
	fmt.Fprintf(&b, "Link to Pintu's page for the user's phone (works for %s): %s\n\n", humanDuration(time.Until(p.Expires).Round(time.Minute)), p.URL)
	fmt.Fprintf(&b, "Reply with it as a Markdown link, like: [Open Pintu on your phone](%s). ", p.URL)
	b.WriteString("Tell the user to open it on their phone and confirm with their passkey; the page then shows how to add it to the Home Screen. From there they can unlock Pintu for you whenever they like, with Face ID or Touch ID, without waiting for a link from you. Opened on a computer, the link shows a QR code to scan with the phone. In voice, don't read the link out: it shows in the chat.")
	if p.TailnetOnly {
		b.WriteString(" Pintu's pages are limited to the user's Tailscale network, so their phone needs Tailscale connected.")
	}
	return text("%s", b.String()), nil, nil
}

// ---- run_command / read_file / write_file ----

func (s *Server) runCommand(ctx context.Context, req *mcp.CallToolRequest, in runCommandIn) (*mcp.CallToolResult, any, error) {
	cl, deny := s.authorize(req, "run_command", "Ran", truncate(in.Command, 120), in.PintuChat)
	if deny != nil {
		return deny, nil, nil
	}
	start := time.Now()
	timeout := time.Duration(in.TimeoutSeconds) * time.Second
	asked := timeout
	if asked == 0 {
		asked = s.opts.Tools.Config().DefaultTimeout
	}
	timeout = s.capTimeout(timeout)
	var res tools.CommandResult
	var err error
	p := s.untilPrompt(ctx, func(ctx context.Context) {
		res, err = s.opts.Tools.RunCommand(ctx, in.Command, in.Cwd, timeout, cl.sess.ID)
	})
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "run_command", SessionID: cl.sess.ID, Source: source(req),
		Summary:    truncate(in.Command, 300),
		DurationMS: time.Since(start).Milliseconds(),
		Detail:     map[string]any{"command": truncate(in.Command, 4000), "cwd": in.Cwd, "chat": cl.chat},
	}
	if p != nil {
		return s.stoppedByPrompt(entry, *p), nil, nil
	}
	if err != nil {
		entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
		s.opts.Audit.Record(entry)
		return toolError("%s", capitalize(err.Error())), nil, nil
	}
	entry.Outcome = audit.OutcomeOK
	entry.Detail["cwd"] = res.Cwd
	entry.Detail["exit_code"] = res.ExitCode
	entry.Detail["stdout_bytes"] = res.Stdout.Total
	entry.Detail["stderr_bytes"] = res.Stderr.Total
	if res.Stdout.SavedPath != "" {
		entry.Detail["stdout_saved"] = res.Stdout.SavedPath
	}
	if res.Stderr.SavedPath != "" {
		entry.Detail["stderr_saved"] = res.Stderr.SavedPath
	}
	if res.TimedOut {
		entry.Detail["timed_out"] = true
	}
	s.opts.Audit.Record(entry)
	out := formatCommand(res, s.opts.Tools.Config().OutputRetention)
	if res.TimedOut && timeout < asked {
		out += fmt.Sprintf("\nNote: Pintu is reached through Cloudflare, which ends any request at %d s, so commands here stop after %d s. Start longer work in the background with its output redirected to a file (nohup … > out.log 2>&1 &), then check the file.\n",
			int(s.opts.RequestLimit()/time.Second), int(timeout/time.Second))
	}
	if res.TimedOut && runtime.GOOS == "darwin" {
		out += "\nIf it used Desktop, Documents, Downloads, iCloud Drive or another protected place, macOS may be asking on the user's Mac whether Pintu can access it: tell the user to check their Mac and allow it, then try again.\n"
	}
	return text("%s", out), nil, nil
}

func formatCommand(r tools.CommandResult, retention time.Duration) string {
	var b strings.Builder
	switch {
	case r.TimedOut:
		fmt.Fprintf(&b, "Timed out after %.1f s; the command and its child processes were killed.\n", r.Duration.Seconds())
	case r.Signal != "":
		fmt.Fprintf(&b, "Killed by signal %s after %.1f s.\n", r.Signal, r.Duration.Seconds())
	default:
		fmt.Fprintf(&b, "Exit code %d after %.1f s.\n", r.ExitCode, r.Duration.Seconds())
	}
	fmt.Fprintf(&b, "cwd: %s\n", r.Cwd)
	var saved, notes []string
	stream := func(name string, st tools.Stream) {
		switch {
		case st.Total == 0:
			fmt.Fprintf(&b, "\n%s: (empty)\n", name)
			return
		case st.Truncated:
			fmt.Fprintf(&b, "\n%s (%d bytes; only the start and end are shown):\n%s", name, st.Total, st.Text)
		default:
			fmt.Fprintf(&b, "\n%s (%d bytes):\n%s", name, st.Total, st.Text)
		}
		if !strings.HasSuffix(st.Text, "\n") {
			b.WriteString("\n")
		}
		if st.SavedPath != "" {
			saved = append(saved, fmt.Sprintf("  %s: %s", name, st.SavedPath))
		}
		if st.SaveNote != "" {
			notes = append(notes, fmt.Sprintf("%s: %s.", name, st.SaveNote))
		}
	}
	stream("stdout", r.Stdout)
	stream("stderr", r.Stderr)
	if len(saved) > 0 {
		fmt.Fprintf(&b, "\nFull output saved to:\n%s\nRead it with read_file (use offset to page) or search it with run_command (grep -n, sed -n, tail). These files are deleted when Pintu locks, or after %s.\n",
			strings.Join(saved, "\n"), humanDuration(retention))
	}
	for _, n := range notes {
		fmt.Fprintf(&b, "\nNote: %s\n", n)
	}
	return b.String()
}

func humanBytes(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

func (s *Server) readFile(ctx context.Context, req *mcp.CallToolRequest, in readFileIn) (*mcp.CallToolResult, any, error) {
	cl, deny := s.authorize(req, "read_file", "Read", in.Path, in.PintuChat)
	if deny != nil {
		return deny, nil, nil
	}
	// An image comes back as one. (Looking at its first bytes can meet a
	// privacy prompt too: within the safety net.)
	if path, err := s.opts.Tools.ResolvePath(in.Path); err == nil && in.Offset == 0 {
		isImage := false
		if p := s.untilPrompt(ctx, func(context.Context) { isImage = imageFile(path) }); p != nil {
			return s.stoppedByPrompt(audit.Entry{Event: audit.EventToolCall, Tool: "read_file", SessionID: cl.sess.ID, Source: source(req),
				Summary: "read " + path, Detail: map[string]any{"path": path, "chat": cl.chat}}, *p), nil, nil
		}
		if isImage {
			return s.readImage(ctx, req, in, cl, path)
		}
	}
	var res tools.ReadResult
	var err error
	p := s.untilPrompt(ctx, func(context.Context) { res, err = s.opts.Tools.ReadFile(in.Path, in.Offset, in.MaxBytes) })
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "read_file", SessionID: cl.sess.ID, Source: source(req),
		Summary: "read " + in.Path, Detail: map[string]any{"path": in.Path, "offset": in.Offset, "chat": cl.chat},
	}
	if p != nil {
		return s.stoppedByPrompt(entry, *p), nil, nil
	}
	if err != nil {
		entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
		s.opts.Audit.Record(entry)
		return toolError("%s", capitalize(err.Error())), nil, nil
	}
	entry.Outcome, entry.Summary = audit.OutcomeOK, "read "+res.Path
	entry.Detail["path"], entry.Detail["bytes_read"] = res.Path, res.BytesRead
	s.opts.Audit.Record(entry)

	var b strings.Builder
	fmt.Fprintf(&b, "%s — %d bytes total", res.Path, res.Size)
	if res.BytesRead > 0 {
		fmt.Fprintf(&b, "; bytes %d–%d", res.Offset, res.Offset+int64(res.BytesRead)-1)
	}
	if res.Encoding == "base64" {
		b.WriteString(" (binary, base64-encoded)")
	}
	b.WriteString(":\n")
	b.WriteString(res.Content)
	if res.Truncated {
		fmt.Fprintf(&b, "\n\n(Truncated: %d more bytes. Call read_file with offset=%d to continue.)", res.Size-res.NextOffset, res.NextOffset)
	}
	return text("%s", b.String()), nil, nil
}

func (s *Server) writeFile(ctx context.Context, req *mcp.CallToolRequest, in writeFileIn) (*mcp.CallToolResult, any, error) {
	cl, deny := s.authorize(req, "write_file", "Wrote", in.Path, in.PintuChat)
	if deny != nil {
		return deny, nil, nil
	}
	var res tools.WriteResult
	var err error
	p := s.untilPrompt(ctx, func(context.Context) {
		res, err = s.opts.Tools.WriteFile(in.Path, in.Content, in.Encoding, in.Mode, in.CreateDirs)
	})
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "write_file", SessionID: cl.sess.ID, Source: source(req),
		Summary: "write " + in.Path, Detail: map[string]any{"path": in.Path, "mode": orDefault(in.Mode, tools.ModeOverwrite), "chat": cl.chat},
	}
	if p != nil {
		return s.stoppedByPrompt(entry, *p), nil, nil
	}
	if err != nil {
		entry.Outcome, entry.Detail["error"] = audit.OutcomeError, err.Error()
		s.opts.Audit.Record(entry)
		return toolError("%s", capitalize(err.Error())), nil, nil
	}
	entry.Outcome = audit.OutcomeOK
	entry.Summary = fmt.Sprintf("write %s (%d bytes)", res.Path, res.BytesWritten)
	entry.Detail["path"], entry.Detail["bytes"], entry.Detail["sha256"] = res.Path, res.BytesWritten, res.SHA256
	s.opts.Audit.Record(entry)
	verb := "Wrote"
	if in.Mode == tools.ModeAppend {
		verb = "Appended"
	}
	created := ""
	if res.Created {
		created = " (new file)"
	}
	return text("%s %d bytes to %s%s.", verb, res.BytesWritten, res.Path, created), nil, nil
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// approvalWait is how long start_session(request_id) waits: ApprovalWait,
// or less where the route ends long requests (Cloudflare: 100 s).
func (s *Server) approvalWait() time.Duration {
	w := s.opts.ApprovalWait
	if s.opts.RequestLimit != nil {
		if l := s.opts.RequestLimit(); l > 0 && w > l-10*time.Second {
			w = l - 10*time.Second
		}
	}
	return w
}

// capTimeout returns a command's timeout (0: the default), kept within the
// route's request limit.
func (s *Server) capTimeout(t time.Duration) time.Duration {
	if t == 0 {
		t = s.opts.Tools.Config().DefaultTimeout
	}
	if s.opts.RequestLimit == nil {
		return t
	}
	l := s.opts.RequestLimit()
	if l <= 0 {
		return t
	}
	max := l - 10*time.Second
	if t > max {
		return max
	}
	return t
}

// shellName is what runs commands, for the tool's description: Claude has to
// know when it isn't a Unix shell.
func shellName(c tools.Config) string {
	switch {
	case c.IsPowerShell():
		return "PowerShell on Windows"
	case runtime.GOOS == "windows" && len(c.Shell) > 0:
		return filepath.Base(c.Shell[0]) + " on Windows"
	case runtime.GOOS == "darwin":
		return "the user's login shell on macOS"
	}
	return "the user's login shell on Linux"
}

// localWhere is where the owner approves on the computer itself.
func localWhere() string {
	if runtime.GOOS == "darwin" {
		return "from the Pintu icon in their menu bar"
	}
	return "in Pintu's window on that computer"
}

// addScreenshot registers screenshot.
func (s *Server) addScreenshot() {
	if screen.WholeScreenOnly {
		addTool(s, &mcp.Tool{
			Name:  "screenshot",
			Title: "Take a screenshot",
			Description: `Take a screenshot of the user's screen and see it (all of it: every display, side by side). Always tell the user what you captured. The first time, their desktop asks them to allow it, so they need to be at the computer.

It comes back scaled to 1568 px on the long side. To read small text, pass crop (a region, in the screenshot's own pixels, returned at full resolution) or a larger max_size.`,
			Annotations: &mcp.ToolAnnotations{Title: "Take a screenshot", ReadOnlyHint: true, OpenWorldHint: ptr(false)},
		}, func(ctx context.Context, req *mcp.CallToolRequest, in wholeScreenIn) (*mcp.CallToolResult, any, error) {
			return s.screenshot(ctx, req, screenshotIn{PintuChat: in.PintuChat, MaxSize: in.MaxSize, Crop: in.Crop})
		})
		return
	}
	addTool(s, &mcp.Tool{
		Name:  "screenshot",
		Title: "Take a screenshot",
		Description: `Take a screenshot on the user's computer and see it: a display (the main one by default), an app's frontmost window (app, optionally window_title), or a window by id (list_windows shows the windows on screen). Always tell the user what you captured.

It comes back scaled to 1568 px on the long side. To read small text, pass crop (a region, in the screenshot's own pixels, returned at full resolution) or a larger max_size. Useful where an app's accessibility tree is slow or empty (Electron apps, for example).`,
		Annotations: &mcp.ToolAnnotations{Title: "Take a screenshot", ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.screenshot)
}
