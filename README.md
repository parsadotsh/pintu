# Session Gate (working name)

Let Claude.ai run commands on your computer, **but only in sessions you
approve**.

Session Gate is one binary you run on your own machine. It exposes a remote
MCP server that you add to Claude.ai as a custom connector. Before Claude can
do anything, it has to ask for a session, and you approve it in one of three
ways:

* **on your phone** with a passkey (Face ID / Touch ID), after a push notification;
* **with an authenticator code** that you give Claude. If you say it up front ("connect to my laptop, 603501"), the session starts right away;
* **with Touch ID on the computer**, from the menu bar (macOS).

Set up any or all of them. Whichever you use first approves the request.
Sessions end after 60 minutes idle (12 hours at most), and you can revoke
them at any time. Everything Claude does is logged, and you can read the log on
your phone or on the setup page.

There is no Session Gate server. Tailscale Funnel gives your machine a stable
public HTTPS address, and notifications go straight to Apple's or Google's
push service, encrypted end to end.

> **Status:** v1, not yet audited. Read [`docs/architecture.md`](docs/architecture.md),
> especially §10 *Threats* and §11 *Verified vs. unverified*. What's next is in
> [`docs/roadmap.md`](docs/roadmap.md).

## Using it

1. **Run it.** A keyhole icon appears in the menu bar. On the first run the
   setup page opens; later, use *Open setup page…* in the menu.
2. **Go online.** Click *Sign in to Tailscale* (first run only). Funnel must be
   allowed for your tailnet; the page links to the fix if it isn't.
3. **Connect your phone.** Scan the QR code and create a passkey. On iPhone,
   then use *Share → Add to Home Screen*, open Session Gate from the Home
   Screen, unlock it and turn on notifications.
4. **Add to Claude.** In Claude, go to Settings → Connectors → Add custom
   connector and paste the URL from the setup page. Claude opens a Session
   Gate page. Check that its code matches the one in the menu bar, then allow
   the connection with your passkey or Touch ID. That's a one-time sign-in.
   For quick testing you can switch to a static key header (if your account
   has *Request headers*) or to URL-only on the setup page.
5. *(Optional)* Set up an authenticator app.

In a chat, ask Claude to use your computer. Claude calls `start_session`,
tells you a verification code such as `K7Q-4MZ`, and waits. Approve the
request whose code matches, tell Claude, and it continues.

## Building

You need Go 1.27.4 (pinned in `go.mod`). macOS builds use cgo (menu bar,
Touch ID); Linux and Windows builds are pure Go.

```sh
./scripts/build.sh                 # → dist/session-gate-<os>-<arch>
GOOS=linux GOARCH=arm64 ./scripts/build.sh
go test -race ./...
```

Builds are reproducible: see [`docs/reproducible-builds.md`](docs/reproducible-builds.md).
To verify the provenance of a release binary:

```sh
gh attestation verify session-gate-darwin-arm64 --repo parsadotsh/session-gate
```

## Command line

```
session-gate [--data-dir DIR] [--mode funnel|local] [--headless] [--secrets keychain|file] [--verbose]
session-gate doctor        # checks config, keychain, database, Touch ID; changes nothing
session-gate --version
```

* Data folder (database, `config.json`, log): `~/Library/Application Support/session-gate` on macOS.
* `config.json` is created on the first run. It holds the timeouts, the IP
  allowlist, the Tailscale host name, whether the approval page is `public` or
  `tailnet`-only, and command and file limits. Unknown keys are rejected.
* Long command output is never dropped. Claude gets the first and last 20 KB
  inline, plus the path of a file holding the rest. Such files are deleted
  when the session ends.

### Development mode (no Tailscale, no keychain)

```sh
go run ./cmd/session-gate --mode=local --headless --data-dir=/tmp/sg-dev --secrets=file
```

This serves the MCP endpoint and approval page on `http://localhost:8787`, and
prints a one-time link to the setup page. `--secrets=file` keeps secrets in a
plaintext file in the data folder: **for development only**.

## Platforms

macOS is the primary target (menu bar and Touch ID). The Linux build should
show a tray icon (StatusNotifierItem; untested) and has no local approval
yet. Windows builds but is untested.

## Licence

No licence is granted. The source is published for transparency and review;
all rights reserved.
