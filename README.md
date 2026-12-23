# Pintu

Let Claude use your computer, **but only while you've unlocked it**.

Pintu is a desktop app (macOS, Windows, Linux) that gives Claude.ai a
custom connector to your computer: run commands, read and write files.
Pintu stays locked until you unlock it for Claude. When Claude needs your
computer it asks, and you unlock in one of these ways:

* **Touch ID on the computer**: the Pintu panel drops down from the menu
  bar with the request and its code. Click *Unlock with Touch ID*. You can
  also unlock from the menu bar before Claude asks.
* **A passkey**, from the link Claude shows in the chat: tap it on your
  phone (or open it on the computer) and confirm with Face ID or Touch ID.
* **Pintu on your Home Screen**: your phone's Pintu page shows what's
  waiting and unlocks with your passkey, no link needed. Ask Claude for
  it ("put Pintu on my Home Screen"), take the offer after unlocking from
  a link on your phone, or scan the QR code in Settings → Ways to unlock.
* **An authenticator code** you give Claude. Say it up front ("unlock my
  laptop, 603501") and Pintu unlocks straight away, which is handy in voice
  chats.

Use whichever is handy; the first one unlocks, and Claude carries on by
itself.

**What an unlock covers.** You unlock Pintu for an app (Claude), not for
one chat: while it is unlocked, any chat or task on your Claude account can
use your computer. Claude.ai gives Pintu no way to tell chats apart. Pintu
locks again after 5 minutes without use (or 15, if you choose; both are
adjustable in Settings), after 8 hours at most, when you lock it (in Pintu, from the menu bar or on your
phone), or when you ask Claude to lock it. The menu-bar door is open while
anything is unlocked. If Claude starts again after five minutes or more, a
notification on the Mac says what it's doing, with *Lock now*. Everything
Claude does is in the activity log, grouped by chat: each chat gets an ID
from Pintu when it starts, which labels its calls (it grants nothing).

**Your own MCP servers too.** On the Tools page, add the MCP servers you
already use (paste a command or import them from Claude Desktop, Claude
Code or Cursor). Claude gets their tools by name, through the same
connector, behind the same lock. Claude can manage them too ("add my Slack
server from Claude Desktop"), by voice or text.

There is no Pintu server. Tailscale Funnel gives your computer a stable
public HTTPS address; Claude connects to it directly. If you'd rather not
use Tailscale, Pintu can also run your **Cloudflare Tunnel**, or sit behind
**your own URL** (any tunnel or reverse proxy); "Other ways to go online…"
in setup or Settings → Network.

> **Status:** milestone 1, not yet audited. Read
> [`docs/architecture.md`](docs/architecture.md), especially *Threats* and
> *Verified vs. unverified*. What's next is in [`docs/roadmap.md`](docs/roadmap.md).

## Using it

1. **Open Pintu.** Its window walks you through setup; afterwards it lives
   in the menu bar (system tray on Windows and Linux) and opens at login.
2. **Go online.** Sign in to Tailscale (a free account works). Pintu shows
   what your tailnet still needs (MagicDNS, HTTPS certificates, Funnel) all
   at once, with Tailscale's one-click link to turn them on.
3. **Connect Claude.** In Claude: *Customize → Connectors → Add custom
   connector*, name it Pintu and paste the URL. Claude opens a Pintu page;
   approve the connection (the same code shows in Pintu).
4. **Add a passkey** (optional where Touch ID works): on the computer, or
   on your phone with a QR code.

Then ask Claude to use your computer. Claude shows a link and a code; unlock,
tell Claude you're done, and it continues.

## Building

You need Go 1.27.4 (pinned in `go.mod`).

```sh
./scripts/build.sh                     # → dist/pintu-<os>-<arch>
GOOS=windows GOARCH=amd64 ./scripts/build.sh
GOOS=linux GOARCH=arm64 ./scripts/build.sh
go test -race ./...
```

On macOS the script also makes `dist/mac-<arch>/Pintu.app`, ad-hoc signed.
Native notifications (such as "Claude resumed") need the app bundle; the
bare binary goes without.

macOS remembers privacy permissions (folders, Screen Recording…) by the
app's signature, and an ad-hoc signature changes with every build. Once per
Mac, `./scripts/dev-signing.sh` makes a local signing identity (self-signed,
in its own keychain); `build.sh` then signs with it, and permissions survive
rebuilds. To go through the first run's permission prompts again, quit Pintu
and run `./scripts/reset-permissions.sh` (`tccutil reset` for Pintu, and
Pintu's record of what it asked).

macOS builds use cgo (Wails, Touch ID). Windows and Linux build without cgo
(on Linux, Wails' purego backend loads GTK 4 and WebKitGTK 6 at run time), so
every platform cross-compiles. Builds are reproducible: see
[`docs/reproducible-builds.md`](docs/reproducible-builds.md).

## Testing

* `go test -race ./...`: unit and integration tests.
* `test/e2e`: real-browser tests (Playwright) of every page and state,
  against a harness build with simulated Tailscale and Touch ID, virtual
  passkeys, and real OAuth and MCP calls. Every state is audited (broken
  images, overflow, stray "undefined"…). Nothing waits out real time, so
  the everyday run takes about 30 s (plus the build after a code change).

  ```sh
  cd test/e2e && npm install
  node run.mjs          # quick: every check, no screenshots
  node run.mjs --full   # also screenshots, light and dark, in test/e2e/shots/ (~1 min)
  ```

  It uses Microsoft Edge if Playwright's own Chromium isn't installed
  (`CHANNEL=chromium` to use that instead).
* The harness build (`go build -tags harness`) also runs the real desktop
  app with a control port (`PINTU_HARNESS_CONTROL`) for scripted states,
  requests, and snapshots of the windows. It is never part of a release.

## Command line

```
pintu [--data-dir DIR] [--mode funnel|local] [--headless] [--secrets keychain|file] [--verbose]
pintu doctor        # checks config, keychain, database, Touch ID; changes nothing
pintu reset         # erases Pintu (Tailscale sign-in, data, keychain items)
pintu --version
```

* Data folder (database, `config.json`, log): `~/Library/Application Support/session-gate` on macOS.
* `--headless`, and Linux without a display, serve Pintu's page on
  loopback and print a one-time link to it instead of opening a window.
* `config.json` is created on the first run with a random, bland machine
  name (HTTPS names are public in certificate logs). Unknown keys are
  rejected.

### Development mode (no Tailscale, no keychain)

```sh
go run ./cmd/session-gate --mode=local --headless --data-dir=/tmp/pintu-dev --secrets=file
```

This serves Claude's endpoint and the approval pages on `http://localhost:8787`
and prints a link to Pintu's page. `--secrets=file` keeps secrets in a
plaintext file in the data folder: **for development only**.

## Licence

No licence is granted. The source is published for transparency and review;
all rights reserved. Fonts are under the SIL Open Font License (see
`internal/webapp/static/assets/fonts/`).
