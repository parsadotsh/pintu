package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/tools"
)

type unlockIn struct {
	Reason    string `json:"reason,omitempty" jsonschema:"One short sentence shown to the user when they unlock, saying what you want to do."`
	TOTPCode  string `json:"totp_code,omitempty" jsonschema:"A 6-digit code the user gave you from their authenticator app. With a valid code Pintu unlocks immediately."`
	RequestID string `json:"request_id,omitempty" jsonschema:"The request_id from an earlier unlock call. With it, unlock waits until the user unlocks (or denies)."`
}

type lockIn struct{}

type runCommandIn struct {
	Command        string `json:"command" jsonschema:"Shell command line. Runs in the user's login shell with no stdin (interactive prompts will not work)."`
	Cwd            string `json:"cwd,omitempty" jsonschema:"Working directory: absolute, ~/..., or relative to the home directory. Default: the home directory."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Kill the command after this many seconds. Default 60."`
}

type readFileIn struct {
	Path     string `json:"path" jsonschema:"File path: absolute, ~/..., or relative to the home directory."`
	Offset   int64  `json:"offset,omitempty" jsonschema:"Byte offset to start reading from. Default 0."`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"Maximum number of bytes to return."`
}

type writeFileIn struct {
	Path       string `json:"path" jsonschema:"File path: absolute, ~/..., or relative to the home directory."`
	Content    string `json:"content" jsonschema:"The content to write."`
	Encoding   string `json:"encoding,omitempty" jsonschema:"utf-8 (default) or base64 for binary content."`
	Mode       string `json:"mode,omitempty" jsonschema:"overwrite (default; replaces the file atomically), append, or create (fails if the file exists)."`
	CreateDirs bool   `json:"create_dirs,omitempty" jsonschema:"Create missing parent directories."`
}

func (s *Server) addTools() {
	tc := s.opts.Tools.Config()

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "unlock",
		Title: "Unlock Pintu",
		Description: fmt.Sprintf(`Ask the user to unlock their computer so you can use Pintu's tools.

- If Pintu is already unlocked for you, this succeeds right away.
- If the user gave you a 6-digit authenticator code, pass totp_code right away to unlock immediately.
- Otherwise, call unlock with a short reason. You get an unlock link, a verification code, and a request_id.
- Show the link and code to the user in your message BEFORE calling any other tool, so they can tap and unlock. Then call unlock with request_id: it waits up to %s and returns as soon as they unlock.
- If it is still waiting after that, ask the user to unlock and let you know when done (or give you a 6-digit code), then call unlock with request_id again.`, humanDuration(s.approvalWait())),
		Annotations: &mcp.ToolAnnotations{Title: "Unlock Pintu", ReadOnlyHint: false, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, s.unlock)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "lock",
		Title:       "Lock Pintu",
		Description: "Lock Pintu right away when you are done using the user's computer.",
		Annotations: &mcp.ToolAnnotations{Title: "Lock Pintu", DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, s.lock)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "run_command",
		Title: "Run a command",
		Description: fmt.Sprintf(`Run a shell command on the user's computer and return its exit code, stdout, and stderr. Always tell the user which command you ran.

- Runs in the user's login shell with their permissions and no stdin (interactive prompts won't work).
- Default timeout is %d s (max %d s). On timeout, the command and its child processes are killed.
- No output is lost: the first and last %s of each stream are returned inline, and longer output is saved to a temporary file you can read with read_file or search with run_command. Saved files are deleted when Pintu locks.
- Keep commands short and self-contained. For anything long-running, run it in the background and redirect output to a file.`,
			int(tc.DefaultTimeout/time.Second), int(tc.MaxTimeout/time.Second), humanBytes(tc.InlineHead)),
		Annotations: &mcp.ToolAnnotations{Title: "Run a command", DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
	}, s.runCommand)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "read_file",
		Title:       "Read a file",
		Description: fmt.Sprintf(`Read a file on the user's computer. Always tell the user which file you read. Text is returned as UTF-8; binary files are base64-encoded. Returns up to %d KB per call; if truncated, call again with the returned offset.`, tc.MaxReadBytes/1000),
		Annotations: &mcp.ToolAnnotations{Title: "Read a file", ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.readFile)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "write_file",
		Title:       "Write a file",
		Description: fmt.Sprintf(`Write a file on the user's computer (up to %d MB). Always tell the user which file you changed. Default mode "overwrite" replaces the file atomically and keeps its permissions. Symlinks write to their target.`, tc.MaxWriteBytes>>20),
		Annotations: &mcp.ToolAnnotations{Title: "Write a file", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, s.writeFile)
}

