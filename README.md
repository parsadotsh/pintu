# Sesame

Let Claude use your computer, **but only in sessions you approve**.

Sesame is a desktop app (macOS, Windows, Linux) that gives Claude.ai a
custom connector to your computer: run commands, read and write files.
Before Claude can do anything it has to ask for a session, and you approve
it in one of these ways:

* **Touch ID on the computer**: the Sesame panel drops down from the menu
  bar with the request and its code. Click *Approve with Touch ID*.
* **A passkey**, from the link Claude shows in the chat: tap it on your
  phone (or open it on the computer) and confirm with Face ID or Touch ID.
* **An authenticator code** you give Claude. Say it up front ("connect to
  my laptop, 603501") and the session starts straight away, which is handy
  in voice chats.

Use whichever is handy; the first one approves the request, and Claude
carries on by itself.

**Your own MCP servers too.** On the Tools page, add the MCP servers you
already use (paste a command or import them from Claude Desktop, Claude
Code or Cursor). Claude gets their tools by name, through the same
connector, behind the same session approval. Sessions end after an hour idle (12 hours at most),
and you can end them at any time. Everything Claude does is in the activity
log.

There is no Sesame server. Tailscale Funnel gives your computer a stable
public HTTPS address; Claude connects to it directly. If you'd rather not
use Tailscale, Sesame can also run your **Cloudflare Tunnel**, or sit behind
**your own URL** (any tunnel or reverse proxy); "Other ways to go online…"
in setup or Settings → Network.

> **Status:** milestone 1, not yet audited. Read
> [`docs/architecture.md`](docs/architecture.md), especially *Threats* and
> *Verified vs. unverified*. What's next is in [`docs/roadmap.md`](docs/roadmap.md).

## Using it

1. **Open Sesame.** Its window walks you through setup; afterwards it lives
   in the menu bar (system tray on Windows and Linux) and opens at login.
2. **Go online.** Sign in to Tailscale (a free account works). Sesame shows
   what your tailnet still needs (MagicDNS, HTTPS certificates, Funnel) all
   at once, with Tailscale's one-click link to turn them on.
3. **Connect Claude.** In Claude: *Customize → Connectors → Add custom
   connector*, name it Sesame and paste the URL. Claude opens a Sesame page;
   approve the connection (the same code shows in Sesame).
4. **Add a passkey** (optional where Touch ID works): on the computer, or
   on your phone with a QR code.

Then ask Claude to use your computer. Claude shows a link and a code; approve,
and it continues.

## Building

You need Go 1.27.4 (pinned in `go.mod`).

```sh
./scripts/build.sh                     # → dist/sesame-<os>-<arch>
GOOS=windows GOARCH=amd64 ./scripts/build.sh
GOOS=linux GOARCH=arm64 ./scripts/build.sh
go test -race ./...
```

macOS builds use cgo (Wails, Touch ID). Windows and Linux build without cgo
(on Linux, Wails' purego backend loads GTK 4 and WebKitGTK 6 at run time), so
every platform cross-compiles. Builds are reproducible: see
[`docs/reproducible-builds.md`](docs/reproducible-builds.md).

## Testing

* `go test -race ./...`: unit and integration tests.
* `test/e2e`: real-browser tests (Playwright) of every page and state,
  against a harness build with simulated Tailscale and Touch ID, virtual
  passkeys, and real OAuth and MCP calls. They take screenshots of each
  state in `test/e2e/shots/`.

  ```sh
  cd test/e2e && npm install && node run.mjs      # SHOTS=dark for dark mode too
  ```

  It uses Microsoft Edge if Playwright's own Chromium isn't installed
  (`CHANNEL=chromium` to use that instead).
* The harness build (`go build -tags harness`) also runs the real desktop
  app with a control port (`SESAME_HARNESS_CONTROL`) for scripted states,
  requests, and snapshots of the windows. It is never part of a release.

## Command line

```
sesame [--data-dir DIR] [--mode funnel|local] [--headless] [--secrets keychain|file] [--verbose]
sesame doctor        # checks config, keychain, database, Touch ID; changes nothing
sesame reset         # erases Sesame (Tailscale sign-in, data, keychain items)
sesame --version
```

* Data folder (database, `config.json`, log): `~/Library/Application Support/session-gate` on macOS.
* `--headless`, and Linux without a display, serve Sesame's page on
  loopback and print a one-time link to it instead of opening a window.
* `config.json` is created on the first run with a random, bland machine
  name (HTTPS names are public in certificate logs). Unknown keys are
  rejected.

### Development mode (no Tailscale, no keychain)

```sh
go run ./cmd/session-gate --mode=local --headless --data-dir=/tmp/sesame-dev --secrets=file
```

This serves Claude's endpoint and the approval pages on `http://localhost:8787`
and prints a link to Sesame's page. `--secrets=file` keeps secrets in a
plaintext file in the data folder: **for development only**.

## Licence

No licence is granted. The source is published for transparency and review;
all rights reserved. Fonts are under the SIL Open Font License (see
`internal/webapp/static/assets/fonts/`).
