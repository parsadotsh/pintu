// Package webapp serves the approval page: a small web app the owner uses
// (usually on their phone) to approve sessions with a passkey, revoke
// sessions and read the activity log.
//
// The page is deliberately thin. Every decision is made here, in Go.
package webapp

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/chats"
	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/gate"
	"github.com/parsadotsh/session-gate/internal/icon"
	"github.com/parsadotsh/session-gate/internal/ratelimit"
	"github.com/parsadotsh/session-gate/internal/store"
)

//go:embed static
var staticFS embed.FS

// URL layout.
const (
	// PathPrefix is where the app lives: PathPrefix + <secret> + "/".
	PathPrefix = "/app/"
	// RequestPrefix + <request id> is the page for one approval request:
	// the link Claude shows in the chat. It never reveals the app's path.
	RequestPrefix = "/r/"
	// AssetPrefix serves the shared styles, fonts, icons and scripts. They
	// are public: they hold nothing secret.
	AssetPrefix = "/assets/"
)

// Options configures the app.
type Options struct {
	Gate   *gate.Gate
	Audit  *audit.Log
	DB     *store.DB
	Logger *slog.Logger
	// PathSecret is the random path segment after /app/.
	PathSecret string
	// TailnetOnly refuses requests that arrive over Tailscale Funnel, so the
	// page is reachable only from devices on the owner's tailnet.
	TailnetOnly bool
	// TouchID reports whether requests can be approved on the computer.
	TouchID func() bool
	// ComputerName is shown on the request page ("Let Claude use …?").
	ComputerName string
	// ToolServers names the owner's MCP servers a session would also cover.
	ToolServers func() []string
	// Apps lists the connected apps that can be unlocked from the phone.
	Apps func() []gate.App
	// Chats names the chats in the activity (optional).
	Chats *chats.Registry
	Now   func() time.Time
}

// App is the approval page. It implements http.Handler for paths under
// PathPrefix + PathSecret.
type App struct {
	opts Options
	cer  ceremonies

	mu     sync.Mutex
	origin string // e.g. https://host.tailnet.ts.net
	wa     *webauthn.WebAuthn
	ui     map[[32]byte]*uiToken
	enroll map[[32]byte]time.Time // enrolment token hash → expiry

	homeLinks map[[32]byte]time.Time // /h/ link token hash → expiry (home.go)
	handoffs  map[[32]byte]handoff   // request page → phone page, once (home.go)

	ipLimit     *ratelimit.Limiter
	authLockout *ratelimit.Lockout
	crossOrigin *http.CrossOriginProtection
	static      fs.FS
	appIcon180  []byte
	appIcon192  []byte
	appIcon512  []byte
	onEnrolled  func()
}

// uiToken is the phone page's sign-in on one device. It only lets the page
// show things and lock; unlocking always asks for the passkey again. So it
// lasts like any app's sign-in: 30 days without use, 90 at most, kept
// across restarts (hashed). Home: the page has run from the Home Screen on
// that device (then Claude's unlock message mentions it).
type uiToken struct {
	Idle  time.Time `json:"idle"`
	Hard  time.Time `json:"hard"`
	Home  bool      `json:"home,omitempty"`
	saved time.Time // when Idle was last persisted
}

const settingPhoneSessions = "phone_sessions"

const (
	uiIdle     = 30 * 24 * time.Hour
	uiMax      = 90 * 24 * time.Hour
	enrollTTL  = 15 * time.Minute
	maxBodyLen = 64 << 10
)

// New returns an App. Call SetOrigin before use.
func New(opts Options) *App {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.TouchID == nil {
		opts.TouchID = func() bool { return false }
	}
	sub, _ := fs.Sub(staticFS, "static")
	a := &App{
		opts:      opts,
		cer:       ceremonies{m: map[string]*ceremony{}},
		ui:        map[[32]byte]*uiToken{},
		enroll:    map[[32]byte]time.Time{},
		homeLinks: map[[32]byte]time.Time{},
		handoffs:  map[[32]byte]handoff{},
		ipLimit:   ratelimit.NewLimiter(10, 60, opts.Now),
		authLockout: ratelimit.NewLockout(ratelimit.LockoutPolicy{
			MaxFailures: 10, Window: 10 * time.Minute, BaseLock: 5 * time.Minute, MaxLock: 2 * time.Hour,
		}, opts.Now),
		crossOrigin: http.NewCrossOriginProtection(),
		static:      sub,
		appIcon180:  icon.AppPNG(180),
		appIcon192:  icon.AppPNG(192),
		appIcon512:  icon.AppPNG(512),
	}
	a.loadUITokens()
	return a
}

