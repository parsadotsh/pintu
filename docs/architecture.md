# Pintu: architecture

How Pintu works inside, what it protects against, and what it doesn't. Pintu
is new and has not been audited by anyone outside the project.

## 1. Goal and non-goals

A desktop app (one binary) that runs on the owner's computer and exposes a
remote MCP server to Claude.ai (custom connector) and other MCP clients. Pintu is **locked** until
the owner **unlocks** it for a connected app; only then can that app run
commands and read/write files. There is no server operated by us. The only
third party is Tailscale, for coordination and the Funnel relay.

The owner can unlock with:
- Touch ID on the computer, from the tray panel that opens by itself when
  Claude asks, or before Claude asks (on Linux, the login password or a
  fingerprint, in Pintu's window);
- a passkey, from the per-request link Claude shows in the chat (phone or
  computer), or from the phone page (made for the Home Screen);
- an authenticator code.

Web Push was tried and removed: it was unreliable (silent on iPhone,
needs a Home Screen install) and only opened the approval page anyway.

Non-goals for v1:
- sandboxing what an unlocked app can do;
- telling one chat from another: while an app is unlocked, every chat and
  task on that app's account can use the computer (§5);
- long-running/background commands;
- per-unlock capability limits.

An unlocked app has the same power as the owner's user account.

## 2. Components (all in one process)

```
 Claude.ai ──HTTPS:443──▶ Tailscale Funnel relay ──WireGuard──▶ tsnet (in-process)
 Phone with Tailscale (optional) ───────────tailnet──────────────▶   │ route: funnel | tailnet
                                                                    ▼
             ┌───────────────────────── HTTP router ─────────────────────────────┐
             │ /mcp/<mcp-secret>     MCP streamable HTTP (stateless, JSON)        │
             │                       IP allowlist → secret path → rate limit →    │
             │                       connector auth → app → unlocked? (per tool)  │
             │ /r/<request-id>       the page for one approval request (passkey)  │
             │ /app/<app-secret>/…   phone page: passkeys, requests, unlocks, log │
             │ /h/<token>            15-min link to the phone page (passkey)      │
             │ /assets/…             shared styles, fonts, scripts (public)       │
             │ /.well-known/…, /oauth/…  OAuth for the connector (oauth mode only) │
             │ anything else         404                                          │
             └────────────────────────────────────────────────────────────────────┘
                      │
             gate (unlocks per app, requests, expiry, first-wins, waiting for decisions)
             webauthn (passkeys)
             store: SQLite, every row AES-256-GCM sealed
             secrets: OS keychain (master key, Tailscale state key, connector key)

 Desktop (Wails): main window + tray panel, both served by the Wails asset
 server from package localui: no network listener. Setup, dashboard,
 settings; the panel shows requests (Touch ID unlock / deny), each app's
 unlock (Lock now), or Unlock for <app> while locked. The menu-bar icon is a
 door: closed while locked, open while any app is unlocked.
 Headless / no display: the same page on 127.0.0.1:<random>, one-time link.
```

| package     | responsibility | security-critical |
|-------------|----------------|-------------------|
| `gate`      | unlock requests, unlocks per app, idle/absolute expiry, locking, first approval wins | **yes** |
| `ratelimit` | token buckets, failure lockout with exponential backoff | **yes** |
| `totp`      | RFC 6238 with replay protection; persisted enrolment | **yes** |
| `store`     | encrypted record store on SQLite | **yes** |
| `secrets`   | keychain (zalando/go-keyring), plus file (development) and memory (test) backends | **yes** |
| `mcpserver` | MCP tools, HTTP auth chain, which app is calling | **yes** |
| `webapp`    | request page, phone page and their API, WebAuthn ceremonies | **yes** |
| `oauth`     | OAuth authorization server for the connector, consent page | **yes** |
| `localauth` | macOS LocalAuthentication via cgo | **yes** |
| `localui`   | Pintu's own page (window, tray panel, or loopback) | yes |
| `desktop`   | Wails shell: window, tray panel, menu-bar door, notifications, single instance, open at login | no |
| `tools`     | run_command / read_file / write_file | no: by design it has full power |
| `audit`     | append-only, encrypted activity log | no |
| `netx`      | tsnet + Funnel; local development listener | moderate |
| `icon`, `qrcode`, `human`, `app` | icons: the app icon (drawn by `scripts/appicon/peek.mjs`, embedded and resized) and the menu-bar door, closed or open, QR codes, durations, wiring | no |

The phone page is deliberately thin. It renders state and runs WebAuthn
ceremonies. Every decision is made in Go: whether a request can be approved,
whether an assertion is valid, whether an app is unlocked.

### 2.1 How Pintu goes online

Three routes, chosen in setup ("Other ways to go online…") or Settings →
Network, and switched live (`netx.Switch`):

| route | how | trade-offs |
|-------|-----|------------|
| **Tailscale Funnel** (default) | built in (tsnet); `<name>.<tailnet>.ts.net` | TLS ends on this computer; Tailscale only relays encrypted bytes |
| **Your own URL** | Pintu listens on `127.0.0.1:<port>`; the owner's tunnel or reverse proxy (Caddy, zrok, frp, their own cloudflared…) forwards to it | encryption and limits are whatever the owner's setup gives |
| **Cloudflare Tunnel** | Pintu runs `cloudflared tunnel run` with the owner's tunnel token (stored with the other secrets) and restarts it if it stops | Cloudflare terminates TLS (it can read the traffic); requests end after 100 s |

* **Reachability check.** For the last two, Pintu proves the public URL
  reaches *this* process: it asks `https://<url>/.well-known/pintu-probe/
  <one-time nonce>`, which only it can answer. Failures are told apart
  (DNS, nothing listening, certificate, a proxy error, something else
  answering such as a warning page) and explained. It checks again every 5
  minutes (30 s while failing). A new address, or a tunnel that just
  connected, gets 30 s to settle before a failed check counts (checks are
  retried every 2 s meanwhile): Cloudflare's edge answers 530 for a few
  seconds after a new tunnel connects. One failed check while online is
  retried quietly too, so a blip doesn't show as offline.
* **cloudflared** gets its token in the environment (`TUNNEL_TOKEN`), not on
  the command line, so other users' `ps` can't see it, and the token is
  redacted from the tunnel log. When Cloudflare refuses the token
  (`Unauthorized: …`, a wrong secret or a deleted tunnel), cloudflared would
  retry forever; Pintu stops it and says so.
* **Host check.** On a loopback listener (both of these routes), a request
  must be addressed to `localhost` or to Pintu's own public host: a tunnel
  on this computer forwards the public name, a web page that rebinds some
  other name to 127.0.0.1 can't use it. (The MCP SDK's own check refuses
  every forwarded request, so Pintu does it instead.)
