package desktop

import (
	"context"
	"log/slog"
	"os/exec"
	"time"

	"github.com/ebitengine/purego"
)

// allowWindow makes sure WebKit can start. It runs its pages in a sandbox
// (bubblewrap), and where the system doesn't let it, it ends the whole app:
// on Ubuntu since 23.10, only programs that Ubuntu knows may make one.
//
// The sandbox is there for pages from the web. Pintu's window only shows
// Pintu's own, so there it goes without. That's set in the C library's
// environment, not Go's: commands Pintu runs don't get it.
func allowWindow(logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "bwrap", "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/", "true").CombinedOutput()
	if err == nil {
		return
	}
	logger.Info("this system doesn't let WebKit make its sandbox: Pintu's window, which only shows its own pages, runs without", "err", err, "bwrap", string(out))
	libc, err := purego.Dlopen("libc.so.6", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return
	}
	var setenv func(name, value string, overwrite int32) int32
	purego.RegisterLibFunc(&setenv, libc, "setenv")
	setenv("WEBKIT_DISABLE_SANDBOX_THIS_IS_DANGEROUS", "1", 1)
}
