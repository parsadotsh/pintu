package netx

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// A Cloudflare Tunnel that Sesame runs: Sesame listens on a local address
// (like Proxy) and supervises `cloudflared tunnel run` with the owner's
// tunnel token. The tunnel's public hostname and its target are set in
// Cloudflare's dashboard.

// Cloudflare phases (besides the Proxy ones).
const (
	PhaseTunnelStarting Phase = "tunnel_starting" // cloudflared is starting
	PhaseTunnelStopped  Phase = "tunnel_stopped"  // cloudflared exited; Detail says how
)

// Cloudflare runs Sesame behind a Cloudflare Tunnel.
type Cloudflare struct {
	*Proxy
	Bin   string // path to cloudflared
	Token string

	logMu sync.Mutex
	log   []string
}

var tokenRe = regexp.MustCompile(`eyJ[A-Za-z0-9_\-+/=]{40,}`)

// ParseTunnelToken finds a tunnel token in what the owner pasted: the token
// itself, or a command that contains it ("cloudflared service install
// eyJ…", "cloudflared tunnel run --token eyJ…").
func ParseTunnelToken(s string) (token string, fromCommand bool, err error) {
	s = strings.TrimSpace(s)
	m := tokenRe.FindString(s)
	if m == "" {
		return "", false, errors.New("that doesn't look like a Cloudflare tunnel token")
	}
	b, err := base64.StdEncoding.DecodeString(m)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(m, "="))
	}
	var t struct {
		A string `json:"a"`
		T string `json:"t"`
		S string `json:"s"`
	}
	if err != nil || json.Unmarshal(b, &t) != nil || t.A == "" || t.T == "" || t.S == "" {
		return "", false, errors.New("that doesn't look like a Cloudflare tunnel token")
	}
	return m, m != s, nil
}

// Run serves locally and keeps cloudflared running until ctx is done.
func (c *Cloudflare) Run(ctx context.Context, h http.Handler) error {
	c.Proxy.Route = RouteCloudflare
	c.Proxy.Hold = true
	errc := make(chan error, 1)
	go func() { errc <- c.Proxy.Run(ctx, h) }()
	// Wait for the listener before starting the tunnel.
	for i := 0; i < 100 && !c.Proxy.listening() && c.Proxy.Status().Phase != PhaseError; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if st := c.Proxy.Status(); st.Phase == PhaseError {
		return <-errc
	}
	go c.supervise(ctx)
	return <-errc
}

// Status is the proxy's status, while cloudflared runs.
func (c *Cloudflare) Status() Status {
	st := c.Proxy.Status()
	st.Cloudflare = true
	return st
}

// Watch passes statuses on, marked as Cloudflare.
func (c *Cloudflare) Watch(w Watcher) {
	c.Proxy.Watch(func(st Status) {
		st.Cloudflare = true
		w(st)
	})
}

func (c *Cloudflare) supervise(ctx context.Context) {
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		detail := "it exited"
		if err != nil {
			detail = err.Error()
		}
		if last := c.lastLine(); last != "" {
			detail += ": " + last
		}
		c.note("cloudflared stopped (" + detail + ")")
		c.Proxy.Logger.Warn("cloudflared stopped", "detail", detail)
		st := c.Proxy.base()
		st.Phase, st.Detail, st.Cloudflare = PhaseTunnelStopped, detail, true
		c.Proxy.t.set(st)
		if time.Since(started) > time.Minute {
			backoff = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (c *Cloudflare) runOnce(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, c.Bin, "tunnel", "--no-autoupdate", "run")
	cmd.Env = append(os.Environ(), "TUNNEL_TOKEN="+c.Token)
	cmd.WaitDelay = 5 * time.Second
	stderr, _ := cmd.StderrPipe()
	cmd.Stdout = io.Discard
	c.note("Starting cloudflared")
	st := c.Proxy.base()
	st.Phase, st.Cloudflare = PhaseTunnelStarting, true
	c.Proxy.t.set(st)
	if err := cmd.Start(); err != nil {
		return err
	}
	connected := make(chan struct{}, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 64<<10), 64<<10)
		for sc.Scan() {
			line := sc.Text()
			c.addLog(line)
			if strings.Contains(line, "Registered tunnel connection") {
				select {
				case connected <- struct{}{}:
				default:
				}
			}
		}
	}()
	go func() {
		select {
		case <-connected:
			c.Proxy.SetURL(c.Proxy.base().Origin) // check the public URL now
		case <-ctx.Done():
		}
	}()
	return cmd.Wait()
}

const tunnelLogLines = 200

func (c *Cloudflare) addLog(line string) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if len(line) > 500 {
		line = line[:500] + "…"
	}
	// The token never belongs in a log.
	line = strings.ReplaceAll(line, c.Token, "[token]")
	c.log = append(c.log, line)
	if len(c.log) > tunnelLogLines {
		c.log = c.log[len(c.log)-tunnelLogLines:]
	}
}

func (c *Cloudflare) note(s string) { c.addLog("— " + time.Now().Format("15:04:05") + " " + s) }

func (c *Cloudflare) lastLine() string {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	for i := len(c.log) - 1; i >= 0; i-- {
		if l := c.log[i]; !strings.HasPrefix(l, "— ") && strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

// Log is cloudflared's recent output.
func (c *Cloudflare) Log() []string {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return append([]string(nil), c.log...)
}
