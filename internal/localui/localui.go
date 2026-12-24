// Package localui serves Pintu's own page on 127.0.0.1 only: first-run
// setup, then the dashboard (requests, sessions, activity) and settings.
// It is where the owner, sitting at the computer, puts Pintu online, adds
// it to Claude, adds passkeys and an authenticator app, and manages
// sessions.
//
// Access: a random port, a one-time launch link (opened by the tray) that
// sets an HttpOnly SameSite=Strict cookie, a Host-header check against DNS
// rebinding, and cross-origin protection on every POST. Sensitive actions
// additionally ask for Touch ID where available.
package localui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/parsadotsh/pintu/internal/screen"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parsadotsh/pintu/internal/audit"
	"github.com/parsadotsh/pintu/internal/chats"
	"github.com/parsadotsh/pintu/internal/gate"
	"github.com/parsadotsh/pintu/internal/icon"
	"github.com/parsadotsh/pintu/internal/localauth"
	"github.com/parsadotsh/pintu/internal/netx"
	"github.com/parsadotsh/pintu/internal/oauth"
	"github.com/parsadotsh/pintu/internal/permissions"
	"github.com/parsadotsh/pintu/internal/qrcode"
	"github.com/parsadotsh/pintu/internal/router"
	"github.com/parsadotsh/pintu/internal/totp"
	"github.com/parsadotsh/pintu/internal/update"
	"github.com/parsadotsh/pintu/internal/webapp"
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

// Deps are the parts of Pintu the setup page operates on.
type Deps struct {
	Gate      *gate.Gate
	Audit     *audit.Log
	App       *webapp.App
	TOTP      *totp.Authenticator
	Connector Connector
	Network   func() netx.Status
	// Owner asks the OS to confirm the owner is present (Touch ID). It
	// returns localauth.ErrUnavailable where that's not possible.
	Owner func(ctx context.Context, reason string) error
	// ApproveLocal asks for Touch ID and approves the request (a session
	// request or a connection request); the prompt is dismissed if another
	// method decides first. Deny refuses either kind.
	ApproveLocal func(ctx context.Context, id string, idle time.Duration) (Result, error)
	Deny         func(id string) (Result, error)
	// OAuth lists connection requests and connected apps.
	OAuth *oauth.Server
	// ConnectorLastSeen is when Claude last reached the MCP endpoint.
	ConnectorLastSeen func() time.Time
	// TouchID reports whether Touch ID can be used, and why not.
	TouchID func() (bool, string)
	// SetUpLocal, if set, sets that up where the system needs it (Linux).
	SetUpLocal func(context.Context) error
	// Apps lists the connected apps that can be unlocked.
	Apps func() []gate.App
	// Chats keeps the chats that have used Pintu (for grouping activity).
	Chats *chats.Registry
	// SetupDone reports whether first-run setup has been completed.
	SetupDone func() bool
	// Reset wipes Pintu (Tailscale sign-in, data folder, keychain items)
	// and starts it again from first run. It returns once the response may
	// be sent; the restart happens shortly after.
	Reset        func() error
	Logger       *slog.Logger
	Version      string
	Mode         string
	DataDir      string
	ApprovalPage string // "public" or "tailnet"
	// Folders asks macOS for access to the protected folders (nil: not
	// macOS); OpenSettings opens a System Settings page.
	Folders      *permissions.Manager
	OpenSettings func(url string) error
	// SetIdlePresets saves the two "lock after idle" choices.
	SetIdlePresets func([2]time.Duration) error
	OnChanged      func() // e.g. to refresh the tray
	// Router runs the owner's MCP servers; ToolsListedAt is when Claude
	// last fetched the tool list.
	Router        *router.Router
	ToolsListedAt func() time.Time
	// Updates finds and installs new versions of Pintu.
	Updates *update.Manager
	// NetworkControl changes how Pintu goes online; nil where it can't.
	NetworkControl *NetworkControl
}

