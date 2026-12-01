package permissions

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// Watch reports every privacy prompt this process (Pintu, the responsible
// app for the commands it runs) causes, as it appears, by following macOS's
// log (TCC records "AUTHREQ_PROMPTING" with the responsible process). It
// runs until ctx is done, restarting the log stream if it stops.
func Watch(ctx context.Context, logger *slog.Logger, onPrompt func(Prompt)) {
	pid := strconv.Itoa(os.Getpid())
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, "/usr/bin/log", "stream", "--style", "ndjson",
			"--predicate", `subsystem == "com.apple.TCC" AND eventMessage CONTAINS "AUTHREQ_PROMPTING"`)
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			logger.Warn("watching for macOS privacy prompts", "err", err)
			return
		}
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e struct {
				EventMessage string `json:"eventMessage"`
			}
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				continue
			}
			if p, ok := parsePrompt(e.EventMessage, pid); ok {
				logger.Info("macOS is asking on the Mac for access", "to", p.What, "service", p.Service)
				onPrompt(p)
			}
		}
		cmd.Wait()
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}