* **The address must be HTTPS, a host name, and the root** (no path; Pintu
  serves OAuth discovery at the root, and WebAuthn needs a host name).
* **Cloudflare's 100 s limit** (seen from the `cf-ray` header, or the route):
  commands are then capped at 90 s; a command cut by the cap tells Claude
  why and to run long work in the background.
* **Client address.** Behind a proxy on this computer, the client address
  comes from `CF-Connecting-IP` or the last `X-Forwarded-For` hop, trusted
  only from loopback.
* **Moving.** Passkeys are bound to the address, and Claude's connector URL
  contains it. When the network is ready at a new address, Pintu locks every
  app, disconnects Claude and removes the passkeys (the owner confirmed
  this in a dialog before moving). Touch ID, the authenticator and MCP
  servers are unaffected. The Tailscale sign-in is kept, so moving back is
  quick.

## 3. Trust model

| actor | trusted for | not trusted for |
|-------|-------------|-----------------|
| Owner at the computer | everything (setup, enrolment) | — |
| Owner's passkeys (phone or computer) | approving, unlocking and locking, reading the activity log | — |
| Owner's authenticator app | unlocking (code passed through Claude) | — |
| Claude.ai (connector) | calling tools **while the owner has unlocked it**, from any chat or task on that account (§5) | unlocking on its own |
| Anthropic infrastructure | carrying tool calls | — |
| Tailscale | routing; issuing the ts.net certificate; asserting the Funnel client IP | reading traffic |
| Internet | nothing | everything |
| Other processes running as the owner | **out of scope** (see §10) | — |

Anthropic's infrastructure sees the connector key or OAuth tokens, TOTP codes
and all tool input/output. Tailscale can't read traffic: Funnel relays TCP and
TLS terminates inside our process.

## 4. MCP request path

The cheapest and least revealing checks run first:

1. **Source IP.** This is `ipn.FunnelConn.Src` in Funnel mode, or `RemoteAddr` in
   local mode. With the allowlist on, an address outside it gets 404.
2. **Secret path** `/mcp/<256 random bits>`. A mismatch gets 404 (constant-time
   compare). ts.net host names are public through Certificate Transparency
   logs, so the path is what keeps scanners out.
3. **Rate limits.** 5 req/s per source IP (burst 40) and 20 req/s overall,
   otherwise 429.
4. **Connector authentication**, depending on the mode (§4.1): an OAuth
   access token, a static key, or nothing beyond the path. This also says
   which app is calling: the grant behind the verified access token, or, in
   `key` and `url` modes, the one app every client shares, `connector`.
   - Failures count towards a lockout per IP and globally (10 in 10 min, then
     1 min, doubling up to 1 h).
