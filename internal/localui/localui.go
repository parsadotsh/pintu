// Package localui serves the setup page on 127.0.0.1 only. It is where the
// owner, sitting at the computer, connects phones, sets up an authenticator
// app, copies the connector URL and key, and manages sessions.
//
// Access: a random port, a one-time launch link (opened by the tray) that
// sets an HttpOnly SameSite=Strict cookie, a Host-header check against DNS
// rebinding, and cross-origin protection on every POST. Sensitive actions
// additionally ask for Touch ID where available.
package localui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/icon"
	"github.com/parsadotsh/session-gate/internal/localauth"
	"github.com/parsadotsh/session-gate/internal/netx"
	"github.com/parsadotsh/session-gate/internal/oauth"
	"github.com/parsadotsh/session-gate/internal/push"
	"github.com/parsadotsh/session-gate/internal/totp"
	"github.com/parsadotsh/session-gate/internal/webapp"
)

//go:embed static
var staticFS embed.FS

// Connector manages the Claude.ai connector credentials.
type Connector interface {
	URL() string // full MCP URL, "" until the network is up
	Key() string
	Mode() string // "oauth", "key" or "url"
	SetMode(string) error
	Rotate() error
}

// Result describes a request after an approve or deny attempt.
type Result struct {
	Code    string `json:"code"`
	Outcome string `json:"outcome"` // e.g. "already approved with a passkey"
}

// ErrDecided means the request was already approved, denied or expired
// (another method may have won).
var ErrDecided = errors.New("the request was already decided")

// Deps are the parts of Session Gate the setup page operates on.
type Deps struct {
	Gate      *gate.Gate
	Audit     *audit.Log
	App       *webapp.App
	Push      *push.Sender
	TOTP      *totp.Authenticator
	Connector Connector
	Network   func() netx.Status
	// Owner asks the OS to confirm the owner is present (Touch ID). It
	// returns localauth.ErrUnavailable where that's not possible.
	Owner func(ctx context.Context, reason string) error
	// ApproveLocal asks for Touch ID and approves the request (a session
	// request or a connection request); the prompt is dismissed if another
	// method decides first. Deny refuses either kind.
	ApproveLocal func(ctx context.Context, id string) (Result, error)
	Deny         func(id string) (Result, error)
	// OAuth lists connection requests and connected apps.
	OAuth *oauth.Server
	// ConnectorLastSeen is when Claude last reached the MCP endpoint.
	ConnectorLastSeen func() time.Time
	Logger            *slog.Logger
	Version           string
	Mode              string
	DataDir           string
	ApprovalPage      string // "public" or "tailnet"
	Sessions          SessionLimits
	OnChanged         func() // e.g. to refresh the tray
}

// SessionLimits are shown on the page.
type SessionLimits struct {
	Idle, Max time.Duration
}

// Server is the setup page.
type Server struct {
	d      Deps
	ln     net.Listener
	port   string
	cookie string // session secret held in the browser's cookie

	mu     sync.Mutex
	launch map[[32]byte]time.Time

	static      http.Handler
	shared      http.Handler
	crossOrigin *http.CrossOriginProtection
}

const cookieName = "sg_setup"

// Start listens on a random loopback port.
func Start(d Deps) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	sub, _ := fs.Sub(staticFS, "static")
	s := &Server{
		d: d, ln: ln, port: port, cookie: randomString(32),
		launch:      map[[32]byte]time.Time{},
		static:      http.FileServerFS(sub),
		shared:      http.FileServerFS(webapp.Static()),
		crossOrigin: http.NewCrossOriginProtection(),
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	return s, nil
}

// LaunchURL returns a one-time link that opens the setup page.
func (s *Server) LaunchURL() string {
	tok := randomString(24)
	now := time.Now()
	s.mu.Lock()
	for h, exp := range s.launch {
		if now.After(exp) {
			delete(s.launch, h)
		}
	}
	s.launch[sha256.Sum256([]byte(tok))] = now.Add(2 * time.Minute)
	s.mu.Unlock()
	return "http://127.0.0.1:" + s.port + "/launch/" + tok
}

