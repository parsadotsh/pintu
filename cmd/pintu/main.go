// Command pintu lets Claude (or another MCP client) use this computer, but
// only while the owner has unlocked it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"slices"
	"syscall"

	"github.com/parsadotsh/pintu/internal/app"
	"github.com/parsadotsh/pintu/internal/desktop"
	"github.com/parsadotsh/pintu/internal/permissions"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func init() {
	// macOS requires the menu-bar UI to run on the main thread.
	runtime.LockOSThread()
}

func main() {
	attachConsole()
	// Started by the updater to swap in a new version: does that, and never
	// returns.
	updater.HandleHelperMode()
	var opts app.Options
	opts.DroppedEnv = app.DropAgentEnv()
	flag.StringVar(&opts.DataDir, "data-dir", app.DefaultDataDir(), "where Pintu keeps its database, config and logs")
	flag.StringVar(&opts.Mode, "mode", "", `"funnel" (public HTTPS via Tailscale) or "local" (http://localhost, development); overrides config.json`)
	flag.BoolVar(&opts.Headless, "headless", false, "run without a menu-bar icon and print the setup link instead")
	flag.StringVar(&opts.Secrets, "secrets", "keychain", `where to keep secrets: "keychain" or "file" (plaintext; development only)`)
	flag.BoolVar(&opts.Verbose, "verbose", false, "log debug details (including Tailscale's)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: pintu [flags]\n       pintu doctor [flags]   check the setup; changes nothing\n       pintu reset [flags]    erase Pintu (Tailscale sign-in, data, keychain items) to start over\n       pintu reset-permissions [flags]   macOS: forget Pintu's privacy permissions, to go through the prompts again\n       pintu install, pintu uninstall   Linux: in ~/.local, for you only\n\nFlags:\n")
		flag.PrintDefaults()
	}

	args := os.Args[1:]
	// Pintu asking itself, from a fresh process, whether it may record the
	// screen (macOS keeps the running app's answer until it restarts).
	if len(args) == 1 && args[0] == permissions.CheckScreenCommand {
		if permissions.ScreenAllowedHere() {
			os.Exit(0)
		}
		os.Exit(1)
	}
	var command string
	if len(args) > 0 && slices.Contains([]string{"doctor", "reset", "reset-permissions", "install", "uninstall"}, args[0]) {
		command, args = args[0], args[1:]
	}
	flag.CommandLine.Parse(args)
	opts.Version = buildVersion()

	if *showVersion {
		fmt.Println("pintu", opts.Version)
		return
	}
	switch command {
	case "install", "uninstall":
		do := app.Install
		if command == "uninstall" {
			do = app.Uninstall
		}
		if err := do(); err != nil {
			fmt.Fprintln(os.Stderr, "pintu:", err)
			os.Exit(1)
		}
		return
	case "doctor":
		os.Exit(app.Doctor(opts))
	case "reset":
		if err := app.Reset(opts); err != nil {
			fmt.Fprintln(os.Stderr, "pintu:", err)
			os.Exit(1)
		}
		return
	case "reset-permissions":
		if err := app.ResetPermissions(opts); err != nil {
			fmt.Fprintln(os.Stderr, "pintu:", err)
			os.Exit(1)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, opts); err != nil {
		fmt.Fprintln(os.Stderr, "pintu:", err)
		// (The one that runs may still be waiting for the owner to unlock the
		// password store. This one must be gone by then, or it's in the way.)
		if !opts.Headless && !errors.Is(err, app.ErrRunning) {
			desktop.Complain(err.Error())
		}
		os.Exit(1)
	}
}

func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}
