package app

import (
	"os"
	"slices"
	"strings"
)

// Coding agents (Claude Code, Codex, Paseo) give the commands they run
// their own session variables. Pintu started from such a shell would pass
// them on to everything it runs for Claude, and a paseo command run through
// Pintu would then act as that agent (posting as it, starting agents in its
// folder). Pintu drops them, as if it had been opened from the Dock.
var (
	agentEnvPrefixes = []string{"PASEO_", "CLAUDE_CODE_", "CODEX_"}
	agentEnvNames    = []string{"CLAUDECODE"}
)

// DropAgentEnv removes coding agents' session variables from Pintu's own
// environment, so that nothing it starts (commands, MCP servers, its own
// restart) inherits them. Call it first thing; it returns the names it
// removed.
func DropAgentEnv() []string {
	var dropped []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if isAgentEnv(name) {
			os.Unsetenv(name)
			dropped = append(dropped, name)
		}
	}
	slices.Sort(dropped)
	return dropped
}

func isAgentEnv(name string) bool {
	if slices.Contains(agentEnvNames, name) {
		return true
	}
	for _, p := range agentEnvPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