5. **MCP**, through the official go-sdk with
   `StreamableHTTPHandler{Stateless, JSONResponse}`. Nothing depends on
   `Mcp-Session-Id`: Claude.ai pools one MCP session across all of a user's
   chats ([claude-ai-mcp#539](https://github.com/anthropics/claude-ai-mcp/issues/539)),
   and the [2026-07-28 protocol](https://modelcontextprotocol.io/specification/2026-07-28/changelog)
   removes it.
6. **Unlocked?** Every tool except `unlock` and `lock` checks that the calling
   app is unlocked (`Gate.Authorize`), which also counts as use. There is no
   token to guess, so nothing here counts towards a lockout.

The verified source IP and app reach tool handlers in internal headers
(`X-Pintu-Source`, `X-Pintu-App`, `X-Pintu-App-Name`). Client-supplied values
are removed first, so a client can't spoof its address or claim to be
another app (tested).

The MCP endpoint also answers devices on the owner's tailnet, with the same
checks. With the IP allowlist on, tailnet addresses (100.64.0.0/10) are not in
it and get 404.

### 4.1 Connector authentication

The secret path is always required. On top of it, the owner picks one mode
in Settings → Claude → Advanced (changing it asks for Touch ID):

* **`oauth` (default).** Claude signs in with OAuth, and the owner consents
  once with a passkey or Touch ID. See §4.2.
* **`key`, for quick testing.** A static `Authorization: Bearer <key>` or
  `X-API-Key` header. Claude.ai's *Request headers* are a beta for a limited
  set of organisations (checked Nov 2026). A missing or wrong key gets **403**
  rather than 401, so that Claude.ai doesn't start an OAuth sign-in that can't
  succeed.
* **`url`.** The 256-bit secret path is the only connector credential.

In `oauth` mode each connection is its own app. In `key` and `url` modes
there is no sign-in, so every client shares one app, `connector` (shown as
"Claude"): whoever has the URL (and the key) shares its unlock.

*Replace URL and key* (Settings) does four things, without a restart:
- creates a new secret path and key;
- locks every app and denies waiting unlock requests;
- signs out every OAuth connection;
- cancels pending connection requests.

Whatever the mode, **Pintu stays locked until the owner unlocks it** (§5).

### 4.2 OAuth (`internal/oauth`)

Pintu is its own OAuth 2.1 authorization server, following the MCP
authorization spec.

* **Discovery.**
  - In `oauth` mode, an MCP request without a token gets `401` plus
    `WWW-Authenticate: Bearer resource_metadata="…", scope="mcp"`. This is
    not counted as a failure: it is how Claude learns to sign in.
  - Protected resource metadata (RFC 9728) is served **only** at
    `/.well-known/oauth-protected-resource/mcp/<secret>`.
  - Authorization server metadata (RFC 8414) is at
    `/.well-known/oauth-authorization-server`, with endpoints under `/oauth/`.
* **Where things live.** The issuer is the origin root, which the older MCP
  spec and most clients expect. So the OAuth endpoints are discoverable (see
  §10), while the MCP endpoint stays behind its secret path. In `key` and `url`
  modes every OAuth path answers 404.
* **Clients.**
  - Client ID Metadata Documents come first, then DCR (RFC 7591).
  - Metadata documents may come from any public host, so clients other than
    Claude can connect. The fetch is HTTPS only, takes at
    most 5 s and 64 KB, follows no redirects, and refuses private or loopback
    addresses at connect time.
  - Fetched documents are cached for 10 minutes. The document's `client_id`
    must equal its URL.
  - DCR registers public clients, or confidential ones with a hashed secret.
    It is rate limited, and at most 50 clients are stored.
  - Redirect URIs must be `https://`, or `http://` on loopback (for apps on
    the owner's computer), with no user info or fragment. The request is
    matched exactly against the client's registered URIs, and the consent
    page, window and panel show the host the code goes back to.
* **Authorization.**
  - The flow is the authorization code flow with **PKCE S256** (required; no
    other method is accepted) and the resource parameter (RFC 8707), which
    must equal the MCP URL if sent.
  - An unknown client or redirect URI gets an error page and is never
    redirected.
  - At most 5 connection requests can be pending, and they expire after
    10 minutes. Responses carry `iss` (RFC 9207).
* **Consent.**
  - Each connection request gets a verification code. The owner approves it
    in one of two ways:
    1. **On the consent page, with a passkey.** The WebAuthn assertion is bound
       to the request (action `authorize`). On a computer, the phone's passkey
       works through the browser's cross-device flow.
    2. **With Touch ID on the computer**, in Pintu: inline in setup step 2,
       in the tray panel, or on the dashboard.
       The consent page only waits and polls; it never triggers the prompt
       itself, so a stranger's browser can't make Touch ID prompts appear on
       the owner's Mac.
  - The first decision wins, as for unlock requests (§6.0), and the browser
    is sent back to Claude.
  - **Re-adding the connector** in Claude makes a new connection and leaves
    the old one behind: Claude doesn't revoke it (tested; Pintu offers
    RFC 7009 revocation). So a connection request from an app that is
    connected already offers **Replace existing Claude connection**,
    checked by default (consent page, window, menu bar; the choice is kept
    on the request, so every surface shows the same). Approving then revokes
    the app's earlier connections once the new one is made. Unchecked, both
    stay (a second Claude account). Elsewhere (menu bar, phone, window) an
    app is listed once, by name alone ("Claude"), as the connection it used
    last; Settings lists every connection with its domain and *Last used*.
* **Tokens.**
  - Authorization codes are single use and last 60 s. Replaying a code
    revokes the connection it created.
  - Access tokens (`sga_…`) are opaque, last 1 h, are kept **in memory only**,
    and are bound to the MCP URL.
  - Refresh tokens (`sgr_…`) rotate on every use and are stored only as
    SHA-256 hashes.
  - **Reusing an old refresh token revokes the connection.** The one exception
    is a single retry within 60 s, which covers a lost response.
  - A connection expires after 30 days unused, or 90 days after consent
    (`oauth` in `config.json`).
  - Revocation (RFC 7009) is supported. Settings lists connected apps,
    and each can be disconnected.
* **Apps.** Each connection (grant) is an app: its id is what Pintu unlocks,
  and its client name ("Claude") is what the owner sees. Every MCP request's
  verified access token says which grant it comes from. Connecting unlocks
  nothing: a new connection stays locked until the owner unlocks it (§5).

## 5. Unlocks (`internal/gate`)

Pintu is locked until the owner unlocks it for an app: an OAuth connection,
or the shared `connector` app in `key` and `url` modes (§4.1, §4.2). An
unlock covers every request that app makes, in all of its chats, until it
locks. (In the code an unlock is still called a session: `gate.Session`,
ids `ses_…`.)

```
           approve (passkey | TOTP | Touch ID)        claim
 PENDING ────────────────────────────────────▶ APPROVED ──────▶ CLAIMED (the app is unlocked)
    │  deny / 10 min                              │ 10 min
    ▼                                             ▼
 DENIED / EXPIRED                               EXPIRED

 unlock(totp_code) ──────── valid code ────────▶ UNLOCKED directly (no request)
 owner: Touch ID or passkey ───────────────────▶ UNLOCKED directly (no request)

 UNLOCKED ── idle window | 8 h | owner locks | lock() ──▶ LOCKED
```

* **Per app, not per chat.** Pintu used to give each chat a session token.
  That promised a per-chat isolation it couldn't keep: other chats on the
  account could read the token. Nor is there a per-chat signal to bind to
  instead: Claude.ai pools one MCP session across all of a user's chats, and
  the 2026-07-28 protocol removes `Mcp-Session-Id` (§4). So Pintu doesn't
  pretend: **while an app is unlocked, any chat or task on that app's account
  can use the computer.** What protects the owner is that Pintu is locked by
  default; that unlocking needs the owner (Touch ID, a passkey or an
  authenticator code); that unlocks are per app; short idle windows; the open
  door in the menu bar and the "resumed" notice (§7); and the activity log
  (§9.1).
* **`unlock(reason)`**, while the app is locked, creates a pending request
  that belongs to that app. It has a random 128-bit id and a **verification
  code** such as `K7Q-4MZ`, shown by Claude and by every approval surface.
  - With a passkey registered, the reply includes the **unlock link**
    `https://<host>/r/<request id>`: a page for that one request (§6.1).
  - The reply tells Claude which unlock methods are actually set up, to
    answer with the link (as a Markdown link) and the code, and to **stop**:
    no more tools until the user says they've unlocked. Claude.ai's voice
    mode leaves links out of what it says while it works (and shows them
    when it answers), and the user can't see tool results; waiting in the
    same turn meant the link never reached them (tested on iOS, Nov 2026).
    An inline MCP App card was tried too: it showed, but voice mode can't
    call a tool that has one and handed every task to a background agent.
  - If nothing is set up (no passkey, no TOTP, no Touch ID), no request is
    created, and Claude is told to ask the user to finish setup.
  - If the app is already unlocked, `unlock` says so (with its idle window
    and the time left) and creates no request.
* **Continuing.** The first `unlock` already gives the chat its
  `pintu_chat` (reserved: it becomes a chat only if the unlock succeeds).
  When the user says they've unlocked, Claude simply carries on: approving
  unlocks the app, so its next call works. There is no second call. A call
  made too early ("done" before approving) is refused with the waiting
  request's code and link again, and "don't call unlock again", so Claude
  doesn't start a second request. `unlock(request_id)` still works (it
  returns at once once approved, else waits up to 10 seconds and says
  "still waiting"); kept short because Claude.ai moves a tool call that runs
  longer than about 12 s to the background, which in voice mode breaks the
  conversation.
* **A request belongs to its app.** Another app that passes the
  `request_id` gets "unknown request_id": it can't wait on the request or
  claim it (tested).
* **Approval** unlocks the app right away (`Gate.Approve` claims the
  request). The chat that asked becomes a chat then, and the unlock goes in
  the activity log (`Gate.OnClaimed`). If the app was unlocked another way
  while the request waited (say, from the menu bar), the request joins that
  unlock. If the unlock can't be started (the store failed), the request
  stays approved: a claim retries, within 10 minutes. Claiming again returns
  the same unlock while it lasts; once it has locked, Claude is told to ask
  again.
* **Unlocking directly.** The owner can unlock an app without a request: in
  Pintu's window or the tray panel with Touch ID (`POST /api/unlock`, §6.3),
  or on the phone page with a passkey (action `unlock_app`, §6.1). An
  authenticator code given up front does the same (§6.2). If the app is
  unlocked already, its unlock is renewed with the new idle window.
* **No tokens.** Nothing secret is handed to Claude, and tools take no token.
  The gate keeps one unlock per app, and each request's verified app (§4)
  picks it.
* **Chats (`internal/chats`).** So that the activity log can be read per
  chat, each chat gets an ID from `unlock` (`pintu_chat`, like `c7kq2m4xb`)
  and passes it on every other tool call; the log records it. A chat that
  calls `unlock` while its app is already unlocked gets its ID at once, with
  no request, no log entry and no notification. The ID is a **label, not a
  key**: it grants nothing, and access stays per app. Pintu refuses IDs it
  never gave out and IDs that belong to another app (so made-up IDs don't
  create phantom chats, and one app can't file calls under another's
  chats), with a reply telling Claude to call `unlock` for its ID. While
  the app is locked, "locked" is what Claude hears, ID or not. A chat keeps
  its ID across locks and unlocks; IDs survive restarts and are forgotten
  after a week unused. The title is the reason the chat gave when it first
  asked. This follows the 2026-07-28 MCP spec's advice for cross-call state:
  a server-minted handle passed as an ordinary tool argument.
* **Expiry.** An unlock locks after an **idle window** chosen when unlocking,
  one of two choices: **5 or 15 minutes** by default, each adjustable from
  1 to 999 minutes in Settings (`idle_presets` in `config.json`). Every
  surface starts on the first choice, for every new request and every new
  unlock; a choice never carries over. Every allowed tool call restarts the
  window; an unlock with an authenticator code gets the first choice. It
  also locks **8 h** after it started, whatever the use
  (`max_session_lifetime`), or after its idle window if the owner chose a
  longer one (it never says "10 hours idle, 8 hours at most"). `last_used` is written to the database at most
  every 30 s. After a crash an unlock can only look *more* idle, never less.
* **Locking.** Besides expiry, the owner can lock one app or all of them from
  Pintu's window, the tray panel or the phone page, or with *Lock now* on a
  "resumed" notice (§7). Claude can call `lock`, which locks only its own
  app.
  - Locks are remembered per app for 24 h with their reason ("locked after
    being idle", "reached its maximum unlock time", "locked by the owner",
    …), so a later call can be told why (`gate.LockedError`). Today Claude's
    refusal says only that Pintu is locked for that app and to call `unlock`.
  - Unlocks survive a restart; one that ran out meanwhile ends as "locked
    while Pintu was not running". Records from before unlocks were per app
    (with no app) are dropped at start. Pending requests don't survive.
* **Limits.**
  - At most 3 requests can be pending at once, across all apps.
  - New requests are limited to a burst of 5, then 10 per hour.
  - Unlocks with a code given up front are not limited by these; only the
    TOTP lockout applies.
* **Fail closed.** If a new unlock can't be persisted, the app stays locked.

## 6. Approval methods

### 6.0 All methods at once, first one wins

Passkeys, the TOTP secret and Touch ID are enrolled and stored
independently, so any combination can be active.
- Approval is one atomic pending → approved transition in the gate. Whichever
  method acts first wins.
- Every later attempt (another phone, a TOTP code, the Touch ID prompt) gets
  "Request K7Q-4MZ was already approved *with Touch ID*" rather than an error.
  Open pages and the tray panel follow along (they poll) and say so.
- An open Touch ID prompt is dismissed (`LAContext invalidate`) as soon as
  another method approves or denies the request.
- A TOTP code sent with a `request_id` that is already approved is ignored, and
  the claim goes ahead.

### 6.1 Passkeys: the request link, the phone page

* **Enrolment.** Pintu mints a single-use link
  `https://<host>/app/<app-secret>/#enroll=<token>` and either opens it in the
  default browser ("Create a passkey on this Mac": the passkey is made with
  Touch ID and syncs through iCloud Keychain or a password manager) or shows
  it as a QR code for a phone.
  - The token is in the fragment, so it is never sent in requests or logs.
  - It is single use and expires after 15 min. It is bound to the WebAuthn
    ceremony and consumed when that finishes.
  - The first passkey needs no Touch ID (it is part of first-run setup);
    adding another asks for it.
* **The request link** `/r/<request id>` (what Claude shows) serves a page
  for that one request: the app, code, reason, the idle window (the two
  choices, §5), *Unlock with passkey*, *Deny*.
  - It never reveals the app's secret path, and never signs in to the phone
    page, except right after a passkey approval when the owner asks to (the
    Home Screen offer, below).
  - Knowing the id (128 random bits) lets you see and deny the request, as
    before; approving needs a passkey assertion bound to that request.
  - "No passkey on this device?" shows the other ways: a QR code of the same
    link for a phone (from a computer only), and Touch ID on the Mac.
* **The phone page** `/app/<app-secret>/` (bookmark or Home Screen) opens
  with a passkey (action `sign_in`; this unlocks nothing) and shows waiting
  requests, each connected app with *Unlock for <app>* (another passkey
  assertion, action `unlock_app`, with the idle window) or *Lock now*, *Lock
  all*, and the activity log. An app with a request waiting unlocks from
  that request's card (one button, one idle choice), not from the door.
* **Getting the phone page onto a phone** (`webapp/home.go`). Its address is
  a secret and never goes in a chat. Three ways lead to it:
  - **`/h/<token>`**, a link that lasts 15 minutes, from Claude (the
    `phone_link` tool, which works while locked) or from Settings → Ways to
    unlock → *Pintu on your phone* (a QR code; no Touch ID, since the link
    adds nothing). On a phone it asks for the passkey (action `sign_in`,
    bound to that link), then opens the phone page signed in, with the Home
    Screen steps (`#home`). On a computer it shows itself as a QR code for
    the phone. It can be opened again while it lasts (a link tapped in the
    Claude app opens in that app's browser first, then in Safari, the only
    place a page can be added to the Home Screen). An old or shared chat
    holds a dead link.
  - **The Home Screen offer**: after approving on the request page on a
    phone, while no phone runs Pintu from its Home Screen, the page offers
    *Show me how*. The approval's response carries a handoff (single use, 10
    minutes, bound to that request) that the page trades for the phone
    page's address and a sign-in, so there's no second passkey. *Not now*
    hides it on that phone for 30 days.
  - **Adding a passkey on the phone** (*Connect a phone*) lands on the phone
    page, with the same steps.
  - Neither link ever adds a passkey: enrolment links come only from Pintu's
    window (a connected app that could make one could register its own
    passkey and unlock whenever it liked).
  - iPhone can't add a page to the Home Screen from a button, so the page
    shows the steps (Share → Add to Home Screen); Android Chrome's own
    install prompt is used when it offers one. Home Screen apps keep their
    own storage, so the first launch signs in once.
  - Opened from the Home Screen (`display-mode: standalone`), the page says
    so (`X-Pintu-Home`), and its sign-in is marked. While one is signed in,
    Claude's unlock reply mentions it first ("from Pintu on their phone's
    Home Screen"), and the request page stops offering it.
* **WebAuthn settings.**
  - RP ID is the Funnel host name; the user name is the computer's name.
  - User verification is **required** (checked server-side via the UV flag).
  - Resident key is preferred; attestation is none.
  - A sign-counter regression is rejected.
* **Action binding.** Each assertion is bound to its action. The challenge is
  `SHA-256(nonce ‖ action ‖ target)`, where the action is `approve` (target:
  the request id), `sign_in` (opening the phone page), `unlock_app` (target:
  the app id), or `authorize` (OAuth consent). Ceremonies are server-side,
  single use and expire after 2 min. A signature made for request B is
  rejected for request A (tested).
* **UI token** (phone page only). Signing in, and also an approval or an
  unlock from the phone page, returns a token: the sign-in on that device.
  It only shows things and locks (unlocking always asks for the passkey), so
  it lasts like an app's sign-in: 30 days unused, 90 at most, kept across
  restarts (hashed); removing a passkey signs out every device.
  - It is kept in localStorage and sent as `Authorization: Bearer`. There are
    no cookies, so no CSRF.
  - There are no CORS headers. `http.CrossOriginProtection` rejects cross-site
    POSTs.
* **Deny** needs only the request id. Denying is the safe direction.
* **Exposure.** `approval_page` in `config.json`:
  - `public` (default): reachable from anywhere, behind the secret path.
  - `tailnet`: requests that arrive over Funnel get 404 (`/r/`, `/h/` and `/app/`),
    so only devices on the owner's tailnet can reach them. `/assets/` stays
    public because the OAuth consent page uses it.
  - Every connection is tagged `funnel` or `tailnet` (`clientip.Route`).
  - The host name, and therefore the passkey RP ID, is the same either way.
* **Headers.** A strict CSP (no inline script or style), `Referrer-Policy:
  no-referrer` (the secret path never leaks), and `frame-ancestors 'none'`.

### 6.2 Authenticator app (TOTP)

* RFC 6238: SHA-1, 30 s steps, 6 digits.
* **Window.** The current and the previous step are accepted, which covers
  saying the code aloud. Future steps are never accepted.
* **Replay.** The last accepted step is persisted, and steps at or before it
  are rejected, including across restarts.
* **Pre-emptive codes.** `unlock(totp_code=…)` without a `request_id`
  unlocks the app immediately, with the default idle window: there is no
  request. This suits a voice chat: "unlock my laptop, 603501".
  - A wrong code returns an error. It does not quietly create a request;
    Claude is told it may call `unlock` without a code instead.
* **Code for a pending request.** `unlock(request_id, totp_code)`. After 3
  wrong codes the request is cancelled.
* **Brute force.** A global lockout applies after 5 failures in 15 min. It lasts
  5 min, doubling up to 24 h. The other approval methods keep working.
* **Enrolment** is in Settings (behind Touch ID). It is confirmed with a
  current code before it replaces an existing secret.
* The code transits Anthropic's systems. That is acceptable because it is
  short-lived and single use.

### 6.3 Touch ID on the computer

When a request arrives and Pintu's window isn't in front, the **tray panel**
opens by itself under the menu-bar icon: the app, reason, code, the idle
window (the two choices), *Unlock with Touch ID*, *Deny*. It is a
non-activating panel (an `NSPanel`): it never takes the keyboard from the app
in use, has no default button, and closes once the request is decided
anywhere. Requests also show on the dashboard. Approval calls `LAContext
evaluatePolicy:LAPolicyDeviceOwnerAuthentication` (Touch ID, Apple Watch or
the account password); the prompt is dismissed if another method decides
first.

Opened from the menu bar, the panel says *Locked* and offers *Unlock for
<app>* for each connected app, so the owner can unlock before Claude asks
(`POST /api/unlock`, Touch ID, no request). While apps are unlocked, it lists
each with its idle time left and *Lock now* (and *Lock all* when there are
several).

The same check protects these actions in Pintu's window:
- unlocking an app directly (window or panel);
- adding a second (or later) passkey;
- revealing the connector key;
- changing how Claude signs in;
- replacing the URL and key;
- setting up or removing TOTP;
- removing a passkey;
- erasing Pintu.

There is no local approval on Linux or Windows yet (Windows Hello is next).
There, the passkey step comes before *Connect Claude* in setup, the panel
offers *Unlock in browser* (the request link), unlocking directly is done
from the phone page, and setup actions rely on the window's own access
control.

## 7. Pintu's window (desktop app)

* **Desktop:** a Wails v3 app. The main window and the tray panel load
  Pintu's page from the Wails asset server, which calls the page's handler in
  process: there is **no network listener**, so no launch link or cookie is
  needed. Single instance per data folder; closing the window hides it;
  quitting asks first while an app is unlocked (Claude can't reach a closed
  Pintu). "Open at login" is turned on when setup completes (never for test
  or development instances), with a switch in Settings.
* **The menu-bar icon** is a door (`internal/icon`): closed while Pintu is
  locked, open (the same door in perspective) while any app is unlocked.
* **"Claude resumed."** When an unlocked app calls a tool again after 5
  minutes or more without one (`mcpserver.ResumeAfter`), Pintu shows a native
  notification ("Claude resumed", "After 8 minutes idle: Ran git status")
  with *Lock now*; clicking it opens that unlock in Pintu. macOS
  asks for permission at the first unlock. On macOS, notifications need an app
  bundle (a bare binary has no bundle identifier): the `.app` that
  `scripts/build.sh` makes.
* **Headless or no display:** the same page on `127.0.0.1` on a random port.
  - A **one-time launch link** (printed) sets an `HttpOnly; SameSite=Strict`
    cookie. The link expires after 2 min and stops working once used.
  - `Host` must be `127.0.0.1:<port>` or `localhost:<port>` (DNS rebinding).
* In both, POSTs are protected with `CrossOriginProtection` and the strict CSP
  applies. The desktop-only API (`/api/desktop/…`: open a link in the default
  browser, copy, open at login, panel size, quit) exists only in the window.

First run walks through: **Go online** (Tailscale sign-in; then a checklist of
MagicDNS, HTTPS certificates and Funnel, all checked at once, with Tailscale's
one-click enable link from `QueryFeature("funnel")` and a manual fallback),
**Connect Claude** (URL, a sketch of Claude's dialog; the connection request
appears inline with Touch ID approve), and an optional **passkey**. Then the
dashboard (requests, connected apps and their unlocks, activity) and Settings
(Claude, ways to approve, network, Erase Pintu).

**Erase Pintu** (Settings, or `pintu reset`) signs the machine out of
Tailscale (which removes it from the tailnet), deletes Pintu's files in the
data folder and its keychain items, and restarts into first run.

### 7.1 Updates (`internal/update`)

* **Finding one.** Once a day (a switch in Settings), and on *Check now*, Pintu
  asks GitHub which release is the latest. It sends nothing about itself
  beyond the request. Only a higher version counts, never an older one.
* **Trusting it.** Each release carries the build record that GitHub Actions
  signed through Sigstore. Pintu accepts it only if it was signed by this
  repository's `release.yml`, running for that version's tag, and is in
  Sigstore's public log; the file must have the hash in the record. Sigstore's
  own keys come through TUF and are kept in the data folder (`sigstore`).
* **Signed the same.** The downloaded app must also be intact and signed with
  Pintu's certificate (`internal/update/signing.pem`), or it is removed again
  before anything is replaced. The certificate is self-signed: it doesn't get
  Pintu past Gatekeeper, but macOS keeps privacy permissions for "this
  identifier, signed with this certificate", so they outlive updates. Ad hoc
  signatures (0.1.0) name one exact build, and lose them each time. The
  key is a secret of the `release` environment on GitHub: only the signing job
  of a tag's run can read it, after the owner approves that run. Stolen, it
  would let other software pass for Pintu to macOS on a Mac it already runs on,
  but not reach anyone as an update, which needs the build record too. Lost,
  a new certificate means installing the next version by hand and allowing
  everything again.
* **Installing it.** Only when the owner says so. Wails's updater downloads
  the file and starts a helper (the same program) that waits for Pintu to
  quit, puts the new app in the old one's place, checks its signature, and
  opens it. If a step fails, the old app is put back. A version that
  installs but doesn't start couldn't update itself again, so the app is
  started before it is released (by CircleCI, also signed with a throwaway
  key), and the released one again afterwards, by GitHub.
* **Afterwards.** Pintu says that it was updated, or that it wasn't. If it
  finds itself signed differently from last time (after 0.1.0, or between the
  release and a build of one's own), macOS's old entries look switched on but no
  longer count, so Pintu clears them and asks again.
* **Not** in development builds, with `--data-dir`, or headless. When Pintu
  can't replace itself (it was opened from Downloads, or its folder is
  read-only) it says why and offers the download.

## 8. Storage

* **Database.** SQLite via `modernc.org/sqlite`, which is pure Go and keeps
  builds reproducible. Tables: `meta`, `records(kind,id,data)`, `audit(seq,data)`
  and `tsstate(id,data)`. The database file is mode 0600, in a 0700 folder.
* **Sealing.** Each `data` value is `0x01 ‖ nonce ‖ AES-256-GCM(key, plaintext, aad)`,
  where `aad = table ‖ kind ‖ id` (the sequence number for audit rows).
  - Moving, renumbering or editing a sealed value is detected (tested).
  - A sealed check value detects a wrong key.
  - If the database exists but its key is missing, startup **stops**; it never
    silently re-keys.
  - What still leaks: row counts, record kinds, random ids, file size.
* **Tailscale state** (node keys) goes through a custom `ipn.StateStore`
  sealed with the separate Tailscale state key. tsnet still writes its TLS
  certificate/key and log buffers under `<data>/tailscale/` in plaintext,
  mode 0700.
* **OAuth.** Connections (grants) store refresh-token hashes; DCR clients
  store secret hashes. Both are sealed rows. Access tokens, authorization
  codes and pending connection requests live in memory only.
* **Unlocks** are sealed rows too (kind `session`: the app, reason, method,
  idle window and times). Unlock requests live in memory only.
* **Keychain items** use the service `Pintu`. A non-default `--data-dir`
  gets its own `Pintu (<hash>)`, so development runs never touch the
  real items. The items are `master-key`, `tailscale-state-key` and
  `connector-key`. Pintu was first called Session Gate: an installation from
  then keeps its folder, file names and keychain items (`session-gate`).
* **Tailscale log upload** (`log.tailscale.com`) is **off** unless
  `tailscale_log_upload` is set (`logtail.Disable()`).

## 9. Tools (v1)

| tool | notes |
|------|-------|
| `unlock(reason?, totp_code?, request_id?, pintu_chat?)` | see §5 and §6; returns the chat's `pintu_chat` |
| `lock(pintu_chat?)` | locks Pintu for the calling app |
| `run_command(pintu_chat, command, cwd?, timeout_seconds?)` | Runs in the login shell (`$SHELL -l -c`) with stdin from /dev/null. Has its own process group, killed on timeout (grandchildren too, tested). Sets `PAGER=cat` and `GIT_TERMINAL_PROMPT=0`. Default timeout 60 s, max 220 s: Claude.ai allows 240 s per call. **No output is lost**; see §9.1. |
| `read_file(pintu_chat, path, offset?, max_bytes?, max_size?, crop?)` | Returns UTF-8, or base64 for binary. Never splits a UTF-8 sequence. Returns at most 100 KB per call, with an offset to continue from. An image (PNG, JPEG, GIF, WebP, BMP, TIFF; HEIC via `sips`) comes back as image content: scaled to 1568 px on the long side (`max_size` up to 8000), or a `crop` region at full resolution, as JPEG (PNG if transparent) of at most 1 MB, with a line giving the original size and the scale. |
| `screenshot(pintu_chat, app?, window_title?, window_id?, display?, cursor?, max_size?, crop?, list_windows?)` | macOS. A display (the main one by default), an app's frontmost window, or a window by id, via `screencapture`; returned like an image from `read_file`. `list_windows` lists the windows on screen instead. Needs Screen Recording (Settings → Permissions); without it, Claude is told how to ask for it. |
| `write_file(pintu_chat, path, content, encoding?, mode?, create_dirs?)` | `overwrite` is atomic (temporary file, then rename) and keeps permissions and symlinks. Also `append` and `create`. Up to 2 MB. |

While Pintu is locked for the calling app, every tool but `unlock` and
`lock` is refused with "Pintu is locked for Claude. Call unlock with a short
reason…". The server's MCP instructions say the same: no token is needed,
call `unlock` when locked, answer with the link and code and stop, call
`lock` only when the user asks (idle auto-lock does the rest, so a follow-up
needs no new unlock), and say which commands ran and which files were read
or changed.

Results are plain text (no duplicated structured JSON), to stay under
Claude.ai's limit of about 150k characters.

### 9.1 Command output

* **Inline.** Each stream (stdout, stderr) returns its first and last 20 KB
  inline, never splitting a UTF-8 sequence. The bytes in between are replaced
  by a marker saying how many were left out.
* **Saved to a file.** Once a stream no longer fits inline, the *whole* stream
  is written to `<data>/command-output/<unlock id>-<time>-<random>.<stream>.txt`.
  - The file is mode 0600 in a 0700 folder.
  - The result gives its path, so Claude can page through it with `read_file`
    or search it with `run_command` (`grep -n`, `sed -n`, `tail`).
  - Small outputs never touch the disk.
* **Expiry.** Saved output may contain secrets. It is deleted when its unlock
  ends (any reason), and at the latest after `output_retention` (24 h). At
  startup and every 5 minutes, files of unlocks that no longer exist are
  removed. Only files matching the naming pattern are ever deleted.
* **Not encrypted at rest**, so the normal tools can read and grep it. It is
  protected only by file permissions and the short lifetime.
* **Disk protection.** Each saved stream stops at `max_saved_output_bytes`
  (1 GiB). The result then says so, and the inline tail still shows the real
  end of the output.
* If a file can't be written (disk full, permissions), the command still
  succeeds and the result explains what is missing.

Every call is written to the activity log, including rejected calls and
authentication failures. An entry has:
- time, tool, unlock id and source IP; a call refused while locked says what
  it tried and for which app ("Ran git status (refused: Pintu was locked for
  Claude)");
- the command and working directory, or the file path; for writes, the size
  and SHA-256;
- the outcome (exit code) and duration.

Output content is not logged. The newest 50,000 entries are kept.

### 9.2 The owner's own MCP servers (`internal/router`)

Pintu can offer the tools of the owner's local MCP servers (a Discord
bridge, Paseo, a notes app) through its one connector, behind the same
lock. Pintu is each server's MCP client:

* **stdio servers** are commands Pintu starts: found on the login shell's
  PATH (an app opened from Finder only has `/usr/bin:/bin`), with their env
  vars, in their own process group (stopping one stops what it started).
  Their stderr is kept (last 200 lines) for the Tools page's log.
* **HTTP servers** must be on this computer (`localhost`); streamable HTTP,
  with SSE as a fallback.
* **Adding:** paste a command, an `mcpServers` JSON block or a URL; or import
  from Claude Desktop, Claude Code (user-level servers) and Cursor. Their
  configs are only read. Every server is started and its tools listed before
  it's saved ("Save anyway" keeps one that fails).
* **Names Claude sees:** a tool keeps its own name unless Pintu or an
  earlier server has it; then it is `<server>__<tool>`. Names are given out
  over every tool a server last listed (kept in its config), whether the
  tool or server is on or not, so switching something off never renames
  anything else. Titles are `<Server>: <Tool>`; the server's annotations
  (read-only, destructive) are kept, so Claude's per-tool "Always allow"
  works.
* **Calls:** a routed tool keeps the server's own input schema, plus a
  required `pintu_chat` (§5; namespaced, so it can't clash with a tool's own
  `chat_id` and the like) and a line in the description ("…through Pintu
  (it must be unlocked)"). Pintu checks that the calling app is unlocked and
  the chat's ID, as for its own tools, then forwards the arguments without
  `pintu_chat`. A server that has stopped
  keeps its tools listed and is restarted once on the next call; if that
  fails, Claude gets a plain error that names the server.
* **Audit:** each call is logged with the server, the tool, a short form of
  the arguments (300 characters at most) and the outcome. Results are not
  logged.
* **Claude's tool list:** Claude.ai fetches it when a chat starts. Pintu
  remembers when Claude last called `tools/list` and when the routed tools
  last changed, and tells the owner when Claude hasn't seen the latest.
* **Secrets:** env vars and headers live in the server's record, which is
  sealed in the database (§8). The Tools page only gets their names;
  showing a value needs Touch ID.
* **Unlocking** covers everything: "If you unlock" names the servers the app
  would also reach.
* **Managed from Claude** (`internal/mcpserver/manage.go`), by voice, say:
  `mcp_servers` lists them (status, tools, and the servers found in Claude
  Desktop, Claude Code and Cursor that could be added) or shows one in
  detail; `add_mcp_server` adds one `from` another app's config (its secrets
  are copied without passing through the chat), by `command`, or by local
  `url`; `remove_mcp_server` removes one. Names match loosely ("git hub"
  finds GitHub). Adding checks the input (the command must be on the PATH,
  no shell syntax since it isn't run in a shell, the folder must exist, no
  duplicates), starts the server and waits up to 10 s: one that fails isn't
  kept, and Claude gets the reason and its output. Env and header values are
  never shown back, logged, or left in a server's output Claude sees (they
  are masked). These tools need the app unlocked like the others, and are
  marked as needing full access (`needsFullAccess`): every unlock gives full
  access for now; narrower levels would be checked there.