// Close stops the server.
func (s *Server) Close() error { return s.ln.Close() }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// DNS rebinding: only accept requests addressed to the loopback name.
	if r.Host != "127.0.0.1:"+s.port && r.Host != "localhost:"+s.port {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")

	if tok, ok := strings.CutPrefix(r.URL.Path, "/launch/"); ok {
		s.handleLaunch(w, r, tok)
		return
	}
	c, err := r.Cookie(cookieName)
	if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.cookie)) != 1 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintln(w, "This page can only be opened from Session Gate's menu-bar icon (Open setup page…).")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		s.crossOrigin.Handler(http.HandlerFunc(s.api)).ServeHTTP(w, r)
		return
	}
	switch r.URL.Path {
	case "/", "/setup.js", "/setup.css":
		s.static.ServeHTTP(w, r)
	case "/app.css":
		s.shared.ServeHTTP(w, r)
	case "/icon.png":
		w.Header().Set("Content-Type", "image/png")
		w.Write(icon.AppPNG(128))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleLaunch(w http.ResponseWriter, r *http.Request, tok string) {
	h := sha256.Sum256([]byte(tok))
	s.mu.Lock()
	exp, ok := s.launch[h]
	delete(s.launch, h)
	s.mu.Unlock()
	if !ok || time.Now().After(exp) {
		http.Error(w, "This link has expired. Use Open setup page… in Session Gate's menu-bar icon.", http.StatusForbidden)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: s.cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---- API ----

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// owner asks for Touch ID. strict: refuse where it is unavailable (used for
// approving sessions); otherwise the loopback page's own access control is
// enough.
func (s *Server) owner(w http.ResponseWriter, r *http.Request, reason string, strict bool) bool {
	err := s.d.Owner(r.Context(), reason)
	switch {
	case err == nil:
		return true
	case errors.Is(err, localauth.ErrUnavailable) && !strict:
		return true
	case errors.Is(err, localauth.ErrUnavailable):
		writeError(w, http.StatusForbidden, "Touch ID isn't available on this computer, so requests can't be approved here. Approve on your phone or with an authenticator code instead.")
	case errors.Is(err, localauth.ErrCancelled), errors.Is(err, context.Canceled):
		writeError(w, http.StatusForbidden, "Cancelled.")
	default:
		writeError(w, http.StatusForbidden, "Touch ID didn't confirm it's you.")
	}
	return false
}

func (s *Server) changed() {
	if s.d.OnChanged != nil {
		s.d.OnChanged()
	}
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	route := strings.TrimPrefix(r.URL.Path, "/api/")
	post := r.Method == http.MethodPost
	switch {
	case route == "state" && r.Method == http.MethodGet:
		s.apiState(w)
	case route == "audit" && r.Method == http.MethodGet:
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		items, err := s.d.Audit.Page(before, 50)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{"items": items})

	case route == "phone/link" && post:
		if !s.owner(w, r, "show a QR code that connects a phone to Session Gate", false) {
			return
		}
		link, exp, err := s.d.App.MintEnrollment()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, map[string]any{"link": link, "qr": qrDataURL(link), "expires_at": exp})

	case strings.HasPrefix(route, "passkeys/") && strings.HasSuffix(route, "/delete") && post:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "passkeys/"), "/delete")
		if !s.owner(w, r, "remove a passkey from Session Gate", false) {
			return
		}
		if err := s.d.App.DeletePasskey(id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "setup page", Summary: "Passkey removed"})
		writeJSON(w, map[string]bool{"ok": true})

	case strings.HasPrefix(route, "push/") && strings.HasSuffix(route, "/delete") && post:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "push/"), "/delete")
		if err := s.d.Push.Remove(id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"ok": true})

	case route == "push/test" && post:
		res, err := s.d.Push.Send(r.Context(), push.Message{Type: "test", Title: "Session Gate",
			Body: "Notifications work. You'll be asked here when Claude requests a session."}, time.Minute)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, res)

	case route == "totp/begin" && post:
		if !s.owner(w, r, "set up an authenticator app for Session Gate", false) {
			return
		}
		secret := s.d.TOTP.BeginEnrollment()
		uri := totp.URI(secret, "Session Gate", hostLabel(s.d.Network().Origin))
		writeJSON(w, map[string]any{"qr": qrDataURL(uri), "secret": groupSecret(totp.EncodeSecret(secret)), "uri": uri})

	case route == "totp/confirm" && post:
		var body struct {
			Code string `json:"code"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if err := s.d.TOTP.ConfirmEnrollment(body.Code); err != nil {
			writeError(w, http.StatusBadRequest, capitalize(err.Error())+".")
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "setup page", Summary: "Authenticator app set up"})
		writeJSON(w, map[string]bool{"ok": true})

	case route == "totp/remove" && post:
		if !s.owner(w, r, "remove the authenticator app from Session Gate", false) {
			return
		}
		if err := s.d.TOTP.Remove(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "setup page", Summary: "Authenticator app removed"})
		writeJSON(w, map[string]bool{"ok": true})

	case route == "connector/key" && post:
		if !s.owner(w, r, "show the Claude connector key", false) {
			return
		}
		writeJSON(w, map[string]string{"key": s.d.Connector.Key()})

	case route == "connector/mode" && post:
		var body struct {
			Mode string `json:"mode"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		label := map[string]string{"oauth": "sign in with OAuth", "key": "use a static key header", "url": "connect with the URL alone"}[body.Mode]
		if label == "" {
			writeError(w, http.StatusBadRequest, "Unknown connector mode.")
			return
		}
		if body.Mode != s.d.Connector.Mode() && !s.owner(w, r, "let Claude "+label, false) {
			return
		}
		if err := s.d.Connector.SetMode(body.Mode); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "setup page",
			Summary: "Connector authentication: " + label})
		writeJSON(w, map[string]bool{"ok": true})

	case strings.HasPrefix(route, "connections/") && strings.HasSuffix(route, "/revoke") && post:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "connections/"), "/revoke")
		if err := s.d.OAuth.RevokeGrant(id); err != nil {
			writeError(w, http.StatusNotFound, "That connection has already ended.")
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeOK, Source: "setup page",
			Summary: "Claude disconnected from the setup page"})
		writeJSON(w, map[string]bool{"ok": true})

	case route == "connector/rotate" && post:
		if !s.owner(w, r, "replace the Claude connector URL and key", false) {
			return
		}
		if err := s.d.Connector.Rotate(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		n := s.d.Gate.RevokeAll()
		c := s.d.OAuth.RevokeAll()
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "setup page",
			Summary: fmt.Sprintf("Connector URL and key replaced; %d session(s) ended, %d connection(s) revoked", n, c)})
		s.changed()
		writeJSON(w, map[string]bool{"ok": true})

	case strings.HasPrefix(route, "requests/") && post:
		id, action, _ := strings.Cut(strings.TrimPrefix(route, "requests/"), "/")
		s.apiRequest(w, r, id, action)

	case route == "sessions/revoke-all" && post:
		n := s.d.Gate.RevokeAll()
		s.d.Audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, Source: "setup page",
			Summary: fmt.Sprintf("All sessions revoked from the setup page (%d ended)", n)})
		s.changed()
		writeJSON(w, map[string]int{"revoked": n})

	case strings.HasPrefix(route, "sessions/") && strings.HasSuffix(route, "/revoke") && post:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "sessions/"), "/revoke")
		if err := s.d.Gate.Revoke(id); err != nil {
			writeError(w, http.StatusNotFound, "That session has already ended.")
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: id, Source: "setup page",
			Summary: "Session revoked from the setup page"})
		s.changed()
		writeJSON(w, map[string]bool{"ok": true})

	default:
		http.NotFound(w, r)
	}
}