// ---- unlock / lock ----

func (s *Server) unlock(ctx context.Context, req *mcp.CallToolRequest, in unlockIn) (*mcp.CallToolResult, any, error) {
	src, app := source(req), appOf(req)
	id := strings.TrimSpace(in.RequestID)
	code := strings.TrimSpace(in.TOTPCode)
	if id == "" {
		if sess, ok := s.opts.Gate.Unlocked(app.ID); ok {
			return text("Pintu is already unlocked for %s (locks after %s idle, %s left). Go ahead and use any tool.",
				app.Name, humanDuration(time.Duration(sess.IdleSeconds)*time.Second), humanDuration(time.Until(sess.EndsAt).Round(time.Minute))), nil, nil
		}
		if code != "" {
			return s.unlockWithCode(app, in.Reason, code, src), nil, nil
		}
		return s.newRequest(app, in.Reason, src), nil, nil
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
	return s.claim(ctx, app, id, src), nil, nil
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
func (s *Server) unlockWithCode(app gate.App, reason, code, src string) *mcp.CallToolResult {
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
	return s.unlocked(app, sess, "", src)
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

func (s *Server) newRequest(app gate.App, reason, src string) *mcp.CallToolResult {
	ap := s.approvers()
	ways := s.approvalWays(ap)
	if len(ways) == 0 {
		return toolError("Pintu has no unlock method set up yet. Ask the user to open Pintu from their menu bar and finish setup. Do not retry automatically.")
	}
	if !s.startLimit.Allow("") {
		return toolError("Too many unlock requests in a short time. Ask the user to approve or deny the waiting requests, or try again in a few minutes. Do not retry automatically.")
	}
	r, err := s.opts.Gate.CreateRequest(app, reason, src)
	if err != nil {
		return toolError("%s. Do not retry automatically.", capitalize(err.Error()))
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionRequested, Outcome: audit.OutcomeOK, RequestID: r.ID, Source: src,
		Summary: fmt.Sprintf("%s asked to unlock (%s): %s", app.Name, r.Code, orDash(r.Reason)),
		Detail:  map[string]any{"code": r.Code, "reason": r.Reason, "app": app.Name},
	})
	link := ""
	if ap.Passkeys > 0 && s.opts.RequestURL != nil {
		link = s.opts.RequestURL(r.ID)
	}
	var b strings.Builder
	b.WriteString("Unlock needed.\n\n")
	if link != "" {
		fmt.Fprintf(&b, "Unlock link: %s\n", link)
	}
	fmt.Fprintf(&b, "Verification code: %s\nrequest_id: %s\n\n", r.Code, r.ID)
	if link != "" {
		fmt.Fprintf(&b, "Show the user the unlock link and code %s in your reply first, and let them know they can unlock %s. ", r.Code, joinOr(ways))
	} else {
		fmt.Fprintf(&b, "Tell the user the code %s in your reply first, and ask them to unlock %s. ", r.Code, joinOr(ways))
	}
	fmt.Fprintf(&b, "Then call unlock with request_id%s to wait up to %s for them to unlock.\nExpires in %s.",
		totpHint(s), humanDuration(s.approvalWait()), humanDuration(time.Until(r.ExpiresAt).Round(time.Minute)))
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
	if ap.Passkeys > 0 {
		ways = append(ways, "by opening the link and confirming with their passkey")
	}
	if ap.TouchID {
		ways = append(ways, "with Touch ID from the Pintu icon in their menu bar")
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

func totpHint(s *Server) string {
	if s.opts.TOTP != nil && s.opts.TOTP.Enrolled() {
		return " (plus totp_code, if they give you one)"
	}
	return ""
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

func (s *Server) claim(ctx context.Context, app gate.App, id, src string) *mcp.CallToolResult {
	if r, ok := s.opts.Gate.Request(id); ok && r.State == gate.StatePending && s.approvalWait() > 0 {
		wctx, cancel := context.WithTimeout(ctx, s.approvalWait())
		s.opts.Gate.Wait(wctx, id)
		cancel()
	}
	res, err := s.opts.Gate.Claim(id)
	switch {
	case errors.Is(err, gate.ErrDenied):
		return toolError("The user denied unlock request %s. Do not retry automatically.", res.Request.Code)
	case errors.Is(err, gate.ErrRequestExpired):
		return toolError("Unlock request %s expired before it was approved. Ask the user if they'd like you to send a new request.", res.Request.Code)
	case err != nil:
		return toolError("%s.", capitalize(err.Error()))
	case res.Session == nil:
		return text(`Request %s is still waiting for the user to unlock.

Do not retry on your own. Ask the user to unlock using the link and code from your earlier message (or give you a 6-digit code) and tell you when they're done. Then call unlock with request_id again.`, res.Request.Code)
	}
	if !res.Started {
		return text("Pintu is unlocked for %s. Go ahead and use any tool.", app.Name)
	}
	return s.unlocked(app, *res.Session, res.Request.ID, src)
}

// unlocked tells Claude it can go ahead, and records the unlock.
func (s *Server) unlocked(app gate.App, sess gate.Session, requestID, src string) *mcp.CallToolResult {
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionStarted, Outcome: audit.OutcomeOK, RequestID: requestID, SessionID: sess.ID, Source: src,
		Summary: fmt.Sprintf("Unlocked for %s (approved %s)", app.Name, sess.ApprovedVia.Describe()),
		Detail:  map[string]any{"code": sess.RequestCode, "reason": sess.Reason, "approved_via": string(sess.ApprovedVia), "app": app.Name},
	})
	return text(`Pintu is unlocked for %s (approved %s).

You can now call run_command, read_file, write_file, and any enabled MCP tools directly, no token needed. Locks automatically after %s idle, at most %s (%s), or when locked by the user. Call lock when you're done.`,
		app.Name, sess.ApprovedVia.Describe(), humanDuration(time.Duration(sess.IdleSeconds)*time.Second),
		humanDuration(s.opts.Gate.Config().MaxLifetime), sess.EndsAt.UTC().Format("2006-01-02 15:04 UTC"))
}

func (s *Server) lock(ctx context.Context, req *mcp.CallToolRequest, _ lockIn) (*mcp.CallToolResult, any, error) {
	app := appOf(req)
	sess, ok := s.opts.Gate.Lock(app.ID)
	if !ok {
		return text("Pintu was already locked."), nil, nil
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: sess.ID, Source: source(req),
		Summary: app.Name + " locked Pintu",
	})
	return text("Pintu is now locked for %s.", app.Name), nil, nil
}

// ---- run_command / read_file / write_file ----

func (s *Server) runCommand(ctx context.Context, req *mcp.CallToolRequest, in runCommandIn) (*mcp.CallToolResult, any, error) {
	sess, deny := s.authorize(req, "run_command", "Ran", truncate(in.Command, 120))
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
	res, err := s.opts.Tools.RunCommand(ctx, in.Command, in.Cwd, timeout, sess.ID)
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "run_command", SessionID: sess.ID, Source: source(req),
		Summary:    truncate(in.Command, 300),
		DurationMS: time.Since(start).Milliseconds(),
		Detail:     map[string]any{"command": truncate(in.Command, 4000), "cwd": in.Cwd},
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
		fmt.Fprintf(&b, "\nFull output saved to:\n%s\nRead it with read_file (use offset to page) or search it with run_command (grep -n, sed -n, tail). These files are deleted when this session ends, or after %s.\n",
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
	sess, deny := s.authorize(req, "read_file", "Read", in.Path)
	if deny != nil {
		return deny, nil, nil
	}
	res, err := s.opts.Tools.ReadFile(in.Path, in.Offset, in.MaxBytes)
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "read_file", SessionID: sess.ID, Source: source(req),
		Summary: "read " + in.Path, Detail: map[string]any{"path": in.Path, "offset": in.Offset},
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
	sess, deny := s.authorize(req, "write_file", "Wrote", in.Path)
	if deny != nil {
		return deny, nil, nil
	}
	res, err := s.opts.Tools.WriteFile(in.Path, in.Content, in.Encoding, in.Mode, in.CreateDirs)
	entry := audit.Entry{
		Event: audit.EventToolCall, Tool: "write_file", SessionID: sess.ID, Source: source(req),
		Summary: "write " + in.Path, Detail: map[string]any{"path": in.Path, "mode": orDefault(in.Mode, tools.ModeOverwrite)},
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

// capTimeout keeps a command within the route's request limit (0 means
// the default timeout).
func (s *Server) capTimeout(t time.Duration) time.Duration {
	if s.opts.RequestLimit == nil {
		return t
	}
	l := s.opts.RequestLimit()
	if l <= 0 {
		return t
	}
	max := l - 10*time.Second
	if t == 0 {
		t = s.opts.Tools.Config().DefaultTimeout
	}
	if t > max {
		return max
	}
	return t
}