## 10. Threats and mitigations

| threat | mitigation |
|--------|------------|
| Scanner finds the ts.net host name | secret paths (404); optional Anthropic IP allowlist |
| Connector URL/key leaks | in `oauth` mode the URL alone gets nothing: a token needs the owner's consent; in `key` and `url` modes, whoever has the URL (and key) shares the `connector` app's unlock while it lasts, and while it is locked can only ask; requests show a verification code; rotation in Settings |
| OAuth endpoints are discoverable at the origin root | they need the owner's passkey or Touch ID to issue anything; the consent shows which app asks and the host it returns to; codes need the client's PKCE verifier; tokens only work at the secret MCP path |
| Someone tricks the owner into approving their connection request | the consent page and Pintu show a verification code to match; a new connection is its own app and stays locked until the owner unlocks it |
| Metadata-document fetch used for SSRF | HTTPS only, no redirects, private/loopback addresses refused at connect time |
| Stolen refresh token | rotation with reuse detection revokes the connection; expiry after 30 days idle and 90 days total; disconnect in Settings |
| Stolen access token | works only at the secret MCP path, for 1 h at most, and only while its app is unlocked; locking or disconnecting the app stops it |
| Prompt-injected Claude spams `unlock` | 3 pending at most, rate limit, deny button; requests show the reason and code |
| Owner approves the wrong request | each request shows its reason, the app that asks and a code that Claude also gives; an unlock link opens only its own request. People are asked to compare the codes only when connecting an app, where a stranger could be the one asking |
| Guessing TOTP codes | global lockout, 3 attempts per request, replay protection, no future steps |
| Another chat or task on the same account uses an unlock it didn't ask for | **not prevented**: Claude.ai gives no per-chat signal (§5). Limited by: locked by default, unlocking needs the owner, per-app unlocks, short idle windows (5 min by default, 8 h at most unless the owner chose longer), the open door in the menu bar, the "resumed" notice with *Lock now*, and the activity log |
| One connected app uses another's unlock or request | unlocks and requests are per app, keyed by the verified token's grant; client-supplied app headers are removed (tested) |
| Someone gets a request link (`/r/<id>`) | they can see and deny that request; approving needs the owner's passkey; the link never reveals the app path |
| Phishing the passkey | WebAuthn origin binding |
| Replaying or redirecting an assertion | challenge bound to the action and request; single-use ceremonies |
| Disk or backup theft | database rows sealed with a key held in the keychain |
| Secrets in saved command output | owner-only files, deleted when the unlock ends (24 h at most); not encrypted, so the normal tools can read them |
| Database tampering | AEAD detects modified, moved or renumbered rows; whoever can read the keychain can forge rows (below) |
| Same-user local malware | **out of scope** (see below) |
| A tampered update, or a hijacked download | only a file in a build record signed for this repository's release workflow and that version's tag is installed (§7.1). It must also be signed with Pintu's certificate, whose key needs the owner's approval on GitHub for each release. Whoever holds the owner's GitHub account, or controls GitHub Actions, can still release a bad version. So can whoever controls CircleCI, which builds the Mac app, until GitHub has built it again and compared, right after the release |
| Database rollback (resurrecting a removed passkey) | not mitigated in v1 |
| A routed MCP server is called without approval | its tools are refused while Pintu is locked for the calling app, like Pintu's own; the app's OAuth token is never forwarded to them |
| A routed server misbehaves (prompt injection in results, crashes) | results go to Claude as the server returned them, as in any MCP client; crashes are contained to that server; the owner chose to add it |

