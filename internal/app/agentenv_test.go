package app

import (
	"os"
	"slices"
	"testing"
)

func TestDropAgentEnv(t *testing.T) {
	for k, v := range map[string]string{
		"PASEO_AGENT_ID": "a1", "PASEO_HOME": "/x", "CLAUDE_CODE_ENTRYPOINT": "cli", "CLAUDECODE": "1",
		"CODEX_SANDBOX": "seatbelt", "PINTU_KEEP": "yes", "CLAUDE_CONFIG_DIR_KEEP": "yes",
	} {
		t.Setenv(k, v)
	}
	got := DropAgentEnv()
	for _, n := range []string{"PASEO_AGENT_ID", "PASEO_HOME", "CLAUDE_CODE_ENTRYPOINT", "CLAUDECODE", "CODEX_SANDBOX"} {
		if !slices.Contains(got, n) {
			t.Errorf("%s not reported as dropped: %v", n, got)
		}
		if _, ok := os.LookupEnv(n); ok {
			t.Errorf("%s still set", n)
		}
	}
	for _, n := range []string{"PINTU_KEEP", "CLAUDE_CONFIG_DIR_KEEP", "HOME"} {
		if _, ok := os.LookupEnv(n); !ok {
			t.Errorf("%s was dropped", n)
		}
	}
}
