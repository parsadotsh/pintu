// Package config loads Session Gate's settings file (config.json in the data
// directory). The file is created with defaults on first run so that it is
// easy to find and edit; unknown keys are rejected to catch typos.
package config

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Modes.
const (
	ModeFunnel     = "funnel"     // public HTTPS via Tailscale Funnel
	ModeLocal      = "local"      // http://localhost only, for development
	ModeProxy      = "proxy"      // the owner's own tunnel or reverse proxy, at PublicURL
	ModeCloudflare = "cloudflare" // a Cloudflare Tunnel that Pintu runs, at PublicURL
)

// Approval page exposure.
const (
	ApprovalPublic  = "public"
	ApprovalTailnet = "tailnet"
)

// AnthropicOutboundCIDRs are the ranges Anthropic documents for outbound
// traffic such as MCP tool calls (platform.claude.com/docs/en/api/ip-addresses,
// checked 2026-11-29).
var AnthropicOutboundCIDRs = []string{"160.79.104.0/21", "153.61.208.0/20"}

// Config is the settings file.
type Config struct {
	// Mode is how Pintu is reachable: "funnel" (default), "proxy",
	// "cloudflare" or "local".
	Mode string `json:"mode"`
	// PublicURL is the address Claude uses in modes "proxy" and
	// "cloudflare", e.g. https://pintu.example.com. Changing it
	// invalidates passkeys.
	PublicURL string `json:"public_url,omitempty"`
	// ProxyAddr is where Pintu listens for the tunnel or proxy in modes
	// "proxy" and "cloudflare".
	ProxyAddr string `json:"proxy_addr,omitempty"`
	// Hostname is the Tailscale machine name; the public address becomes
	// https://<hostname>.<tailnet>.ts.net. Changing it invalidates passkeys.
	// Machine names with HTTPS certificates are published in public
	// Certificate Transparency logs, so the default is a bland random name
	// (like "maple-4821") that doesn't say what the machine runs.
	Hostname string `json:"hostname"`
	// LocalAddr is the listen address in local mode.
	LocalAddr string `json:"local_addr"`

	// IdlePresets are the two "lock after idle" choices offered when
	// unlocking (1 to 999 minutes); the first is the default.
	IdlePresets []Duration `json:"idle_presets"`
	// IdleTimeout is the single default idle window of earlier versions:
	// read (so older files still load) but no longer used.
	IdleTimeout Duration `json:"idle_timeout,omitempty"`
	// TrayPulse makes the amber pill in the menu bar pulse while unlocked
	// (macOS).
	TrayPulse          bool     `json:"tray_pulse"`
	MaxSessionLifetime Duration `json:"max_session_lifetime"`

	// ApprovalPage is "public" (default: reachable from anywhere, behind a
	// secret path) or "tailnet" (only from devices on your tailnet; the phone
	// then needs the Tailscale app connected).
	ApprovalPage string `json:"approval_page"`

	IPAllowlist IPAllowlist `json:"ip_allowlist"`

	// TailscaleLogUpload sends tsnet's diagnostic logs to Tailscale
	// (log.tailscale.com). Off by default.
	TailscaleLogUpload bool `json:"tailscale_log_upload"`

	Commands Commands `json:"commands"`
	Files    Files    `json:"files"`
	OAuth    OAuth    `json:"oauth"`
}

// OAuth configures sign-in for the Claude connector (connector mode "oauth").
type OAuth struct {
	AccessTokenTTL Duration `json:"access_token_ttl"`
	// A connection unused this long expires; Claude must then reconnect.
	RefreshIdleTimeout Duration `json:"refresh_idle_timeout"`
	// A connection expires this long after it was approved, regardless.
	RefreshMaxLifetime Duration `json:"refresh_max_lifetime"`
}

// IPAllowlist restricts the MCP endpoint (not the approval page) to
// source addresses in CIDRs.
type IPAllowlist struct {
	Enabled bool     `json:"enabled"`
	CIDRs   []string `json:"cidrs"`
}

