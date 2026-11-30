package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadCreatesDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.IdlePresets) != 2 || cfg.IdlePresets[0].D() != 5*time.Minute || cfg.IdlePresets[1].D() != 15*time.Minute || cfg.Mode != ModeFunnel {
		t.Fatalf("%+v", cfg)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), `"5m0s"`) || strings.Contains(string(b), `"idle_timeout"`) {
		t.Fatalf("defaults not written:\n%s", b)
	}
	again, err := Load(p)
	if err != nil || again.IdlePresets[1] != cfg.IdlePresets[1] {
		t.Fatalf("reload: %+v %v", again, err)
	}
}

func TestLoadRejectsTyposAndBadValues(t *testing.T) {
	for name, body := range map[string]string{
		"unknown key":   `{"idle_timout": "5m"}`,
		"bad duration":  `{"idle_timeout": 5}`,
		"bad mode":      `{"mode": "public"}`,
		"bad approval":  `{"approval_page": "private"}`,
		"bad cidr":      `{"ip_allowlist": {"enabled": true, "cidrs": ["nope"]}}`,
		"empty enabled": `{"ip_allowlist": {"enabled": true, "cidrs": []}}`,
		"timeout > 240": `{"commands": {"default_timeout": "60s", "max_timeout": "5m"}}`,
		"inline > 100k": `{"commands": {"inline_head_bytes": 60000, "inline_tail_bytes": 60000}}`,
		"retention 0":   `{"commands": {"output_retention": "0s"}}`,
		"access ttl 0":  `{"oauth": {"access_token_ttl": "0s"}}`,
		"one preset":    `{"idle_presets": ["5m"]}`,
		"preset > 999m": `{"idle_presets": ["5m", "1000m"]}`,
		"preset < 1m":   `{"idle_presets": ["30s", "15m"]}`,
	} {
		p := filepath.Join(t.TempDir(), "config.json")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Load(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAllowedPrefixes(t *testing.T) {
	c := Default()
	if p, _ := c.AllowedPrefixes(); p != nil {
		t.Fatal("disabled allowlist should allow all")
	}
	c.IPAllowlist.Enabled = true
	p, err := c.AllowedPrefixes()
	if err != nil || len(p) != 2 || p[0].String() != "160.79.104.0/21" {
		t.Fatalf("%v %v", p, err)
	}
}
