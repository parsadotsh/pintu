package webapp

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/parsadotsh/session-gate/internal/clientip"
	"github.com/parsadotsh/session-gate/internal/qrcode"
)

// Pintu on your phone. The phone page (/app/<secret>/) is made for the Home
// Screen, but its address is a secret that never goes in a chat. To get it
// onto a phone, Claude (the phone_link tool) and Pintu's window hand out a
// short-lived link instead, /h/<token>:
//
//   - It lasts 15 minutes, so an old or shared chat holds a dead link.
//   - It shows the page only after a passkey (action sign_in, bound to the
//     link), so a link that leaks is no use without one.
//   - It can be opened more than once while it lasts: a link tapped in the
//     Claude app opens in that app's browser first, then again in Safari,
//     the only place a page can be added to the Home Screen.
//   - It never adds a passkey. Enrolment links come only from Pintu's
//     window: a connected app that could make one could register its own
//     passkey, and unlock whenever it liked.
//
// After approving a request with a passkey on the request page, the owner
// can go straight on to the phone page (a handoff: single use, made only
// after that approval), so the Home Screen offer needs no second passkey.

const (
	// HomePrefix + <token> is the short-lived link to the phone page.
	HomePrefix = "/h/"

	homeLinkTTL  = 15 * time.Minute
	maxHomeLinks = 32
	handoffTTL   = 10 * time.Minute
	maxHandoffs  = 32
)

var homeTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

type handoff struct {
	request string
	expires time.Time
}

const homeLinkGone = "This link has expired. Ask Claude for a new one, or open Pintu on your computer: Settings → Ways to unlock → Pintu on your phone."

// MintHomeLink makes a link that opens the phone page on a device with a
// passkey, for 15 minutes.
func (a *App) MintHomeLink() (link string, expires time.Time, err error) {
	tok := randomString(16)
	now := a.opts.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.origin == "" {
		return "", time.Time{}, errors.New("the phone page is not reachable yet (waiting for the network)")
	}
	for h, exp := range a.homeLinks {
		if !now.Before(exp) {
			delete(a.homeLinks, h)
		}
	}
	for len(a.homeLinks) >= maxHomeLinks {
		var oldest [32]byte
		var first time.Time
		for h, exp := range a.homeLinks {
			if first.IsZero() || exp.Before(first) {
				oldest, first = h, exp
			}
		}
		delete(a.homeLinks, oldest)
	}
	expires = now.Add(homeLinkTTL)
	a.homeLinks[sha256.Sum256([]byte(tok))] = expires
	return a.origin + HomePrefix + tok, expires, nil
}

// homeLink reports whether a link's token is live, and until when.
func (a *App) homeLink(tok string) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.homeLinks[sha256.Sum256([]byte(tok))]
	return exp, ok && a.opts.Now().Before(exp)
}

// homeTarget binds a passkey ceremony to one link.
func homeTarget(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return "home:" + hex.EncodeToString(h[:])
}

// mintHandoff lets the browser that just approved a request with a passkey
// open the phone page once, without a second passkey.
func (a *App) mintHandoff(requestID string) string {
	tok := randomString(24)
	now := a.opts.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for h, x := range a.handoffs {
		if !now.Before(x.expires) {
			delete(a.handoffs, h)
		}
	}
	for len(a.handoffs) >= maxHandoffs {
		var oldest [32]byte
		var first time.Time
		for h, x := range a.handoffs {
			if first.IsZero() || x.expires.Before(first) {
				oldest, first = h, x.expires
			}
		}
		delete(a.handoffs, oldest)
	}
	a.handoffs[sha256.Sum256([]byte(tok))] = handoff{request: requestID, expires: now.Add(handoffTTL)}
	return tok
}

// takeHandoff uses up a handoff made for requestID.
func (a *App) takeHandoff(tok, requestID string) bool {
	h := sha256.Sum256([]byte(tok))
	a.mu.Lock()
	defer a.mu.Unlock()
	x, ok := a.handoffs[h]
	delete(a.handoffs, h)
	return ok && tok != "" && x.request == requestID && a.opts.Now().Before(x.expires)
}

// HomeScreens counts the devices signed in to the phone page from their
// Home Screen (opened as an installed web app).
func (a *App) HomeScreens() int {
	now := a.opts.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, t := range a.ui {
		if t.Home && now.Before(t.Idle) && now.Before(t.Hard) {
			n++
		}
	}
	return n
}

// serveHome serves /h/<token>: a page that opens the phone page after a
// passkey (on a computer, it shows the link as a QR code for a phone).
func (a *App) serveHome(w http.ResponseWriter, r *http.Request, rest string) {
	tok, action, _ := strings.Cut(rest, "/")
	if !homeTokenRe.MatchString(tok) {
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
		// An expired link still gets the page, which says so in words.
		w.Header().Set("Cache-Control", "no-cache")
		serveFile(w, r, a.static, "home.html")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	exp, live := a.homeLink(tok)
	if action == "info" && r.Method == http.MethodGet {
		if !live {
			writeError(w, http.StatusNotFound, homeLinkGone)
			return
		}
		a.mu.Lock()
		link := a.origin + HomePrefix + tok
		a.mu.Unlock()
		writeJSON(w, map[string]any{"expires_at": exp, "computer": a.opts.ComputerName, "passkeys": a.HasPasskeys(),
			"tailnet_only": a.opts.TailnetOnly, "qr": qrcode.DataURL(link)})
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	a.crossOrigin.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyLen)
		src := clientip.String(clientip.FromRequest(r))
		if !live {
			writeError(w, http.StatusNotFound, homeLinkGone)
			return
		}
		switch action {
		case "passkey/begin":
			opts, cid, err := a.BeginAssertion(actionSignIn, homeTarget(tok))
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, capitalize(err.Error())+".")
				return
			}
			writeJSON(w, map[string]any{"ceremony": cid, "options": opts})
		case "passkey/finish":
			_, target, err := a.FinishAssertion(r, r.URL.Query().Get("ceremony"), src, actionSignIn)
			switch {
			case errors.Is(err, ErrPasskeyRejected):
				writeError(w, http.StatusForbidden, "The passkey could not be verified.")
				return
			case err != nil || target != homeTarget(tok):
				writeError(w, http.StatusBadRequest, "This attempt timed out. Please try again.")
				return
			}
			writeJSON(w, map[string]any{"url": a.URL(), "ui_token": a.issueUIToken()})
		default:
			http.NotFound(w, r)
		}
	})).ServeHTTP(w, r)
}