// OnEnrolled registers a callback for when a passkey is added.
func (a *App) OnEnrolled(f func()) { a.onEnrolled = f }

// SetOrigin sets the public origin (scheme://host[:port]) the page is served
// from. Passkeys are bound to its host name.
func (a *App) SetOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return fmt.Errorf("bad origin %q", origin)
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          u.Hostname(),
		RPDisplayName: "Pintu",
		RPOrigins:     []string{origin},
	})
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.origin, a.wa = origin, wa
	a.mu.Unlock()
	return nil
}

// RequestURL returns the link to the page for one approval request ("" until
// SetOrigin).
func (a *App) RequestURL(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.origin == "" {
		return ""
	}
	return a.origin + RequestPrefix + id
}

// URL returns the approval page URL ("" until SetOrigin).
func (a *App) URL() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.origin == "" {
		return ""
	}
	return a.origin + PathPrefix + a.opts.PathSecret + "/"
}

func (a *App) webAuthn() (*webauthn.WebAuthn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.wa == nil {
		return nil, errors.New("the approval page is not reachable yet (waiting for the network)")
	}
	return a.wa, nil
}

// MintEnrollment creates a single-use enrolment link for a new phone. The
// token is in the URL fragment, so it never appears in requests or logs.
func (a *App) MintEnrollment() (link string, expires time.Time, err error) {
	base := a.URL()
	if base == "" {
		return "", time.Time{}, errors.New("the approval page is not reachable yet (waiting for the network)")
	}
	tok := randomString(24)
	now := a.opts.Now()
	a.mu.Lock()
	for h, exp := range a.enroll {
		if now.After(exp) {
			delete(a.enroll, h)
		}
	}
	expires = now.Add(enrollTTL)
	a.enroll[sha256.Sum256([]byte(tok))] = expires
	a.mu.Unlock()
	return base + "#enroll=" + tok, expires, nil
}

func (a *App) consumeEnrollment(tok string) bool {
	h := sha256.Sum256([]byte(tok))
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.enroll[h]
	delete(a.enroll, h)
	return ok && a.opts.Now().Before(exp)
}

func (a *App) enrollmentValid(tok string) bool {
	h := sha256.Sum256([]byte(tok))
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.enroll[h]
	return ok && a.opts.Now().Before(exp)
}

func (a *App) issueUIToken() string {
	tok := randomString(32)
	now := a.opts.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for h, t := range a.ui {
		if now.After(t.Idle) || now.After(t.Hard) {
			delete(a.ui, h)
		}
	}
	a.ui[sha256.Sum256([]byte(tok))] = &uiToken{Idle: now.Add(uiIdle), Hard: now.Add(uiMax), saved: now}
	a.saveUITokensLocked()
	return tok
}

// loadUITokens restores the phone page's sign-ins after a restart.
func (a *App) loadUITokens() {
	if a.opts.DB == nil {
		return
	}
	var saved map[string]uiToken
	if a.opts.DB.Get(store.KindSetting, settingPhoneSessions, &saved) != nil {
		return
	}
	now := a.opts.Now()
	for k, t := range saved {
		var h [32]byte
		if b, err := hex.DecodeString(k); err == nil && len(b) == 32 && now.Before(t.Idle) && now.Before(t.Hard) {
			copy(h[:], b)
			t := t
			t.saved = now
			a.ui[h] = &t
		}
	}
}