// Commands configures run_command.
type Commands struct {
	// Shell overrides the shell prefix, e.g. ["/bin/zsh", "-l", "-c"].
	// Empty means the user's login shell.
	Shell          []string `json:"shell,omitempty"`
	DefaultTimeout Duration `json:"default_timeout"`
	MaxTimeout     Duration `json:"max_timeout"`
	// The first and last bytes of each output stream returned inline. Longer
	// output is saved to a file (path in the result), never dropped.
	InlineHeadBytes int `json:"inline_head_bytes"`
	InlineTailBytes int `json:"inline_tail_bytes"`
	// Saved output is deleted when its session ends, and at the latest
	// after OutputRetention (it may contain secrets).
	OutputRetention Duration `json:"output_retention"`
	// MaxSavedOutputBytes caps each saved stream, to protect the disk from
	// runaway output.
	MaxSavedOutputBytes int64 `json:"max_saved_output_bytes"`
}

// Files configures read_file and write_file.
type Files struct {
	MaxReadBytes  int `json:"max_read_bytes"`
	MaxWriteBytes int `json:"max_write_bytes"`
}

// MaxIdle is the longest "lock after idle" choice.
const MaxIdle = 999 * time.Minute

// Default returns the default configuration.
func Default() Config {
	return Config{
		Mode:               ModeFunnel,
		Hostname:           RandomHostname(),
		LocalAddr:          "localhost:8787",
		ProxyAddr:          "127.0.0.1:8787",
		IdlePresets:        []Duration{Duration(5 * time.Minute), Duration(15 * time.Minute)},
		TrayPulse:          true,
		MaxSessionLifetime: Duration(8 * time.Hour),
		ApprovalPage:       ApprovalPublic,
		IPAllowlist:        IPAllowlist{Enabled: false, CIDRs: slices.Clone(AnthropicOutboundCIDRs)},
		Commands: Commands{
			DefaultTimeout:      Duration(60 * time.Second),
			MaxTimeout:          Duration(220 * time.Second),
			InlineHeadBytes:     20 << 10,
			InlineTailBytes:     20 << 10,
			OutputRetention:     Duration(24 * time.Hour),
			MaxSavedOutputBytes: 1 << 30,
		},
		Files: Files{MaxReadBytes: 100_000, MaxWriteBytes: 2 << 20},
		OAuth: OAuth{
			AccessTokenTTL:     Duration(time.Hour),
			RefreshIdleTimeout: Duration(30 * 24 * time.Hour),
			RefreshMaxLifetime: Duration(90 * 24 * time.Hour),
		},
	}
}

// hostnameWords are bland, common words for machine names.
var hostnameWords = []string{
	"alder", "amber", "aspen", "basil", "birch", "brook", "cedar", "clover",
	"coral", "cove", "dune", "elm", "ember", "fern", "fig", "glade",
	"grove", "harbor", "hazel", "heath", "iris", "ivy", "juniper", "lake",
	"laurel", "linden", "lotus", "maple", "marsh", "meadow", "mesa", "moss",
	"oak", "olive", "orchid", "pebble", "pine", "plum", "poppy", "quartz",
	"reed", "ridge", "river", "rowan", "sage", "slate", "spruce", "stone",
	"tulip", "valley", "willow", "yew",
}

// RandomHostname returns a bland machine name like "maple-4821".
func RandomHostname() string {
	n := func(max int) int {
		v, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
		if err != nil {
			panic(err)
		}
		return int(v.Int64())
	}
	return fmt.Sprintf("%s-%04d", hostnameWords[n(len(hostnameWords))], 1000+n(9000))
}

