package localui

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/parsadotsh/session-gate/internal/audit"
	"github.com/parsadotsh/session-gate/internal/netx"
)

// NetworkControl changes how Sesame goes online (Tailscale Funnel, or the
// owner's own tunnel or proxy).
type NetworkControl struct {
	SetRoute     func(mode string) error
	SetProxyPort func(port int) error
	VerifyURL    func(ctx context.Context, url string) (netx.ProbeResult, error)
	CheckNow     func(ctx context.Context) (netx.ProbeResult, error)
	// Cloudflare Tunnel: whether cloudflared is installed, connecting with
	// a token, and the tunnel's log.
	Cloudflared   func() bool
	SetCloudflare func(token, host string) (fromCommand bool, err error)
	TunnelLog     func() []string
}

func (s *Server) apiNetwork(w http.ResponseWriter, r *http.Request, action string) {
	nc := s.d.NetworkControl
	if nc == nil || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Mode  string `json:"mode"`
		Port  int    `json:"port"`
		URL   string `json:"url"`
		Token string `json:"token"`
		Host  string `json:"host"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	record := func(summary string) {
		s.d.Audit.Record(audit.Entry{Event: audit.EventSetup, Outcome: audit.OutcomeOK, Source: "Sesame", Summary: summary})
	}
	switch action {
	case "route":
		// Once Sesame is set up, changing the route takes it offline for
		// Claude: confirm it's the owner.
		if s.d.SetupDone() && !s.owner(w, r, "change how Sesame goes online", false) {
			return
		}
		if err := nc.SetRoute(body.Mode); err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		record("Network route changed to " + body.Mode)
		s.changed()
		writeJSON(w, map[string]bool{"ok": true})
	case "port":
		if err := nc.SetProxyPort(body.Port); err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	case "verify":
		if s.d.SetupDone() && s.d.Network().Origin != "" && !s.owner(w, r, "change how Sesame goes online", false) {
			return
		}
		res, err := nc.VerifyURL(r.Context(), body.URL)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		if res.OK() {
			record("Public address verified: " + body.URL)
		}
		s.changed()
		writeJSON(w, res)
	case "cloudflared":
		writeJSON(w, map[string]bool{"found": nc.Cloudflared()})
	case "cloudflare":
		if s.d.SetupDone() && !s.owner(w, r, "change how Sesame goes online", false) {
			return
		}
		fromCommand, err := nc.SetCloudflare(body.Token, body.Host)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		record("Network route changed to cloudflare (" + body.Host + ")")
		s.changed()
		writeJSON(w, map[string]bool{"ok": true, "from_command": fromCommand})
	case "log":
		lines := nc.TunnelLog()
		if lines == nil {
			lines = []string{}
		}
		writeJSON(w, map[string]any{"lines": lines})
	case "check":
		res, err := nc.CheckNow(r.Context())
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		writeJSON(w, res)
	default:
		http.NotFound(w, r)
	}
}