Same-user local malware can already do anything the owner can. In particular,
`zalando/go-keyring` on macOS shells out to `/usr/bin/security`. The keychain
items' access list therefore trusts that tool, and any same-user process can
read them without a prompt. Touch ID stops synthetic clicks in the tray panel;
it does not stop a process that reads the keychain.

**Planned:** call Security.framework directly (cgo), with items restricted to
the app's signature, now that it stays the same.

### Linux

The same program, with the desktop's own services where macOS has its own:

- **Keys:** the Secret Service (`org.freedesktop.secrets`), which KWallet and
  GNOME Keyring both provide. `internal/secrets/wake_linux.go` starts it if
  nothing has. As on macOS, a program running as the owner can read them.
- **Approving at the computer:** polkit, with an action of Pintu's own
  (`computer.pintu.app.confirm`, `auth_self`). It has to be described in
  `/usr/share/polkit-1/actions`, so setup writes that one file through `pkexec`.
  It grants nothing: the answer is yes or no, and is asked for every time.
- **Screenshots:** the Screenshot portal, which asks the owner once and gives the
  whole screen. No protocol lets an app on Wayland list or capture others' windows.
- **Notifications, tray, dark mode:** freedesktop.org's D-Bus interfaces. A click on
  a notification carries an activation token, without which Wayland won't bring
  the window forward.
