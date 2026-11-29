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

type startSessionIn struct {
	Reason    string `json:"reason,omitempty" jsonschema:"One short sentence shown to the user on the approval screen, saying what you want to do."`
	TOTPCode  string `json:"totp_code,omitempty" jsonschema:"A 6-digit code the user gave you from their authenticator app. With a valid code the session starts immediately."`
	RequestID string `json:"request_id,omitempty" jsonschema:"The request_id from an earlier start_session call. With it, start_session waits for the user's decision and returns the session token once they approve."`
}

type endSessionIn struct {
	SessionToken string `json:"session_token" jsonschema:"The session token from start_session."`
}

type runCommandIn struct {
	SessionToken   string `json:"session_token" jsonschema:"The session token from start_session."`
	Command        string `json:"command" jsonschema:"Shell command line. Runs in the user's login shell with no stdin (interactive prompts will not work)."`
	Cwd            string `json:"cwd,omitempty" jsonschema:"Working directory: absolute, ~/..., or relative to the home directory. Default: the home directory."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Kill the command after this many seconds. Default 60."`
}

type readFileIn struct {
	SessionToken string `json:"session_token" jsonschema:"The session token from start_session."`
	Path         string `json:"path" jsonschema:"File path: absolute, ~/..., or relative to the home directory."`
	Offset       int64  `json:"offset,omitempty" jsonschema:"Byte offset to start reading from. Default 0."`
	MaxBytes     int    `json:"max_bytes,omitempty" jsonschema:"Maximum number of bytes to return."`
}

type writeFileIn struct {
	SessionToken string `json:"session_token" jsonschema:"The session token from start_session."`
	Path         string `json:"path" jsonschema:"File path: absolute, ~/..., or relative to the home directory."`
	Content      string `json:"content" jsonschema:"The content to write."`
	Encoding     string `json:"encoding,omitempty" jsonschema:"utf-8 (default) or base64 for binary content."`
	Mode         string `json:"mode,omitempty" jsonschema:"overwrite (default; replaces the file atomically), append, or create (fails if the file exists)."`
	CreateDirs   bool   `json:"create_dirs,omitempty" jsonschema:"Create missing parent directories."`
}

func (s *Server) addTools() {
	tc := s.opts.Tools.Config()

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "start_session",
		Title: "Start a session",
		Description: `Start a session on the user's computer. The user must approve it. Pass the session_token you get to every other tool.

- If the user already gave you a 6-digit authenticator code (for example "connect to my laptop, 603501"), call start_session with totp_code right away. The session starts immediately.
- Otherwise call start_session with a short reason. You get an approval link, a verification code and a request_id.
- Show the user the link and the code in your reply text, BEFORE any other tool call, so they can tap the link and approve. Then call start_session with request_id: it waits up to 2 minutes and returns the session_token as soon as they approve.
- If it is still waiting after that, ask the user to approve and to tell you when they have; then call start_session with request_id again. If they give you a 6-digit code instead, pass request_id and totp_code.`,
		Annotations: &mcp.ToolAnnotations{Title: "Start a session", ReadOnlyHint: false, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, s.startSession)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "end_session",
		Title:       "End the session",
		Description: "End the current session. Call this when you are done with the user's computer.",
		Annotations: &mcp.ToolAnnotations{Title: "End the session", DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, s.endSession)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "run_command",
		Title: "Run a command",
		Description: fmt.Sprintf(`Run a shell command on the user's computer and return its exit code, stdout and stderr. Tell the user which command you ran.

- Runs with the user's permissions in their login shell, with no stdin.
- Default timeout is %d s, maximum %d s. On timeout the command and all its child processes are killed.
- No output is lost. For each stream, the first and last %s are returned inline. If there is more, the whole stream is saved to a file whose path is in the result; read it with read_file (using offset) or search it with run_command (grep, sed -n, tail). Saved files are deleted when the session ends.
- Use it for short, self-contained commands. For anything long-running, start it in the background and redirect its output to a file.`,
			int(tc.DefaultTimeout/time.Second), int(tc.MaxTimeout/time.Second), humanBytes(tc.InlineHead)),
		Annotations: &mcp.ToolAnnotations{Title: "Run a command", DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
	}, s.runCommand)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "read_file",
		Title: "Read a file",
		Description: fmt.Sprintf(`Read a file on the user's computer. Tell the user which file you read. Text is returned as UTF-8; binary content is returned base64-encoded.
Returns at most %d KB per call. If the result says it was truncated, call again with the given offset to read more.`, tc.MaxReadBytes/1000),
		Annotations: &mcp.ToolAnnotations{Title: "Read a file", ReadOnlyHint: true, OpenWorldHint: ptr(false)},
	}, s.readFile)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "write_file",
		Title: "Write a file",
		Description: fmt.Sprintf(`Write a file on the user's computer (up to %d MB). Tell the user which file you changed.
In the default "overwrite" mode the file is replaced atomically and keeps its permissions. If the path is a symlink, its target is written.`, tc.MaxWriteBytes>>20),
		Annotations: &mcp.ToolAnnotations{Title: "Write a file", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, s.writeFile)
}