func (a *App) saveUITokensLocked() {
	if a.opts.DB == nil {
		return
	}
	out := make(map[string]uiToken, len(a.ui))
	for h, t := range a.ui {
		out[hex.EncodeToString(h[:])] = *t
	}
	if err := a.opts.DB.Put(store.KindSetting, settingPhoneSessions, out); err != nil && a.opts.Logger != nil {
		a.opts.Logger.Warn("saving phone sign-ins", "err", err)
	}
}

// SignOutPhones ends every phone page sign-in (a passkey was removed: the
// device it was on shouldn't stay signed in).
func (a *App) SignOutPhones() {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.ui)
	a.saveUITokensLocked()
}

func (a *App) checkUIToken(r *http.Request) bool {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		return false
	}
	h := sha256.Sum256([]byte(tok))
	now := a.opts.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.ui[h]
	if !ok || now.After(t.Idle) || now.After(t.Hard) {
		delete(a.ui, h)
		return false
	}
	t.Idle = now.Add(uiIdle)
	// The page says when it runs from the Home Screen.
	home := !t.Home && r.Header.Get("X-Pintu-Home") == "1"
	t.Home = t.Home || home
	if home || now.Sub(t.saved) > time.Hour {
		t.saved = now
		a.saveUITokensLocked()
	}
	return true
}

func (a *App) dropUIToken(r *http.Request) {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	a.mu.Lock()
	delete(a.ui, sha256.Sum256([]byte(tok)))
	a.saveUITokensLocked()
	a.mu.Unlock()
}

// ---- HTTP ----

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, AssetPrefix) {
		// Also used by the consent page, which is public in every mode.
		a.serveAsset(w, r, strings.TrimPrefix(r.URL.Path, AssetPrefix))
		return
	}
	if a.opts.TailnetOnly && clientip.RouteOf(r) == clientip.RouteFunnel {
		http.NotFound(w, r) // reveal nothing to the internet
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, RequestPrefix); ok {
		a.serveRequest(w, r, rest)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, HomePrefix); ok {
		a.serveHome(w, r, rest)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, PathPrefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	secret, sub, _ := strings.Cut(rest, "/")
	if subtle.ConstantTimeCompare([]byte(secret), []byte(a.opts.PathSecret)) != 1 {
		http.NotFound(w, r)
		return
	}
	if !strings.HasPrefix(rest, secret+"/") {
		http.Redirect(w, r, PathPrefix+secret+"/", http.StatusFound)
		return
	}
	setSecurityHeaders(w.Header())
	if !a.ipLimit.Allow(clientip.String(clientip.FromRequest(r))) {
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusTooManyRequests, "Too many requests. Wait a moment and try again.")
		return
	}
	if strings.HasPrefix(sub, "api/") {
		w.Header().Set("Cache-Control", "no-store")
		a.crossOrigin.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.api(w, r, strings.TrimPrefix(sub, "api/"))
		})).ServeHTTP(w, r)
		return
	}
	a.serveStatic(w, r, sub)
}

func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; "+
		"connect-src 'self'; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	// The secret path must never leak to other sites via Referer.
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
}

func (a *App) serveStatic(w http.ResponseWriter, r *http.Request, sub string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	switch sub {
	case "", "index.html":
		sub = "index.html"
	case "manifest.webmanifest":
		w.Header().Set("Content-Type", "application/manifest+json")
	case "app.js":
	default:
		http.NotFound(w, r)
		return
	}
	serveFile(w, r, a.static, "app/"+sub)
}

// serveFile serves one embedded file without http.FileServer's redirects.
func serveFile(w http.ResponseWriter, r *http.Request, static fs.FS, name string) {
	b, err := fs.ReadFile(static, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if w.Header().Get("Content-Type") == "" {
		ct := mime.TypeByExtension(path.Ext(name))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
}

// serveAsset serves the shared, public files: styles, fonts, icons and
// scripts.
func (a *App) serveAsset(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	setSecurityHeaders(h)
	switch {
	case name == "icon-180.png":
		h.Set("Cache-Control", "no-cache")
		writePNG(w, a.appIcon180)
		return
	case name == "icon-192.png":
		h.Set("Cache-Control", "no-cache")
		writePNG(w, a.appIcon192)
		return
	case name == "icon-512.png":
		h.Set("Cache-Control", "no-cache")
		writePNG(w, a.appIcon512)
		return
	case strings.HasPrefix(name, "fonts/") && strings.HasSuffix(name, ".woff2"):
		h.Set("Cache-Control", "public, max-age=604800")
		h.Set("Content-Type", "font/woff2")
	case name == "app.css", name == "ui.js", name == "webauthn.js", name == "request.js", name == "home.js":
		h.Set("Cache-Control", "no-cache")
	default:
		http.NotFound(w, r)
		return
	}
	if strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	serveFile(w, r, a.static, "assets/"+name)
}

func writePNG(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "image/png")
	w.Write(b)
}

type apiError struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(apiError{msg})
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, maxBodyLen)).Decode(v)
}