- **The window's sandbox:** WebKit runs its pages in a bubblewrap sandbox. Ubuntu
  23.10 and later doesn't let programs make one without an AppArmor profile, and
  WebKit then stops the app; Pintu checks first, and there runs its window
  without. It only ever shows Pintu's own pages, under a strict content policy.
- **Installing:** `pintu install` puts everything in `~/.local`, so updating needs no
  administrator. Updates are checked by attestation alone.

## 11. Verified vs. unverified

Verified:
* **Funnel client IP, from source.** In tailscale.com v1.106.1, `ipn/serve.go`
  defines `FunnelConn.Src`, filled from the relay's `Tailscale-Ingress-Src`
  header. That header is accepted only from peers with the ingress capability
  (`peerapi canIngress`).
  - `netx.funnelConnContext` extracts it (unit-tested with a `*tls.Conn` over a
    `FunnelConn`), and every MCP request logs `source` and `relay` at debug level.
  - **Not yet observed live with Claude.ai traffic.** The allowlist ships
    disabled.
* **Touch ID availability.** `LAContext canEvaluatePolicy` succeeds from an
  unsigned, unbundled CLI binary on macOS 27.
* **Reproducible builds.** A darwin/arm64 cgo build is bit-identical across
  checkout paths and with a cold build cache.