// Desktop is what the page can ask of the desktop app around it (the Wails
// window). It is nil when the page is served over loopback (--headless).
type Desktop struct {
	OpenURL   func(url string) error // in the default browser
	Copy      func(text string) error
	ShowMain  func(view string) // the main window (from the tray panel), optionally on a view
	HidePanel func()            // the tray panel
	PanelSize func(height int)  // fit the tray panel to its content
	Quit      func()
	// Autostart: whether Pintu opens at login.
	Autostart    func() (bool, error)
	SetAutostart func(bool) error
	// Pulse: whether the menu-bar pill pulses while unlocked (macOS).
	Pulse    func() bool
	SetPulse func(bool) error
	OS       string // "darwin", "windows", "linux"
}

// Server is the setup page.
type Server struct {
	d       Deps
	desktop *Desktop // nil over loopback
	ln      net.Listener
	port    string
	cookie  string // session secret held in the browser's cookie

	mu     sync.Mutex
	launch map[[32]byte]time.Time

	static      http.Handler
	assets      http.Handler
	crossOrigin *http.CrossOriginProtection
}

const cookieName = "sg_setup"

func newServer(d Deps) *Server {
	sub, _ := fs.Sub(staticFS, "static")
	return &Server{
		d: d, cookie: randomString(32),
		launch:      map[[32]byte]time.Time{},
		static:      http.FileServerFS(sub),
		assets:      http.FileServerFS(webapp.Assets()),
		crossOrigin: http.NewCrossOriginProtection(),
	}
}

// Start listens on a random loopback port, for --headless and for systems
// without a desktop. The page is opened with LaunchURL.
func Start(d Deps) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := newServer(d)
	s.ln = ln
	_, s.port, _ = net.SplitHostPort(ln.Addr().String())
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	return s, nil
}

// Embedded returns the page as a handler for the desktop app's own window
// (the Wails asset server). It has no network listener: only Pintu's own
// windows can reach it, so the launch link and cookie aren't needed.
func Embedded(d Deps, desktop *Desktop) http.Handler {
	s := newServer(d)
	s.desktop = desktop
	return http.HandlerFunc(s.serve)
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

// ServeHTTP serves the loopback page.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// DNS rebinding: only accept requests addressed to the loopback name.
	if r.Host != "127.0.0.1:"+s.port && r.Host != "localhost:"+s.port {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if tok, ok := strings.CutPrefix(r.URL.Path, "/launch/"); ok {
		s.handleLaunch(w, r, tok)
		return
	}
	c, err := r.Cookie(cookieName)
	if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.cookie)) != 1 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintln(w, "Open this page from the Pintu icon in the menu bar (Open Pintu…).")
		return
	}
	s.serve(w, r)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")

	if strings.HasPrefix(r.URL.Path, "/api/") {
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		s.crossOrigin.Handler(http.HandlerFunc(s.api)).ServeHTTP(rec, r)
		if rec.status >= 400 && rec.status != http.StatusConflict && s.d.Logger != nil {
			s.d.Logger.Info("page request failed", "path", r.URL.Path, "status", rec.status,
				"origin", r.Header.Get("Origin"), "fetch_site", r.Header.Get("Sec-Fetch-Site"), "host", r.Host)
		}
		return
	}
	switch p := r.URL.Path; {
	case p == "/", p == "/setup.js", p == "/setup.css", p == "/panel.js":
		s.static.ServeHTTP(w, r)
	case p == "/panel":
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/panel.html"
		serveIndexless(w, r2, s.static)
	case p == "/assets/icon-192.png":
		w.Header().Set("Content-Type", "image/png")
		w.Write(icon.AppPNG(192))
	case strings.HasPrefix(p, "/assets/") && !strings.HasSuffix(p, "/"):
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(p, "/assets")
		s.assets.ServeHTTP(w, r2)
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
		http.Error(w, "This link has expired. Open Pintu again from its icon in the menu bar.", http.StatusForbidden)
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
		writeError(w, http.StatusForbidden, unavailable)
	case errors.Is(err, localauth.ErrCancelled), errors.Is(err, context.Canceled):
		writeError(w, http.StatusForbidden, "Cancelled.")
	default:
		writeError(w, http.StatusForbidden, "That didn't confirm it's you.")
	}
	return false
}

