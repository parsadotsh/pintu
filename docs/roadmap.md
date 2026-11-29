# Roadmap

## Next

### ✓ OAuth for the connector (done in v1)

Implemented as sketched: CIMD first with a DCR fallback, PKCE S256, redirect
limited to Claude's callback, passkey or Touch ID consent, 1 h in-memory
access tokens, and rotating hashed refresh tokens with reuse detection,
listed and revocable on the setup page. See
[architecture.md](architecture.md) §4.2. Still to do: verify the flow
against the real Claude.ai.

### 1. Keychain through Security.framework (after signing)

`zalando/go-keyring` drives the macOS keychain through `/usr/bin/security`.
The items' access list therefore trusts that tool, and any process running as
the owner can read them without a prompt.

Once binaries are signed:
* Call `SecItem*` directly (cgo). Restrict items to the signed app's designated
  requirement (team ID and bundle ID). Use the data-protection keychain where
  entitlements allow.
* Migrate on first start: read the old items once, write the new ones, then
  delete the old ones.
* Consider requiring user presence for revealing the connector key, as the
  setup page already does with Touch ID.

### 2. Signed, notarised releases and an app bundle

* macOS: a `.app` with `LSUIElement`, Developer ID signing and notarisation.
  This is the prerequisite for item 1. It also gives the Touch ID prompt the
  app's name and lets macOS notifications show pending requests on the
  computer.
* Windows: Authenticode.
* Keep reproducibility checks on the unsigned binary.

## Later (from the original plan)

* Connection requests (OAuth consent) as push notifications on the phone.
  Today the owner consents on the consent page (passkey) or with Touch ID.
* Long-running and background commands: start, check, stream output, stop.
* A single front door: proxy other MCP servers behind the same session
  approval.
* Per-session limits chosen at approval time: read-only, path scopes,
  allowed tools.

## Known gaps, accepted for v1

* No protection against restoring an old copy of the database (for example to
  bring back a removed passkey). Fix: a monotonic counter in the keychain.
* No local approval on Linux (polkit) or Windows (Windows Hello).
* Notifications already shown aren't withdrawn when another method approves.
  Android and desktop could take a silent "resolved" push; iOS can't.
* Windows overall: it builds, but tests assume POSIX and nothing is verified.
* Still to verify on real hardware: the Funnel client IP with live Claude
  traffic, iOS web-app push, and the Touch ID prompt.