* **OAuth with the real Claude.ai** (first real test, 29 Nov 2026): Claude
  signed in through the consent page with a passkey and called the tools.
* **The desktop shell on macOS 27** (harness build, real Wails window and
  panel): the panel opens by itself without taking focus, Touch ID approval
  from it (simulated), auto-close after a decision, POSTs from the web view
  pass cross-origin protection.

* **Updating on macOS 27** (`test/update/run.mjs`, harness builds signed with
  a throwaway certificate): the app replaces itself and restarts into the new
  version; a download with the wrong hash, an app signed with another
  certificate or ad hoc, an empty app and one with a broken signature are
  refused without a restart. The check of a release's build
  record passes for the real 0.1.0 with Sigstore's live keys.

Unverified:
* **Updating a downloaded copy** (one that went through *Open Anyway*) from
  one published release to the next.
* **Tailscale's one-click Funnel link** (`QueryFeature("funnel")`) and the
  live checklist against the real control plane, on a fresh machine.
* **Link first** with the real Claude.ai: that Claude answers with the
  link and stops, in chat and in voice mode.
* **The "resumed" notification** from the app bundle: macOS's permission
  prompt at the first unlock, and *Lock now* from the notification (the
  trigger is unit-tested).
* The Touch ID **prompt** wording for an unbundled binary.
* Open at login from an unbundled binary (LaunchAgent) across reboots.
* The desktop app on Windows (WebView2): it compiles; nothing has run there
  yet. That includes PowerShell and hidden consoles, the data-folder lock,
  screenshots, the installer (`scripts/windows`), and updating there.
* On Linux (tried by hand on Fedora 45 KDE and Ubuntu 24.04 GNOME, Wayland,
  x86-64, in virtual machines): going online with a real Tailscale account,
  a fingerprint reader, X11 sessions, more than one display, and the window
  on ARM.
* Real-world Funnel behaviour: first-certificate latency and public DNS
  propagation for a new machine name.