const unavailable = "Pintu can't confirm it's you on this computer, so requests can't be approved here. Approve on your phone or with an authenticator code instead."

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
	case route == "history" && r.Method == http.MethodGet:
		since := time.Now().Add(-24 * time.Hour)
		list, err := s.history(since)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		chatList, err := s.chatSummaries(since)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{"sessions": list, "chats": chatList})
	case route == "audit" && r.Method == http.MethodGet && r.URL.Query().Get("chat") != "":
		items, err := s.chatActivity(r.URL.Query().Get("chat"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{"items": items})
	case route == "audit" && r.Method == http.MethodGet && r.URL.Query().Get("session") != "":
		items, err := s.sessionActivity(r.URL.Query().Get("session"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{"items": items})
	case route == "audit" && r.Method == http.MethodGet:
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		items, err := s.d.Audit.Page(before, 50)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{"items": items})

	case route == "phone/link" && post:
		// The first passkey is part of first-run setup and needs no extra
		// confirmation; adding another one (which could approve sessions
		// too) asks for Touch ID.
		if s.d.App.HasPasskeys() && !s.owner(w, r, "add a passkey to Pintu", false) {
			return
		}
		link, exp, err := s.d.App.MintEnrollment()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, map[string]any{"link": link, "qr": qrcode.DataURL(link), "expires_at": exp})

	case route == "phone/home-link" && post:
		// Pintu on a phone that already has a passkey (synced from this
		// computer, say): the link opens the phone page after that passkey,
		// for the Home Screen. It adds no passkey, so no Touch ID here.
		link, exp, err := s.d.App.MintHomeLink()
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, map[string]any{"link": link, "qr": qrcode.DataURL(link), "expires_at": exp})

	case strings.HasPrefix(route, "passkeys/") && strings.HasSuffix(route, "/delete") && post:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "passkeys/"), "/delete")
		if !s.owner(w, r, "remove a passkey from Pintu", false) {
			return
		}
		if err := s.d.App.DeletePasskey(id); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Pintu", Summary: "Passkey removed"})
		writeJSON(w, map[string]bool{"ok": true})

	case route == "totp/begin" && post:
		if !s.owner(w, r, "set up an authenticator app for Pintu", false) {
			return
		}
		secret := s.d.TOTP.BeginEnrollment()
		uri := totp.URI(secret, "Pintu", hostLabel(s.d.Network().Origin))
		writeJSON(w, map[string]any{"qr": qrcode.DataURL(uri), "secret": groupSecret(totp.EncodeSecret(secret)), "uri": uri})

	case route == "totp/confirm" && post:
		var body struct {
			Code string `json:"code"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if err := s.d.TOTP.ConfirmEnrollment(body.Code); err != nil {
			writeError(w, http.StatusBadRequest, capitalize(err.Error())+".")
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Pintu", Summary: "Authenticator app set up"})
		writeJSON(w, map[string]bool{"ok": true})

	case route == "totp/remove" && post:
		if !s.owner(w, r, "remove the authenticator app from Pintu", false) {
			return
		}
		if err := s.d.TOTP.Remove(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Pintu", Summary: "Authenticator app removed"})
		writeJSON(w, map[string]bool{"ok": true})

	case route == "connector/key" && post:
		if !s.owner(w, r, "show the connector key", false) {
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
		if body.Mode != s.d.Connector.Mode() && !s.owner(w, r, "let MCP clients "+label, false) {
			return
		}
		if err := s.d.Connector.SetMode(body.Mode); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Pintu",
			Summary: "Connector authentication: " + label})
		writeJSON(w, map[string]bool{"ok": true})

	case strings.HasPrefix(route, "connections/") && strings.HasSuffix(route, "/revoke") && post:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "connections/"), "/revoke")
		clientName := "App"
		for _, g := range s.d.OAuth.Grants() {
			if g.ID == id && g.Client != "" {
				clientName = g.Client
				break
			}
		}
		if err := s.d.OAuth.RevokeGrant(id); err != nil {
			writeError(w, http.StatusNotFound, "That connection has already ended.")
			return
		}
		// A disconnected app can't make calls any more; it isn't unlocked
		// either.
		s.d.Gate.Lock(id)
		s.d.Audit.Record(audit.Entry{Event: audit.EventConnection, Outcome: audit.OutcomeOK, Source: "Pintu",
			Summary: clientName + " disconnected in Pintu"})
		writeJSON(w, map[string]bool{"ok": true})

	case route == "connector/rotate" && post:
		if !s.owner(w, r, "replace the connector URL and key", false) {
			return
		}
		if err := s.d.Connector.Rotate(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.d.Gate.RevokeAll()
		c := s.d.OAuth.RevokeAll()
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Pintu",
			Summary: fmt.Sprintf("Connector URL and key replaced; Pintu locked, %d connection(s) signed out", c)})
		s.changed()
		writeJSON(w, map[string]bool{"ok": true})

	case strings.HasPrefix(route, "requests/") && post:
		id, action, _ := strings.Cut(strings.TrimPrefix(route, "requests/"), "/")
		s.apiRequest(w, r, id, action)

	case route == "reset" && post:
		if !s.owner(w, r, "erase Pintu and start over", false) {
			return
		}
		if err := s.d.Reset(); err != nil {
			writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, map[string]bool{"ok": true})

	case strings.HasPrefix(route, "update/") && post && s.d.Updates != nil:
		s.apiUpdate(w, r, strings.TrimPrefix(route, "update/"))

	case strings.HasPrefix(route, "network/"):
		s.apiNetwork(w, r, strings.TrimPrefix(route, "network/"))

	case route == "tools" || strings.HasPrefix(route, "tools/"):
		s.apiTools(w, r, strings.TrimPrefix(strings.TrimPrefix(route, "tools"), "/"))

	case strings.HasPrefix(route, "desktop/") && post:
		s.apiDesktop(w, r, strings.TrimPrefix(route, "desktop/"))

	case route == "unlock" && post:
		s.apiUnlock(w, r)

	case route == "folders/ask" && post:
		var body struct {
			IDs []string `json:"ids"`
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
		if s.d.Folders == nil {
			http.NotFound(w, r)
			return
		}
		s.d.Folders.Ask(body.IDs...)
		writeJSON(w, s.d.Folders.State())

	case route == "local/setup" && post:
		// Linux: what unlocking with the password needs. The desktop asks
		// for an administrator's.
		if s.d.SetUpLocal == nil {
			http.NotFound(w, r)
			return
		}
		if err := s.d.SetUpLocal(r.Context()); errors.Is(err, localauth.ErrCancelled) {
			writeError(w, http.StatusForbidden, "Nothing was changed: it needs an administrator's password.")
			return
		} else if err != nil {
			writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
			return
		}
		s.changed()
		writeJSON(w, map[string]bool{"ok": true})

	case route == "permissions/screen" && post:
		// Screen Recording: macOS's request (the first time), then its page
		// in System Settings, where it's turned on.
		if runtime.GOOS == "linux" {
			// The desktop asks, and remembers.
			if err := screen.Ask(); errors.Is(err, screen.ErrNotAllowed) {
				writeError(w, http.StatusForbidden, "Your desktop didn't allow screenshots. Click Allow to be asked again.")
			} else if err != nil {
				writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
			} else {
				writeJSON(w, map[string]bool{"ok": true})
			}
			return
		}
		if s.d.Folders == nil || s.d.OpenSettings == nil {
			http.NotFound(w, r)
			return
		}
		// The first time, macOS's own prompt offers to open Settings;
		// after that, Pintu opens it.
		if s.d.Folders.State().Screen == permissions.NotAsked {
			s.d.Folders.AskScreen()
		} else if err := s.d.OpenSettings(permissions.ScreenRecordingURL); err != nil {
			writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, s.d.Folders.State())

	case route == "folders/settings" && post:
		// System Settings, on the page that fixes it: Files and Folders, or
		// Full Disk Access.
		var body struct {
			Page string `json:"page"`
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
		u := permissions.FilesAndFoldersURL
		switch body.Page {
		case "full_disk":
			u = permissions.FullDiskAccessURL
		case "screen":
			u = permissions.ScreenRecordingURL
		}
		if u == "" || s.d.OpenSettings == nil {
			http.NotFound(w, r)
			return
		}
		if err := s.d.OpenSettings(u); err != nil {
			writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, map[string]bool{"ok": true})

	case route == "settings/idle" && post:
		var body struct {
			Minutes []int `json:"minutes"`
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
		max := int(gate.MaxIdle / time.Minute)
		if len(body.Minutes) != 2 || body.Minutes[0] < 1 || body.Minutes[1] < 1 || body.Minutes[0] > max || body.Minutes[1] > max {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("Enter a number between 1 and %d minutes.", max))
			return
		}
		p := [2]time.Duration{time.Duration(body.Minutes[0]) * time.Minute, time.Duration(body.Minutes[1]) * time.Minute}
		if err := s.d.SetIdlePresets(p); err != nil {
			writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
			return
		}
		s.changed()
		writeJSON(w, map[string]bool{"ok": true})

	case route == "sessions/revoke-all" && post:
		n := s.d.Gate.RevokeAll()
		s.d.Audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, Source: "Pintu",
			Summary: "Locked for all apps in Pintu"})
		s.changed()
		writeJSON(w, map[string]int{"revoked": n})

	case strings.HasPrefix(route, "sessions/") && strings.HasSuffix(route, "/revoke") && post:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "sessions/"), "/revoke")
		var name string
		for _, x := range s.d.Gate.Sessions() {
			if x.ID == id {
				name = x.App.Name
			}
		}
		if err := s.d.Gate.Revoke(id); err != nil {
			writeError(w, http.StatusNotFound, "It's already locked.")
			return
		}
		s.d.Audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: id, Source: "Pintu",
			Summary: "Locked for " + name + " in Pintu"})
		s.changed()
		writeJSON(w, map[string]bool{"ok": true})

	default:
		http.NotFound(w, r)
	}
}

// apiDesktop is what the page asks of the desktop app around it.
func (s *Server) apiDesktop(w http.ResponseWriter, r *http.Request, action string) {
	d := s.desktop
	if d == nil {
		http.NotFound(w, r)
		return
	}
	var body struct {
		URL    string `json:"url"`
		Text   string `json:"text"`
		On     bool   `json:"on"`
		Height int    `json:"height"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	var err error
	switch action {
	case "open":
		if s.d.Logger != nil {
			s.d.Logger.Info("opening a link in the browser", "url", body.URL)
		}
		// Links the page shows: Tailscale's pages, the passkey page.
		u, perr := url.Parse(body.URL)
		if perr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			writeError(w, http.StatusBadRequest, "That link can't be opened.")
			return
		}
		err = d.OpenURL(u.String())
	case "copy":
		err = d.Copy(body.Text)
	case "show":
		// A view to open on: "settings", "dashboard", "sess:<id>", "req:<id>".
		if body.Text != "" && !viewName.MatchString(body.Text) {
			writeError(w, http.StatusBadRequest, "Unknown view.")
			return
		}
		d.ShowMain(body.Text)
	case "hide-panel":
		d.HidePanel()
	case "panel-size":
		d.PanelSize(body.Height)
	case "quit":
		d.Quit()
	case "autostart":
		err = d.SetAutostart(body.On)
	case "pulse":
		if d.SetPulse == nil {
			http.NotFound(w, r)
			return
		}
		err = d.SetPulse(body.On)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// apiRequest approves (Touch ID) or denies a session request or a
// connection request.
func (s *Server) apiRequest(w http.ResponseWriter, r *http.Request, id, action string) {
	var got Result
	var err error
	switch action {
	case "approve":
		var body struct {
			Idle int `json:"idle_seconds"` // how long it stays unlocked without use (0: the default)
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
		got, err = s.d.ApproveLocal(r.Context(), id, time.Duration(max(body.Idle, 0))*time.Second)
	case "deny":
		got, err = s.d.Deny(id)
	case "replace": // a connection request: whether it replaces the client's existing connections
		var body struct {
			Replace bool `json:"replace"`
		}
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
		a, rerr := s.d.OAuth.SetReplace(id, body.Replace)
		got, err = Result{Code: a.Code, Outcome: a.Outcome()}, rerr
		if errors.Is(rerr, oauth.ErrNotPending) {
			err = ErrDecided
		}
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
		writeError(w, http.StatusForbidden, unavailable)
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
	touch, detail := s.d.TouchID()
	var desk any
	if s.desktop != nil {
		on, err := s.desktop.Autostart()
		desk = map[string]any{"os": s.desktop.OS, "autostart": on && err == nil, "pulse": s.desktop.Pulse != nil && s.desktop.Pulse()}
	}
	writeJSON(w, map[string]any{
		"desktop":       desk,
		"os":            runtime.GOOS,
		"version":       s.d.Version,
		"mode":          s.d.Mode,
		"data_dir":      s.d.DataDir,
		"network":       s.d.Network(),
		"setup_done":    s.d.SetupDone(),
		"approval_url":  s.d.App.URL(),
		"request_base":  s.d.App.RequestURL(""),
		"approval_page": s.d.ApprovalPage,
		"fix": map[string]string{
			"dns_url": netx.AdminDNSURL, "policy_url": netx.AdminPolicyURL, "machines_url": netx.AdminMachinesURL,
		},
		"connector": map[string]any{
			"url":       s.d.Connector.URL(),
			"mode":      s.d.Connector.Mode(),
			"last_seen": nonZero(s.d.ConnectorLastSeen()),
		},
		"connections":      s.d.OAuth.Grants(),
		"connect_requests": s.d.OAuth.Pending(),
		"passkeys":         passkeys,
		"totp":             map[string]any{"enrolled": s.d.TOTP.Enrolled(), "enrolled_at": s.d.TOTP.EnrolledAt()},
		"touch_id":         map[string]any{"available": touch, "detail": detail, "can_set_up": !touch && s.d.SetUpLocal != nil && localauth.CanSetUp()},
		"pending":          s.d.Gate.Pending(),
		"activity_seq":     s.activitySeq(),
		"tool_servers":     s.toolServers(),
		"sessions":         s.d.Gate.Sessions(),
		"apps":             s.apps(),
		"folders":          s.folderState(),
		"screenshots":      s.screenshots(),
		"update":           s.updateState(),
		"limits": func() map[string]any {
			cfg := s.d.Gate.Config()
			return map[string]any{
				"idle_seconds": int64(cfg.IdlePresets[0].Seconds()), "max_seconds": int64(cfg.MaxLifetime.Seconds()),
				"presets":          []int64{int64(cfg.IdlePresets[0].Seconds()), int64(cfg.IdlePresets[1].Seconds())},
				"max_idle_minutes": int(gate.MaxIdle / time.Minute),
			}
		}(),
	})
}

// screenshots is whether the desktop lets Pintu take them (Linux): "yes",
// "no" or "ask"; elsewhere, "".
func (s *Server) screenshots() string {
	if runtime.GOOS != "linux" || s.desktop == nil {
		return ""
	}
	if a := screen.Answer(); a != "" {
		return a
	}
	return "ask"
}

// folderState is the protected folders' access (macOS), or nothing.
func (s *Server) folderState() any {
	if s.d.Folders == nil {
		return nil
	}
	return s.d.Folders.State()
}

// ---- updates ----

func (s *Server) updateState() any {
	if s.d.Updates == nil {
		return nil
	}
	return s.d.Updates.State()
}

func (s *Server) apiUpdate(w http.ResponseWriter, r *http.Request, action string) {
	u := s.d.Updates
	var err error
	switch action {
	case "check":
		// How it went is in the state.
		if cerr := u.Check(r.Context()); cerr != nil && u.State().Error == "" {
			err = cerr
		}
	case "install":
		err = u.Install()
	case "seen":
		u.Seen()
	case "auto":
		var body struct {
			On bool `json:"on"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body) != nil {
			writeError(w, http.StatusBadRequest, "Bad request.")
			return
		}
		err = u.SetAuto(body.On)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, capitalize(strings.TrimSuffix(err.Error(), "."))+".")
		return
	}
	writeJSON(w, u.State())
}

// ---- unlocking ----

// App is a connected app and its unlock, if it has one.
type App struct {
	gate.App
	Unlocked *gate.Session `json:"unlocked"`
}

// apps lists the connected apps (one per OAuth connection; one for the
// connector itself when it doesn't sign in), and any app still unlocked.
func (s *Server) apps() []App {
	var out []App
	seen := map[string]bool{}
	add := func(a gate.App) {
		if seen[a.ID] {
			return
		}
		seen[a.ID] = true
		x := App{App: a}
		if sess, ok := s.d.Gate.Unlocked(a.ID); ok {
			x.Unlocked = &sess
		}
		out = append(out, x)
	}
	if s.d.Apps != nil {
		for _, a := range s.d.Apps() {
			add(a)
		}
	}
	for _, x := range s.d.Gate.Sessions() {
		add(x.App)
	}
	return out
}

// apiUnlock unlocks an app from this window or the menu-bar panel, with
// Touch ID.
func (s *Server) apiUnlock(w http.ResponseWriter, r *http.Request) {
	var body struct {
		App  string `json:"app"`
		Idle int    `json:"idle_seconds"`
		From string `json:"from"` // "tray" or "app"
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Bad request.")
		return
	}
	var app gate.App
	for _, a := range s.apps() {
		if a.ID == body.App {
			app = a.App
		}
	}
	if app.ID == "" {
		writeError(w, http.StatusNotFound, "That app isn't connected any more.")
		return
	}
	if !s.owner(w, r, "unlock this computer for "+app.Name, true) {
		return
	}
	reason := "Unlocked in Pintu"
	if body.From == "tray" {
		reason = "Unlocked from the menu bar"
		if runtime.GOOS != "darwin" {
			reason = "Unlocked from the system tray"
		}
	}
	sess, err := s.d.Gate.Unlock(app, reason, gate.MethodLocal, time.Duration(max(body.Idle, 0))*time.Second)
	if err != nil {
		writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
		return
	}
	s.d.Audit.Record(audit.Entry{Event: audit.EventSessionStarted, Outcome: audit.OutcomeOK, SessionID: sess.ID, Source: "this computer",
		Summary: fmt.Sprintf("Unlocked for %s with %s (%s)", app.Name, localauth.Name, strings.ToLower(reason[:1])+reason[1:]),
		Detail:  map[string]any{"reason": reason, "approved_via": string(gate.MethodLocal), "app": app.Name}})
	s.changed()
	writeJSON(w, sess)
}

// ---- helpers ----

var viewName = regexp.MustCompile(`^(settings|dashboard|(sess|req|chat):[A-Za-z0-9_-]{1,64})$`)

// activitySeq is the newest activity entry's number, so the page knows
// when to reload activity and history.
func (s *Server) activitySeq() int64 {
	items, err := s.d.Audit.Page(0, 1)
	if err != nil || len(items) == 0 {
		return 0
	}
	return items[0].Seq
}

func nonZero(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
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

// serveIndexless serves one file through h without http.FileServer's
// redirect of "/x.html" to "/x".
func serveIndexless(w http.ResponseWriter, r *http.Request, h http.Handler) {
	b, err := fs.ReadFile(staticFS, "static"+r.URL.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(b)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
