# Roadmap

## Milestone 1 (done)

The first real test's feedback: one name (Pintu), a guided first run with
Tailscale's one-click Funnel link, per-request unlock links with a waiting
`unlock`, no Web Push, Erase/reset, the Wails desktop app with a tray
panel, and a real-browser test suite. OAuth for the connector was done
before that.

Then Locked / Unlocked per connected app in place of per-chat session
tokens (architecture §5): tools `unlock` and `lock`, unlocking from the
window, the menu bar or the phone, a 5- or 15-minute idle window (both
adjustable) and an 8-hour maximum, the door in the menu bar, and the "Claude resumed"
notification with *Lock now*.

## Milestone 2 (backlog, agreed with the owner)

* **Write-mode guardrail.** An `enable_writes(minutes, reason)` tool the owner
  leaves on "ask" in Claude while the other tools are on "always allow";
  outside the window `write_file` and `run_command` refuse with "Writes are
  locked".
* **Read-only command tool.** Shell commands under `sandbox-exec` with file
  writes denied (except a temp folder), optionally no network, so reads don't
  need the write window.
* ~~**Pintu as an MCP gateway.**~~ Done: the Tools page (architecture §9.2).
* **On-screen overlay** showing each command and file access live.
* **Windows Hello** for local approval; polkit on Linux.
* Maybe: ntfy for phone notifications.

## After that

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

* macOS: `scripts/build.sh` already makes a `.app` with `LSUIElement`,
  ad-hoc signed; native notifications ("Claude resumed") need it. Still to
  do: Developer ID signing and notarisation, the prerequisite for item 1.
* Windows: Authenticode.
* Keep reproducibility checks on the unsigned binary.

## Later (from the original plan)

* Connection requests (OAuth consent) as push notifications on the phone.
  Today the owner consents on the consent page (passkey) or with Touch ID.
* Long-running and background commands: start, check, stream output, stop.
* ~~A single front door: proxy other MCP servers behind the same lock.~~
  Done: the Tools page (architecture §9.2).
* Per-unlock limits chosen when unlocking: read-only, path scopes, allowed
  tools.

## Known gaps, accepted for v1

* No per-chat separation: while an app is unlocked, every chat and task on
  its account can use the computer. Claude.ai pools one MCP session across
  chats and the 2026-07-28 protocol removes `Mcp-Session-Id`, so there is
  nothing per chat to bind to (architecture §5).
* No protection against restoring an old copy of the database (for example to
  bring back a removed passkey). Fix: a monotonic counter in the keychain.
* No local approval on Linux (polkit) or Windows (Windows Hello).
* Windows overall: it builds, but tests assume POSIX and nothing is verified.
* Still to verify on real hardware: the Funnel client IP with live Claude
  traffic, and the Touch ID prompt.