func (a *App) api(w http.ResponseWriter, r *http.Request, route string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyLen)
	src := clientip.String(clientip.FromRequest(r))
	method := r.Method

	// Unauthenticated endpoints.
	switch {
	case route == "status" && method == http.MethodGet:
		a.apiStatus(w, r)
		return
	case route == "enroll/begin" && method == http.MethodPost:
		a.apiEnrollBegin(w, r, src)
		return
	case route == "enroll/finish" && method == http.MethodPost:
		a.apiEnrollFinish(w, r, src)
		return
	case route == "auth/begin" && method == http.MethodPost:
		a.apiAuthBegin(w, r, src)
		return
	case route == "auth/finish" && method == http.MethodPost:
		a.apiAuthFinish(w, r, src)
		return
	case strings.HasPrefix(route, "requests/"):
		// Knowing a request id (128 random bits, sent only to Claude and,
		// encrypted, to the owner's phones) is enough to view or deny it.
		// Approving always needs a passkey.
		id, action, _ := strings.Cut(strings.TrimPrefix(route, "requests/"), "/")
		switch {
		case action == "" && method == http.MethodGet:
			a.apiRequest(w, r, id)
		case action == "deny" && method == http.MethodPost:
			a.apiDeny(w, r, id, src)
		default:
			http.NotFound(w, r)
		}
		return
	}

	// Everything else needs an unlocked page.
	if !a.checkUIToken(r) {
		writeError(w, http.StatusUnauthorized, "Locked. Unlock with your passkey.")
		return
	}
	switch {
	case route == "overview" && method == http.MethodGet:
		a.apiOverview(w, r)
	case route == "audit" && method == http.MethodGet:
		a.apiAudit(w, r)
	case route == "sessions/revoke-all" && method == http.MethodPost:
		n := a.opts.Gate.RevokeAll()
		a.opts.Audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, Source: src,
			Summary: "Locked for all apps from the phone"})
		writeJSON(w, map[string]int{"revoked": n})
	case strings.HasPrefix(route, "sessions/") && strings.HasSuffix(route, "/revoke") && method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(route, "sessions/"), "/revoke")
		var name string
		for _, x := range a.opts.Gate.Sessions() {
			if x.ID == id {
				name = x.App.Name
			}
		}
		if err := a.opts.Gate.Revoke(id); err != nil {
			writeError(w, http.StatusNotFound, "It's already locked.")
			return
		}
		a.opts.Audit.Record(audit.Entry{Event: audit.EventSessionEnded, Outcome: audit.OutcomeOK, SessionID: id, Source: src,
			Summary: "Locked for " + name + " from the phone"})
		writeJSON(w, map[string]bool{"ok": true})
	case route == "lock" && method == http.MethodPost:
		a.dropUIToken(r)
		writeJSON(w, map[string]bool{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func (a *App) apiStatus(w http.ResponseWriter, r *http.Request) {
	keys, err := a.Passkeys()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not read the database.")
		return
	}
	writeJSON(w, map[string]any{"enrolled": len(keys) > 0})
}

func (a *App) apiEnrollBegin(w http.ResponseWriter, r *http.Request, src string) {
	if ok, retry := a.authLockout.Check("enroll"); !ok {
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many failed attempts. Try again in %d minutes.", int(retry.Minutes()+1)))
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := readJSON(r, &body); err != nil || !a.enrollmentValid(body.Token) {
		a.authLockout.Fail("enroll")
		writeError(w, http.StatusForbidden, "This setup link has expired or was already used. Make a new one in Pintu on your computer.")
		return
	}
	// The enrolment token is bound to the ceremony and consumed when it finishes.
	opts, cid, err := a.beginRegistration(deviceName(r.UserAgent()), body.Token)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ceremony": cid, "options": opts})
}

func (a *App) apiEnrollFinish(w http.ResponseWriter, r *http.Request, src string) {
	cer, ok := a.cer.take(r.URL.Query().Get("ceremony"), a.opts.Now())
	if !ok || !cer.register {
		writeError(w, http.StatusBadRequest, "This setup attempt timed out. Please try again.")
		return
	}
	if !a.consumeEnrollment(cer.target) {
		writeError(w, http.StatusForbidden, "This setup link has expired or was already used. Show a new QR code on your computer.")
		return
	}
	wa, err := a.webAuthn()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	o, err := a.loadOwner()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not read the database.")
		return
	}
	cred, err := wa.FinishRegistration(o, cer.data, r)
	if err != nil {
		a.authLockout.Fail("enroll")
		a.opts.Logger.Warn("passkey registration failed", "err", err)
		writeError(w, http.StatusBadRequest, "The passkey could not be verified. Please try again.")
		return
	}
	now := a.opts.Now()
	pk := Passkey{Credential: *cred, Device: cer.device, CreatedAt: now, LastUsedAt: now}
	if err := a.opts.DB.Put(store.KindPasskey, credID(*cred), pk); err != nil {
		writeError(w, http.StatusInternalServerError, "Could not save the passkey.")
		return
	}
	a.opts.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: src,
		Summary: "Passkey added (" + cer.device + ")"})
	if a.onEnrolled != nil {
		a.onEnrolled()
	}
	writeJSON(w, map[string]any{"ok": true, "ui_token": a.issueUIToken()})
}