// Load reads path, creating it with defaults if it does not exist.
func Load(path string) (Config, error) {
	cfg := Default()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, Save(path, cfg)
	}
	if err != nil {
		return cfg, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Save writes cfg to path.
func Save(path string, cfg Config) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Validate checks that values are usable.
func (c Config) Validate() error {
	switch c.Mode {
	case ModeFunnel, ModeLocal, ModeProxy, ModeCloudflare:
	default:
		return fmt.Errorf("mode must be %q, %q, %q or %q, not %q", ModeFunnel, ModeProxy, ModeCloudflare, ModeLocal, c.Mode)
	}
	if c.PublicURL != "" && !strings.HasPrefix(c.PublicURL, "https://") {
		return errors.New("public_url must start with https://")
	}
	if (c.Mode == ModeProxy || c.Mode == ModeCloudflare) && c.ProxyAddr == "" {
		return errors.New("proxy_addr must not be empty")
	}
	switch c.ApprovalPage {
	case ApprovalPublic, ApprovalTailnet:
	default:
		return fmt.Errorf("approval_page must be %q or %q, not %q", ApprovalPublic, ApprovalTailnet, c.ApprovalPage)
	}
	if c.Hostname == "" {
		return errors.New("hostname must not be empty")
	}
	if len(c.IdlePresets) != 2 {
		return errors.New("idle_presets must have two durations")
	}
	for _, d := range c.IdlePresets {
		if d.D() < time.Minute || d.D() > MaxIdle {
			return errors.New("idle_presets must be between 1m and 999m")
		}
	}
	if c.MaxSessionLifetime.D() < time.Minute {
		return errors.New("max_session_lifetime must be at least 1m")
	}
	if _, err := c.AllowedPrefixes(); err != nil {
		return err
	}
	if c.IPAllowlist.Enabled && len(c.IPAllowlist.CIDRs) == 0 {
		return errors.New("ip_allowlist is enabled but has no cidrs")
	}
	if c.Commands.MaxTimeout.D() < c.Commands.DefaultTimeout.D() || c.Commands.DefaultTimeout.D() <= 0 {
		return errors.New("commands: need 0 < default_timeout <= max_timeout")
	}
	if c.Commands.MaxTimeout.D() > 235*time.Second {
		return errors.New("commands.max_timeout must be under 235s (Claude.ai gives up on a tool call after 240s)")
	}
	if c.Commands.InlineHeadBytes < 1000 || c.Commands.InlineTailBytes < 1000 || c.Files.MaxReadBytes < 1000 || c.Files.MaxWriteBytes < 1000 {
		return errors.New("inline output and read/write limits must be at least 1000 bytes")
	}
	if c.Commands.InlineHeadBytes+c.Commands.InlineTailBytes > 100_000 {
		return errors.New("commands: inline_head_bytes + inline_tail_bytes must stay under 100000 (Claude.ai limits tool results to about 150k characters)")
	}
	if t := c.OAuth.AccessTokenTTL.D(); t < time.Minute || t > 24*time.Hour {
		return errors.New("oauth.access_token_ttl must be between 1m and 24h")
	}
	if c.OAuth.RefreshIdleTimeout.D() < time.Hour || c.OAuth.RefreshMaxLifetime.D() < c.OAuth.RefreshIdleTimeout.D() {
		return errors.New("oauth: need 1h <= refresh_idle_timeout <= refresh_max_lifetime")
	}
	if c.Commands.OutputRetention.D() < time.Minute {
		return errors.New("commands.output_retention must be at least 1m")
	}
	if c.Commands.MaxSavedOutputBytes < int64(c.Commands.InlineHeadBytes+c.Commands.InlineTailBytes) {
		return errors.New("commands.max_saved_output_bytes must be at least the inline size")
	}
	return nil
}

// AllowedPrefixes parses the allowlist; nil means "allow all".
func (c Config) AllowedPrefixes() ([]netip.Prefix, error) {
	if !c.IPAllowlist.Enabled {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(c.IPAllowlist.CIDRs))
	for _, s := range c.IPAllowlist.CIDRs {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("ip_allowlist: %w", err)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// Duration is a time.Duration that reads and writes as "60m", "12h", ….
type Duration time.Duration

// D returns d as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("durations are strings like \"60m\" or \"12h\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}