// ---- start_session / end_session ----

func (s *Server) startSession(ctx context.Context, req *mcp.CallToolRequest, in startSessionIn) (*mcp.CallToolResult, any, error) {
	src := source(req)
	id := strings.TrimSpace(in.RequestID)
	code := strings.TrimSpace(in.TOTPCode)
	switch {
	case id == "" && code != "":
		return s.startWithCode(in.Reason, code, src), nil, nil
	case id == "":
		return s.newRequest(in.Reason, src), nil, nil
	case code != "":
		if res := s.approveWithCode(id, code, src); res != nil {
			return res, nil, nil
		}
	}
	return s.claim(ctx, id, src), nil, nil
}

// checkCode verifies a TOTP code under the global lockout. It returns nil
// if the code is valid, otherwise a result to send back. label names what
// the code was for, for the audit log.
func (s *Server) checkCode(code, src, label string) *mcp.CallToolResult {
	if s.opts.TOTP == nil || !s.opts.TOTP.Enrolled() {
		return toolError("Authenticator codes are not set up in Sesame. Call start_session without totp_code to ask the user to approve instead.")
	}
	if ok, retry := s.totpLockout.Check("totp"); !ok {
		return toolError("Too many wrong codes. Code entry is locked for %s. Call start_session without totp_code to ask the user to approve another way.", roundUp(retry))
	}
	valid, err := s.opts.TOTP.Verify(code)
	if err != nil {
		s.opts.Logger.Error("totp verification", "err", err)
		return toolError("Could not check the code (internal error). Call start_session without totp_code to ask the user to approve another way.")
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
	return toolError("Wrong, expired or already-used code.")
}

// startWithCode opens a session immediately from an authenticator code given
// up front. No approval request is created and no notification is sent.
func (s *Server) startWithCode(reason, code, src string) *mcp.CallToolResult {
	if res := s.checkCode(code, src, "start_session"); res != nil {
		if res.IsError && strings.HasPrefix(textOf(res), "Wrong") {
			return toolError("Wrong, expired or already-used code. Codes are valid for about 30 to 60 seconds and work only once. Do not retry automatically: ask the user for the code currently shown in their authenticator app, or call start_session without totp_code to ask them to approve another way.")
		}
		return res
	}
	res, err := s.opts.Gate.StartDirect(reason, src, gate.MethodTOTP)
	if err != nil {
		return toolError("%s.", capitalize(err.Error()))
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: res.Request.ID, Source: src,
		Summary: fmt.Sprintf("Session %s approved with an authenticator code given up front: %s", res.Request.Code, orDash(res.Request.Reason)),
	})
	return s.sessionStarted(res, src)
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

func (s *Server) newRequest(reason, src string) *mcp.CallToolResult {
	ap := s.approvers()
	ways := s.approvalWays(ap)
	if len(ways) == 0 {
		return toolError("Sesame on the user's computer has no way to approve sessions yet. Ask the user to finish setting up Sesame (menu-bar icon → Open Sesame…). Do not retry automatically.")
	}
	if !s.startLimit.Allow("") {
		return toolError("Too many session requests recently. Ask the user to approve or deny the ones already waiting, or try again later. Do not retry automatically.")
	}
	r, err := s.opts.Gate.CreateRequest(reason, src)
	if err != nil {
		return toolError("%s. Do not retry automatically.", capitalize(err.Error()))
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionRequested, Outcome: audit.OutcomeOK, RequestID: r.ID, Source: src,
		Summary: fmt.Sprintf("Session requested (%s): %s", r.Code, orDash(r.Reason)),
		Detail:  map[string]any{"code": r.Code, "reason": r.Reason},
	})
	link := ""
	if ap.Passkeys > 0 && s.opts.RequestURL != nil {
		link = s.opts.RequestURL(r.ID)
	}
	var b strings.Builder
	b.WriteString("Approval needed.\n\n")
	if link != "" {
		fmt.Fprintf(&b, "Approval link: %s\n", link)
	}
	fmt.Fprintf(&b, "Verification code: %s\nrequest_id: %s\n\n", r.Code, r.ID)
	if link != "" {
		fmt.Fprintf(&b, "In your reply, give the user the approval link and the code %s, and say they can approve %s. ", r.Code, joinOr(ways))
	} else {
		fmt.Fprintf(&b, "In your reply, tell the user the code %s and ask them to approve %s. ", r.Code, joinOr(ways))
	}
	fmt.Fprintf(&b, "Then call start_session with request_id%s: it waits up to %s for their decision.\nThe request expires in %s.",
		totpHint(s), humanDuration(s.approvalWait()), humanDuration(time.Until(r.ExpiresAt).Round(time.Minute)))
	return text("%s", b.String())
}

func (s *Server) approvers() Approvers {
	if s.opts.Approvers != nil {
		return s.opts.Approvers()
	}
	return Approvers{Passkeys: 1}
}

