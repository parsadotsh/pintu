package webapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/clientip"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/qrcode"
)

// The page for one approval request lives at /r/<request id>: the link
// Claude shows in the chat. Knowing the id (128 random bits) lets you see
// and deny the request, as before; approving needs a passkey. The page is
// scoped to that one request: it never reveals the app's secret path, and
// never signs in to the phone page, except right after a passkey approval
// when the owner asks to (a handoff, to add it to the Home Screen; home.go).

var requestIDRe = regexp.MustCompile(`^req_[a-z2-7]{26}$`)

func (a *App) serveRequest(w http.ResponseWriter, r *http.Request, rest string) {
	id, action, _ := strings.Cut(rest, "/")
	if !requestIDRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	setSecurityHeaders(w.Header())
	if !a.ipLimit.Allow(clientip.String(clientip.FromRequest(r))) {
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusTooManyRequests, "Too many requests. Wait a moment and try again.")
		return
	}
	if action == "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		// Unknown and expired requests still get the page, which then says
		// so in words rather than with a bare 404.
		if req, ok := a.opts.Gate.Request(id); ok {
			a.logTiming("unlock request page opened", req)
		}
		w.Header().Set("Cache-Control", "no-cache")
		serveFile(w, r, a.static, "request.html")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if action == "info" && r.Method == http.MethodGet {
		a.requestInfo(w, id)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	a.crossOrigin.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyLen)
		src := clientip.String(clientip.FromRequest(r))
		switch action {
		case "passkey/begin":
			req, ok := a.opts.Gate.Request(id)
			if !ok {
				writeError(w, http.StatusNotFound, "This request no longer exists. It may have expired.")
				return
			}
			if req.State != gate.StatePending {
				writeError(w, http.StatusConflict, "Request "+req.Code+" was "+req.Outcome()+".")
				return
			}
			opts, cid, err := a.BeginAssertion(actionApprove, id)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, capitalize(err.Error())+".")
				return
			}
			a.logTiming("unlock request: passkey started", req)
			writeJSON(w, map[string]any{"ceremony": cid, "options": opts})
		case "passkey/finish":
			_, target, err := a.FinishAssertion(r, r.URL.Query().Get("ceremony"), src, actionApprove)
			switch {
			case errors.Is(err, ErrPasskeyRejected):
				writeError(w, http.StatusForbidden, "The passkey could not be verified.")
				return
			case err != nil || target != id:
				writeError(w, http.StatusBadRequest, "This attempt timed out. Please try again.")
				return
			}
			req, err := a.opts.Gate.Approve(id, gate.MethodPasskey, idleParam(r))
			if err != nil {
				writeError(w, http.StatusConflict, "Request "+req.Code+" was "+req.Outcome()+".")
				return
			}
			a.logTiming("unlock request approved with a passkey", req)
			a.opts.Audit.Record(audit.Entry{Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: req.ID, Source: src,
				Summary: fmt.Sprintf("Request %s approved with a passkey", req.Code)})
			view := a.requestView(req)
			// No phone runs Pintu from its Home Screen yet: the page may
			// offer it, and go on to the phone page without a second
			// passkey (home.go).
			if a.HomeScreens() == 0 {
				view["handoff"] = a.mintHandoff(id)
			}
			writeJSON(w, view)
		case "home":
			// "Show me how" after approving: the phone page, signed in.
			var body struct {
				Handoff string `json:"handoff"`
			}
			if readJSON(r, &body) != nil || !a.takeHandoff(body.Handoff, id) {
				writeError(w, http.StatusForbidden, "That took too long. Ask Claude for a link to Pintu on your phone.")
				return
			}
			writeJSON(w, map[string]any{"url": a.URL(), "ui_token": a.issueUIToken()})
		case "deny":
			a.apiDeny(w, r, id, src)
		case "timing":
			// What the page measured on the phone (milliseconds), so a slow
			// unlock shows whether the time went to loading, the network or
			// the passkey itself. Numbers only; logged, nothing else.
			var t struct {
				Load, Begin, Passkey, Finish int64
			}
			if json.NewDecoder(r.Body).Decode(&t) != nil {
				writeError(w, http.StatusBadRequest, "Bad request.")
				return
			}
			if req, ok := a.opts.Gate.Request(id); ok && a.opts.Logger != nil {
				ms := func(v int64) string { return (time.Duration(min(max(v, 0), 3600_000)) * time.Millisecond).String() }
				a.opts.Logger.Info("unlock request: phone timings", "code", req.Code,
					"page_load", ms(t.Load), "begin_round_trip", ms(t.Begin), "passkey_on_phone", ms(t.Passkey), "finish_round_trip", ms(t.Finish))
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})).ServeHTTP(w, r)
}

func (a *App) requestInfo(w http.ResponseWriter, id string) {
	req, ok := a.opts.Gate.Request(id)
	if !ok {
		writeError(w, http.StatusNotFound, "This request no longer exists. It may have expired.")
		return
	}
	writeJSON(w, a.requestView(req))
}

// requestView is what the request page shows.
func (a *App) requestView(req gate.Request) map[string]any {
	link := a.RequestURL(req.ID)
	cfg := a.opts.Gate.Config()
	return map[string]any{
		"id": req.ID, "code": req.Code, "reason": req.Reason, "state": req.State, "computer": a.opts.ComputerName, "os": runtime.GOOS, "client": clientName(req.App),
		"approved_via": req.ApprovedVia, "created_at": req.CreatedAt, "expires_at": req.ExpiresAt,
		"passkeys": a.HasPasskeys(), "touch_id": a.opts.TouchID(),
		"tool_servers": a.toolServers(),
		"idle_seconds": int64(cfg.IdlePresets[0].Seconds()),
		"max_seconds":  int64(cfg.MaxLifetime.Seconds()),
		"presets":      presets(cfg),
		// For "approve on your phone": the same link as a QR code.
		"link": link, "qr": qrcode.DataURL(link),
	}
}

func (a *App) toolServers() []string {
	if a.opts.ToolServers == nil {
		return []string{}
	}
	if n := a.opts.ToolServers(); n != nil {
		return n
	}
	return []string{}
}

// clientName is the app's name for the page ("Claude" if unknown).
func clientName(a gate.App) string {
	if a.Name == "" {
		return "Claude"
	}
	return a.Name
}

// logTiming logs a step of an unlock request with the time since Claude
// asked, so a slow unlock shows where the time went (the owner, the
// passkey, or Claude coming back for it).
func (a *App) logTiming(what string, req gate.Request) {
	if a.opts.Logger != nil {
		a.opts.Logger.Info(what, "code", req.Code, "since_asked", time.Since(req.CreatedAt).Round(100*time.Millisecond).String())
	}
}