func (a *App) apiAuthBegin(w http.ResponseWriter, r *http.Request, src string) {
	if ok, retry := a.authLockout.Check("assert"); !ok {
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Too many failed attempts. Try again in %d minutes.", int(retry.Minutes()+1)))
		return
	}
	var body struct {
		Action string `json:"action"`
		Target string `json:"target"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Bad request.")
		return
	}
	switch body.Action {
	case actionSignIn:
		body.Target = ""
	case actionUnlockApp:
		if _, ok := a.app(body.Target); !ok {
			writeError(w, http.StatusNotFound, "That app isn't connected any more.")
			return
		}
	case actionApprove:
		req, ok := a.opts.Gate.Request(body.Target)
		if !ok {
			writeError(w, http.StatusNotFound, "This request no longer exists. It may have expired.")
			return
		}
		if req.State != gate.StatePending {
			writeError(w, http.StatusConflict, "Request "+req.Code+" was "+req.Outcome()+".")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "Unknown action.")
		return
	}
	opts, cid, err := a.beginAssertion(body.Action, body.Target)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, capitalize(err.Error()))
		return
	}
	writeJSON(w, map[string]any{"ceremony": cid, "options": opts})
}

func (a *App) apiAuthFinish(w http.ResponseWriter, r *http.Request, src string) {
	action, target, err := a.FinishAssertion(r, r.URL.Query().Get("ceremony"), src, actionSignIn, actionApprove, actionUnlockApp)
	switch {
	case errors.Is(err, ErrCeremonyExpired):
		writeError(w, http.StatusBadRequest, "This attempt timed out. Please try again.")
		return
	case errors.Is(err, ErrPasskeyRejected):
		writeError(w, http.StatusForbidden, "The passkey could not be verified.")
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, capitalize(err.Error()))
		return
	}

	resp := map[string]any{"ok": true}
	if action == actionApprove {
		req, err := a.opts.Gate.Approve(target, gate.MethodPasskey, idleParam(r))
		if err != nil {
			// Another method (Touch ID, TOTP, another phone) got there first.
			writeError(w, http.StatusConflict, "Request "+req.Code+" was "+req.Outcome()+".")
			return
		}
		a.opts.Audit.Record(audit.Entry{Event: audit.EventSessionApproved, Outcome: audit.OutcomeOK, RequestID: req.ID, Source: src,
			Summary: fmt.Sprintf("Request %s approved with a passkey", req.Code)})
		resp["request"] = req
	}
	if action == actionUnlockApp {
		app, ok := a.app(target)
		if !ok {
			writeError(w, http.StatusNotFound, "That app isn't connected any more.")
			return
		}
		sess, err := a.opts.Gate.Unlock(app, "Unlocked from phone", gate.MethodPasskey, idleParam(r))
		if err != nil {
			writeError(w, http.StatusInternalServerError, capitalize(err.Error())+".")
			return
		}
		a.opts.Audit.Record(audit.Entry{Event: audit.EventSessionStarted, Outcome: audit.OutcomeOK, SessionID: sess.ID, Source: src,
			Summary: fmt.Sprintf("Unlocked for %s with a passkey (from the phone)", app.Name),
			Detail:  map[string]any{"reason": sess.Reason, "approved_via": string(gate.MethodPasskey), "app": app.Name}})
		resp["unlocked"] = sess
	}
	resp["ui_token"] = a.issueUIToken()
	writeJSON(w, resp)
}

// idleParam is the owner's choice of how long an unlock lasts without use
// (?idle=<seconds>); 0 means the default. The gate keeps it in range.
func idleParam(r *http.Request) time.Duration {
	n, _ := strconv.Atoi(r.URL.Query().Get("idle"))
	return time.Duration(max(n, 0)) * time.Second
}

// Errors from FinishAssertion.
var (
	ErrCeremonyExpired = errors.New("this passkey attempt timed out; please try again")
	ErrPasskeyRejected = errors.New("the passkey could not be verified")
)

// LockedError means passkey sign-in is temporarily locked after failures.
type LockedError struct{ RetryAfter time.Duration }

func (e *LockedError) Error() string {
	return fmt.Sprintf("too many failed passkey attempts; try again in %d minutes", int(e.RetryAfter.Minutes()+1))
}

// BeginAssertion starts a passkey ceremony bound to action and target, for
// other parts of Session Gate (OAuth consent). It returns the options for
// navigator.credentials.get and a ceremony id for FinishAssertion.
func (a *App) BeginAssertion(action, target string) (any, string, error) {
	if ok, retry := a.authLockout.Check("assert"); !ok {
		return nil, "", &LockedError{retry}
	}
	return a.beginAssertion(action, target)
}

// FinishAssertion verifies the assertion in r's body for ceremony id, which
// must have been begun for one of the allowed actions. It returns the action
// and target the ceremony was bound to. Failures count towards the passkey
// lockout and are audited.
func (a *App) FinishAssertion(r *http.Request, id, src string, allowed ...string) (action, target string, err error) {
	cer, ok := a.cer.take(id, a.opts.Now())
	if !ok || cer.register || !slices.Contains(allowed, cer.action) {
		return "", "", ErrCeremonyExpired
	}
	wa, err := a.webAuthn()
	if err != nil {
		return "", "", err
	}
	o, err := a.loadOwner()
	if err != nil {
		return "", "", errors.New("could not read the database")
	}
	cred, err := wa.FinishLogin(o, cer.data, r)
	if err == nil && cred.Authenticator.CloneWarning {
		err = errors.New("signature counter went backwards (possible cloned authenticator)")
	}
	if err != nil {
		if a.authLockout.Fail("assert") {
			a.opts.Audit.Record(audit.Entry{Event: audit.EventLockout, Outcome: audit.OutcomeDenied, Source: src,
				Summary: "Too many failed passkey attempts; passkey sign-in temporarily locked"})
		}
		a.opts.Audit.Record(audit.Entry{Event: audit.EventAuthFailed, Outcome: audit.OutcomeDenied, Source: src,
			Summary: "Passkey verification failed (" + cer.action + ")", Detail: map[string]any{"error": err.Error()}})
		return "", "", ErrPasskeyRejected
	}
	a.authLockout.Succeed("assert")
	a.touchPasskey(*cred)
	return cer.action, cer.target, nil
}

// HasPasskeys reports whether any passkey is registered.
func (a *App) HasPasskeys() bool {
	keys, err := a.Passkeys()
	return err == nil && len(keys) > 0
}

func (a *App) touchPasskey(cred webauthn.Credential) {
	id := credID(cred)
	var pk Passkey
	if err := a.opts.DB.Get(store.KindPasskey, id, &pk); err != nil {
		return
	}
	pk.Credential.Authenticator = cred.Authenticator
	pk.Credential.Flags = cred.Flags
	pk.LastUsedAt = a.opts.Now()
	if err := a.opts.DB.Put(store.KindPasskey, id, pk); err != nil {
		a.opts.Logger.Warn("updating passkey", "err", err)
	}
}

func (a *App) apiRequest(w http.ResponseWriter, r *http.Request, id string) {
	req, ok := a.opts.Gate.Request(id)
	if !ok {
		writeError(w, http.StatusNotFound, "This request no longer exists. It may have expired.")
		return
	}
	writeJSON(w, req)
}

func (a *App) apiDeny(w http.ResponseWriter, r *http.Request, id, src string) {
	req, err := a.opts.Gate.Deny(id)
	if errors.Is(err, gate.ErrUnknownRequest) {
		writeError(w, http.StatusNotFound, "This request no longer exists.")
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, "Request "+req.Code+" was "+req.Outcome()+".")
		return
	}
	a.opts.Audit.Record(audit.Entry{Event: audit.EventSessionDenied, Outcome: audit.OutcomeOK, RequestID: id, Source: src,
		Summary: fmt.Sprintf("Request %s denied from the approval page", req.Code)})
	writeJSON(w, req)
}

func (a *App) apiOverview(w http.ResponseWriter, r *http.Request) {
	type appView struct {
		gate.App
		Unlocked *gate.Session `json:"unlocked"`
	}
	var apps []appView
	if a.opts.Apps != nil {
		for _, x := range a.opts.Apps() {
			v := appView{App: x}
			if s, ok := a.opts.Gate.Unlocked(x.ID); ok {
				v.Unlocked = &s
			}
			apps = append(apps, v)
		}
	}
	cfg := a.opts.Gate.Config()
	writeJSON(w, map[string]any{
		"pending":  a.opts.Gate.Pending(),
		"sessions": a.opts.Gate.Sessions(),
		"apps":     apps,
		"limits": map[string]any{"idle_seconds": int64(cfg.IdlePresets[0].Seconds()), "max_seconds": int64(cfg.MaxLifetime.Seconds()),
			"presets": presets(cfg)},
		"computer": a.opts.ComputerName,
	})
}

// presets are the two "lock after idle" choices, in seconds; the first is
// the default.
func presets(cfg gate.Config) []int64 {
	return []int64{int64(cfg.IdlePresets[0].Seconds()), int64(cfg.IdlePresets[1].Seconds())}
}

// app finds a connected app by id.
func (a *App) app(id string) (gate.App, bool) {
	if a.opts.Apps == nil {
		return gate.App{}, false
	}
	for _, x := range a.opts.Apps() {
		if x.ID == id {
			return x, true
		}
	}
	return gate.App{}, false
}

func (a *App) apiAudit(w http.ResponseWriter, r *http.Request) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	items, err := a.opts.Audit.Page(before, 50)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not read the activity log.")
		return
	}
	// The chats' titles, for the rows that belong to one.
	titles := map[string]string{}
	if a.opts.Chats != nil {
		for _, it := range items {
			if id, _ := it.Detail["chat"].(string); id != "" {
				if c, ok := a.opts.Chats.Get(id); ok {
					titles[id] = c.Title
				}
			}
		}
	}
	writeJSON(w, map[string]any{"items": items, "chats": titles})
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Assets returns the shared static files (styles, fonts, scripts) for the
// local setup page, which serves them itself.
func Assets() fs.FS {
	sub, _ := fs.Sub(staticFS, "static/assets")
	return sub
}