// approvalWays lists, for Claude to relay, how the user can approve.
func (s *Server) approvalWays(ap Approvers) []string {
	var ways []string
	if ap.Passkeys > 0 {
		ways = append(ways, "by opening the link (on their phone or computer) and confirming with their passkey")
	}
	if ap.TouchID {
		ways = append(ways, "with Touch ID on their computer, where Sesame shows the request")
	}
	if s.opts.TOTP != nil && s.opts.TOTP.Enrolled() {
		ways = append(ways, "by telling you the 6-digit code from their authenticator app")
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
		return toolError("%s", capitalize(gate.ErrUnknownRequest.Error()))
	}
	if r.State != gate.StatePending {
		return nil // already approved (another method won), denied or expired: claim reports it
	}
	if res := s.checkCode(code, src, "request "+r.Code); res != nil {
		if !strings.HasPrefix(textOf(res), "Wrong") {
			return res
		}
		r, _ = s.opts.Gate.RecordCodeFailure(id)
		if r.State == gate.StateDenied {
			return toolError("Wrong code. Request %s was cancelled after %d wrong codes. Call start_session to make a new request when the user is ready.", r.Code, s.opts.Gate.Config().MaxCodeAttempts)
		}
		return toolError("Wrong, expired or already-used code. Ask the user for the code currently shown in their authenticator app, then call start_session with request_id and totp_code again.")
	}
	if _, err := s.opts.Gate.Approve(id, gate.MethodTOTP); err != nil {
		return nil // another method approved it in the meantime; claim reports it
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: id, Source: src,
		Summary: fmt.Sprintf("Request %s approved with an authenticator code", r.Code),
	})
	return nil
}

func (s *Server) claim(ctx context.Context, id, src string) *mcp.CallToolResult {
	if r, ok := s.opts.Gate.Request(id); ok && r.State == gate.StatePending && s.approvalWait() > 0 {
		wctx, cancel := context.WithTimeout(ctx, s.approvalWait())
		s.opts.Gate.Wait(wctx, id)
		cancel()
	}
	res, err := s.opts.Gate.Claim(id)
	switch {
	case err != nil:
		return toolError("%s.", capitalize(err.Error()))
	case res.Token == "":
		return text(`Request %s is still waiting for the user's approval.

Do not retry automatically. Ask the user to approve it (the link and code are in your earlier message) and to tell you when they have, or to give you a 6-digit code. Then call start_session with request_id again.`, res.Request.Code)
	}
	return s.sessionStarted(res, src)
}

func (s *Server) sessionStarted(res gate.ClaimResult, src string) *mcp.CallToolResult {
	cfg := s.opts.Gate.Config()
	sess := res.Session
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionStarted, Outcome: audit.OutcomeOK, RequestID: res.Request.ID, SessionID: sess.ID, Source: src,
		Summary: fmt.Sprintf("Session %s started (approved %s)", sess.RequestCode, sess.ApprovedVia.Describe()),
		Detail:  map[string]any{"code": sess.RequestCode, "reason": sess.Reason, "approved_via": string(sess.ApprovedVia)},
	})
	return text(`Session started (approved %s).

session_token: %s

Pass session_token to every other Sesame tool. The session ends after %s without use, %s after it started at the latest (%s), or when the user revokes it. Call end_session when you are done.`,
		sess.ApprovedVia.Describe(), res.Token, humanDuration(cfg.IdleTimeout), humanDuration(cfg.MaxLifetime), sess.EndsAt.UTC().Format("2006-01-02 15:04 UTC"))
}

func (s *Server) endSession(ctx context.Context, req *mcp.CallToolRequest, in endSessionIn) (*mcp.CallToolResult, any, error) {
	sess, err := s.opts.Gate.EndByToken(in.SessionToken)
	if err != nil {
		var ended *gate.SessionEndedError
		if errors.As(err, &ended) {
			return text("The session had already ended (%s).", ended.Reason), nil, nil
		}
		return toolError("%s", capitalize(err.Error())), nil, nil
	}
	s.opts.Audit.Record(audit.Entry{
		Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: sess.ID, Source: source(req),
		Summary: "Session ended by Claude (end_session)",
	})
	return text("Session ended."), nil, nil
}

// ---- run_command / read_file / write_file ----

func (s *Server) runCommand(ctx context.Context, req *mcp.CallToolRequest, in runCommandIn) (*mcp.CallToolResult, any, error) {
	sess, deny := s.authorize(req, "run_command", in.SessionToken)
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
		out += fmt.Sprintf("\nNote: Sesame is reached through Cloudflare, which ends any request at %d s, so commands here stop after %d s. Start longer work in the background with its output redirected to a file (nohup … > out.log 2>&1 &), then check the file.\n",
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
	sess, deny := s.authorize(req, "read_file", in.SessionToken)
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
	sess, deny := s.authorize(req, "write_file", in.SessionToken)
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
