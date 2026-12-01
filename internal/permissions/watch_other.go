//go:build !darwin

package permissions

import (
	"context"
	"log/slog"
)

// Watch: only macOS has these prompts.
func Watch(ctx context.Context, logger *slog.Logger, onPrompt func(Prompt)) {}
