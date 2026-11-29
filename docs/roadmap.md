# Roadmap

## Next

### 1. OAuth for the connector, with a passkey as consent

**Why first.** Claude.ai's *Request headers* is a limited beta, so most owners
run in URL-only mode today: the secret path is then the only connector
credential. URL-only mode remains acceptable until OAuth lands.

**Sketch.** Session Gate becomes its own authorization server. It follows the
MCP authorization spec that Claude.ai implements (2025-06-18 / 2025-11-25):

* **Discovery.**
  - The MCP endpoint answers unauthenticated requests with
    `401` + `WWW-Authenticate: Bearer resource_metadata=…`. Today we answer 403
    precisely to *avoid* starting this flow.
  - It publishes protected resource metadata (RFC 9728) and authorization
    server metadata (RFC 8414).
* **Clients.**
  - Client ID Metadata Documents first (Claude's "published identity",
    its recommended default), Dynamic Client Registration as a fallback.
  - Redirect URIs are limited to `https://claude.ai/api/mcp/auth_callback`.
  - PKCE (S256) is required.
* **Consent = passkey.** The authorize page runs in whichever browser the owner
  uses Claude in. It shows which client is asking and requires a WebAuthn
  assertion bound to that authorization request. It reuses the approval page's
  RP ID, so on a desktop the phone's passkey works through the cross-device
  (hybrid / QR) flow. On macOS, Touch ID on the computer is an alternative.
* **Tokens.**
  - Access tokens are short-lived (about 1 h) and bound to the MCP resource.
  - Refresh tokens rotate, are stored hashed, and can be listed and revoked on
    the setup page.
  - Discovery, registration and token endpoints must answer within 10 s
    (refresh: 30 s), Claude's limits.
* **Unchanged.**
  - OAuth replaces only the connector key.
  - Every *session* still needs its own approval, and `session_token` stays.
  - The secret path stays as defence in depth.
* **Implementation.** go-sdk's `auth.RequireBearerToken` and `oauthex`
  helpers, with the tokens in the encrypted store.

### 2. Keychain through Security.framework (after signing)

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

### 3. Signed, notarised releases and an app bundle

* macOS: a `.app` with `LSUIElement`, Developer ID signing and notarisation.
  This is the prerequisite for item 2. It also gives the Touch ID prompt the
  app's name and lets macOS notifications show pending requests on the
  computer.
* Windows: Authenticode.
* Keep reproducibility checks on the unsigned binary.

## Later (from the original plan)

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