// apiRequest approves (Touch ID) or denies a session request or a
// connection request.
func (s *Server) apiRequest(w http.ResponseWriter, r *http.Request, id, action string) {
	var got Result
	var err error
	switch action {
	case "approve":
		got, err = s.d.ApproveLocal(r.Context(), id)
	case "deny":
		got, err = s.d.Deny(id)
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case err == nil:
		s.changed()
		writeJSON(w, got)
	case errors.Is(err, ErrDecided):
		writeError(w, http.StatusConflict, "Request "+got.Code+" was "+got.Outcome+".")
	case errors.Is(err, localauth.ErrUnavailable):
		writeError(w, http.StatusForbidden, "Touch ID isn't available on this computer, so requests can't be approved here. Approve on your phone or with an authenticator code instead.")
	case errors.Is(err, localauth.ErrCancelled), errors.Is(err, context.Canceled):
		writeError(w, http.StatusForbidden, "Cancelled.")
	default:
		writeError(w, http.StatusNotFound, capitalize(err.Error())+".")
	}
}

func (s *Server) apiState(w http.ResponseWriter) {
	passkeys, err := s.d.App.Passkeys()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	subs, err := s.d.Push.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	devices := make([]map[string]any, 0, len(subs))
	for _, sub := range subs {
		devices = append(devices, map[string]any{"id": sub.ID(), "device": sub.Device, "created_at": sub.CreatedAt})
	}
	touch, detail := localauth.Available()
	writeJSON(w, map[string]any{
		"version":       s.d.Version,
		"mode":          s.d.Mode,
		"data_dir":      s.d.DataDir,
		"network":       s.d.Network(),
		"approval_url":  s.d.App.URL(),
		"approval_page": s.d.ApprovalPage,
		"connector": map[string]any{
			"url":       s.d.Connector.URL(),
			"mode":      s.d.Connector.Mode(),
			"last_seen": nonZero(s.d.ConnectorLastSeen()),
		},
		"connections":      s.d.OAuth.Grants(),
		"connect_requests": s.d.OAuth.Pending(),
		"passkeys":         passkeys,
		"push_devices":     devices,
		"totp":             map[string]any{"enrolled": s.d.TOTP.Enrolled(), "enrolled_at": s.d.TOTP.EnrolledAt()},
		"touch_id":         map[string]any{"available": touch, "detail": detail},
		"pending":          s.d.Gate.Pending(),
		"sessions":         s.d.Gate.Sessions(),
		"limits": map[string]string{
			"idle": s.d.Sessions.Idle.String(), "max": s.d.Sessions.Max.String(),
		},
	})
}

// ---- helpers ----

func nonZero(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// qrDataURL renders text as a QR code PNG data URL.
func qrDataURL(text string) string {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	const scale, quiet = 6, 4
	n := (code.Size + 2*quiet) * scale
	img := image.NewGray(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			c := color.Gray{0xff}
			if code.Black(x/scale-quiet, y/scale-quiet) {
				c = color.Gray{0}
			}
			img.SetGray(x, y, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
}

func groupSecret(s string) string {
	var b strings.Builder
	for i, c := range s {
		if i > 0 && i%4 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(c)
	}
	return b.String()
}

func hostLabel(origin string) string {
	host := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	if host == "" {
		return "this computer"
	}
	return host
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func randomString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
