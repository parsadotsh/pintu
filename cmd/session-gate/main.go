// Command sesame (Sesame, formerly Session Gate) lets Claude.ai run
// commands on this computer, but only inside sessions the owner approved.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"

	"github.com/parsadotsh/session-gate/internal/app"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func init() {
	// macOS requires the menu-bar UI to run on the main thread.
	runtime.LockOSThread()
}

func main() {
	attachConsole()
	var opts app.Options
	flag.StringVar(&opts.DataDir, "data-dir", app.DefaultDataDir(), "where Session Gate keeps its database, config and logs")
	flag.StringVar(&opts.Mode, "mode", "", `"funnel" (public HTTPS via Tailscale) or "local" (http://localhost, development); overrides config.json`)
	flag.BoolVar(&opts.Headless, "headless", false, "run without a menu-bar icon and print the setup link instead")
	flag.StringVar(&opts.Secrets, "secrets", "keychain", `where to keep secrets: "keychain" or "file" (plaintext; development only)`)
	flag.BoolVar(&opts.Verbose, "verbose", false, "log debug details (including Tailscale's)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: sesame [flags]\n       sesame doctor [flags]   check the setup; changes nothing\n       sesame reset [flags]    erase Sesame (Tailscale sign-in, data, keychain items) to start over\n\nFlags:\n")
		flag.PrintDefaults()
	}

	args := os.Args[1:]
	var command string
	if len(args) > 0 && (args[0] == "doctor" || args[0] == "reset") {
		command, args = args[0], args[1:]
	}
	flag.CommandLine.Parse(args)
	opts.Version = buildVersion()

	if *showVersion {
		fmt.Println("sesame", opts.Version)
		return
	}
	switch command {
	case "doctor":
		os.Exit(app.Doctor(opts))
	case "reset":
		if err := app.Reset(opts); err != nil {
			fmt.Fprintln(os.Stderr, "sesame:", err)
			os.Exit(1)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, opts); err != nil {
		fmt.Fprintln(os.Stderr, "sesame:", err)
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
