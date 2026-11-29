# Sesame: architecture

Status: milestone 1. Sesame was called Session Gate; internal names (module
path, data folder, keychain service) still use that name.

## 1. Goal and non-goals

A desktop app (one binary) that runs on the owner's computer and exposes a
remote MCP server to Claude.ai (custom connector). Claude can run commands and read/write
files **only inside a session the owner approved**. There is no server operated by
us. The only third party is Tailscale, for coordination and the Funnel relay.

The owner can approve with:
- Touch ID on the computer, from the tray panel that opens by itself;
- a passkey, from the per-request link Claude shows in the chat (phone or
  computer);
- an authenticator code.

Web Push was removed in milestone 1: it was unreliable (silent on iPhone,
needs a Home Screen install) and only opened the approval page anyway.

Non-goals for v1:
- sandboxing what an approved session can do;
- long-running/background commands;
- proxying other MCP servers;
- per-session capability limits.

An approved session has the same power as the owner's user account.

## 2. Components (all in one process)

```
 Claude.ai ──HTTPS:443──▶ Tailscale Funnel relay ──WireGuard──▶ tsnet (in-process)
 Phone with Tailscale (optional) ───────────tailnet──────────────▶   │ route: funnel | tailnet
                                                                    ▼
             ┌───────────────────────── HTTP router ─────────────────────────────┐
             │ /mcp/<mcp-secret>     MCP streamable HTTP (stateless, JSON)        │
             │                       IP allowlist → secret path → rate limit →    │
             │                       connector auth → session token (per tool)    │
             │ /r/<request-id>       the page for one approval request (passkey)  │
             │ /app/<app-secret>/…   phone page: passkeys, requests, sessions, log │
             │ /assets/…             shared styles, fonts, scripts (public)       │
             │ /.well-known/…, /oauth/…  OAuth for the connector (oauth mode only) │
             │ anything else         404                                          │
             └────────────────────────────────────────────────────────────────────┘
                      │
             gate (requests, sessions, expiry, first-wins, waiting for decisions)
             webauthn (passkeys)
             store: SQLite, every row AES-256-GCM sealed
             secrets: OS keychain (master key, Tailscale state key, connector key)

 Desktop (Wails): main window + tray panel, both served by the Wails asset
 server from package localui: no network listener. Setup, dashboard,
 settings; the panel shows requests (Touch ID approve / deny) and sessions.
 Headless / no display: the same page on 127.0.0.1:<random>, one-time link.
```

| package     | responsibility | security-critical |
|-------------|----------------|-------------------|
| `gate`      | approval requests, session tokens, idle/absolute expiry, revocation, first approval wins | **yes** |
| `ratelimit` | token buckets, failure lockout with exponential backoff | **yes** |
| `totp`      | RFC 6238 with replay protection; persisted enrolment | **yes** |
| `store`     | encrypted record store on SQLite | **yes** |
| `secrets`   | keychain (zalando/go-keyring), plus file (development) and memory (test) backends | **yes** |
| `mcpserver` | MCP tools, HTTP auth chain | **yes** |
| `webapp`    | request page, phone page and their API, WebAuthn ceremonies | **yes** |
| `oauth`     | OAuth authorization server for the connector, consent page | **yes** |
| `localauth` | macOS LocalAuthentication via cgo | **yes** |
| `localui`   | Sesame's own page (window, tray panel, or loopback) | yes |
| `desktop`   | Wails shell: window, tray panel, single instance, open at login | no |
| `tools`     | run_command / read_file / write_file | no: by design it has full power |
| `audit`     | append-only, encrypted activity log | no |
| `netx`      | tsnet + Funnel; local development listener | moderate |
| `icon`, `qrcode`, `human`, `app` | generated icons, QR codes, durations, wiring | no |

The phone page is deliberately thin. It renders state and runs WebAuthn
ceremonies. Every decision is made in Go: whether a request can be approved,
whether an assertion is valid, whether a token grants access.

### 2.1 How Sesame goes online

Three routes, chosen in setup ("Other ways to go online…") or Settings →
Network, and switched live (`netx.Switch`):

| route | how | trade-offs |
|-------|-----|------------|
| **Tailscale Funnel** (default) | built in (tsnet); `<name>.<tailnet>.ts.net` | TLS ends on this computer; Tailscale only relays encrypted bytes |
| **Your own URL** | Sesame listens on `127.0.0.1:<port>`; the owner's tunnel or reverse proxy (Caddy, zrok, frp, their own cloudflared…) forwards to it | encryption and limits are whatever the owner's setup gives |
| **Cloudflare Tunnel** | Sesame runs `cloudflared tunnel run` with the owner's tunnel token (stored with the other secrets) and restarts it if it stops | Cloudflare terminates TLS (it can read the traffic); requests end after 100 s |

* **Reachability check.** For the last two, Sesame proves the public URL
  reaches *this* process: it asks `https://<url>/.well-known/sesame-probe/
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
  retry forever; Sesame stops it and says so.
* **Host check.** On a loopback listener (both of these routes), a request
  must be addressed to `localhost` or to Sesame's own public host: a tunnel
  on this computer forwards the public name, a web page that rebinds some
  other name to 127.0.0.1 can't use it. (The MCP SDK's own check refuses
  every forwarded request, so Sesame does it instead.)
* **The address must be HTTPS, a host name, and the root** (no path; Sesame
  serves OAuth discovery at the root, and WebAuthn needs a host name).
* **Cloudflare's 100 s limit** (seen from the `cf-ray` header, or the route):
  `start_session` then waits 90 s instead of 2 min, and commands are capped
  at 90 s; a command cut by the cap tells Claude why and to run long work in
  the background.
* **Client address.** Behind a proxy on this computer, the client address
  comes from `CF-Connecting-IP` or the last `X-Forwarded-For` hop, trusted
  only from loopback.
* **Moving.** Passkeys are bound to the address, and Claude's connector URL
  contains it. When the network is ready at a new address, Sesame ends all
  sessions, disconnects Claude and removes the passkeys (the owner confirmed
  this in a dialog before moving). Touch ID, the authenticator and MCP
  servers are unaffected. The Tailscale sign-in is kept, so moving back is
  quick.

## 3. Trust model

| actor | trusted for | not trusted for |
|-------|-------------|-----------------|
| Owner at the computer | everything (setup, enrolment) | — |
| Owner's passkeys (phone or computer) | approving, ending sessions, reading the activity log | — |
| Owner's authenticator app | approving (code passed through Claude) | — |
| Claude.ai (connector) | calling tools **within an approved session** | starting a session on its own |
| Anthropic infrastructure | carrying tool calls | — |
| Tailscale | routing; issuing the ts.net certificate; asserting the Funnel client IP | reading traffic |
| Internet | nothing | everything |
| Other processes running as the owner | **out of scope** (see §10) | — |

Anthropic's infrastructure sees the connector key, session tokens, TOTP codes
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
   access token, a static key, or nothing beyond the path.
   - Failures count towards a lockout per IP and globally (10 in 10 min, then
     1 min, doubling up to 1 h).
5. **MCP**, through the official go-sdk with
   `StreamableHTTPHandler{Stateless, JSONResponse}`. Nothing depends on
   `Mcp-Session-Id`: Claude.ai's session behaviour is undocumented, and the
   2026-07-28 protocol is sessionless.
6. **Session token** on every tool except `start_session`. Unknown tokens count
   towards a lockout (20 in 10 min).

The verified source IP reaches tool handlers in an internal header, which is
always overwritten, so a client can't spoof it.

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

*Replace URL and key* (Settings) does four things, without a restart:
- creates a new secret path and key;
- ends all sessions;
- signs out every OAuth connection;
- cancels pending connection requests.

Whatever the mode, **every session still needs the owner's approval** (§5).

### 4.2 OAuth (`internal/oauth`)

Session Gate is its own OAuth 2.1 authorization server, following the MCP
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
  - Metadata documents are fetched only from `claude.ai`, `claude.com` or
    `anthropic.com` (and their subdomains). The fetch is HTTPS only, takes at
    most 5 s and 64 KB, follows no redirects, and refuses private or loopback
    addresses at connect time.
  - Fetched documents are cached for 10 minutes. The document's `client_id`
    must equal its URL.
  - DCR registers public clients, or confidential ones with a hashed secret.
    It is rate limited, and at most 50 clients are stored.
  - **The only redirect URI accepted is
    `https://claude.ai/api/mcp/auth_callback`**, so an authorization code can
    only ever go to Claude.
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
    2. **With Touch ID on the computer**, in Sesame: inline in setup step 2,
       in the tray panel, or on the dashboard.
       The consent page only waits and polls; it never triggers the prompt
       itself, so a stranger's browser can't make Touch ID prompts appear on
       the owner's Mac.
  - The first decision wins, as for sessions (§6.0), and the browser is sent
    back to Claude.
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
* **Unchanged.** `start_session`, `session_token` and per-session approval
  don't change.

## 5. Sessions (`internal/gate`)

```
           approve (passkey | TOTP | Touch ID)        claim
 PENDING ────────────────────────────────────▶ APPROVED ──────▶ CLAIMED (session exists)
    │  deny / 10 min                              │ 10 min
    ▼                                             ▼
 DENIED / EXPIRED                               EXPIRED

 start_session(totp_code) ── valid code ──▶ CLAIMED directly (no pending state)
```

* **`start_session(reason)`** creates a pending request. It has a random 128-bit
  id and a **verification code** such as `K7Q-4MZ`, shown by Claude and by
  every approval surface.
  - With a passkey registered, the reply includes the **approval link**
    `https://<host>/r/<request id>`: a page for that one request (§6.1).
  - The reply tells Claude which approval methods are actually set up, and to
    show the link and code in its message before calling again.
  - If nothing is set up (no passkey, no TOTP, no Touch ID), no request is
    created, and Claude is told to ask the user to finish setup.
* **Waiting.** `start_session(request_id)` **waits** up to 2 minutes for the
  decision (`Gate.Wait`, woken by every request event) and returns the token
  as soon as the request is approved, so Claude carries on without being told.
  After the wait it returns "still waiting"; Claude asks the user and calls
  again. Claude.ai allows about 4 minutes per tool call.
* **Approval** only flips the state. The claim returns the token **once**; any
  later claim fails.
* **Session token.** It is `sgs_` followed by 256 random bits. Only its SHA-256
  is stored, both in memory and in the encrypted database, and lookup is by hash.
* **Expiry.** A session ends after an idle timeout (default 60 min) or an
  absolute lifetime (default 12 h), both configurable. `last_used` is written
  to the database at most every 30 s. After a crash a session can only look
  *more* idle, never less.
* **Ending a session.** Claude can call `end_session`; the owner can end one
  or all sessions from Sesame's window, the tray panel or the phone page.
  - Ended sessions are remembered by token hash for 24 h. Claude then gets
    "session expired after being idle" rather than "invalid token".
  - Sessions survive a restart. Pending requests don't.
* **Limits.**
  - At most 3 requests can be pending at once.
  - `start_session` is limited to a burst of 5, then 10 per hour.
  - Sessions opened with a pre-emptive code are not limited by these; only the
    TOTP lockout applies.
* **Fail closed.** If a new session can't be persisted, no token is issued.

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

* **Enrolment.** Sesame mints a single-use link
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
  for that one request: code, reason, *Approve with passkey*, *Deny*.
  - It never reveals the app's secret path and never unlocks the phone page.
  - Knowing the id (128 random bits) lets you see and deny the request, as
    before; approving needs a passkey assertion bound to that request.
  - "No passkey on this device?" shows the other ways: a QR code of the same
    link for a phone (from a computer only), and Touch ID on the Mac.
* **The phone page** `/app/<app-secret>/` (bookmark or Home Screen) unlocks
  with a passkey and shows waiting requests, active sessions and the activity
  log.
* **WebAuthn settings.**
  - RP ID is the Funnel host name; the user name is the computer's name.
  - User verification is **required** (checked server-side via the UV flag).
  - Resident key is preferred; attestation is none.
  - A sign-counter regression is rejected.
* **Action binding.** Each assertion is bound to its action. The challenge is
  `SHA-256(nonce ‖ action ‖ target)`, where the action is `approve` (target:
  the request id), `unlock`, or `authorize` (OAuth consent). Ceremonies are
  server-side, single use and expire after 2 min. A signature made for
  request B is rejected for request A (tested).
* **UI token** (phone page only). *Unlock*, and also an approval from the
  phone page, returns a token that lasts 15 min idle and 2 h at most.
  - It is kept in sessionStorage and sent as `Authorization: Bearer`. There are
    no cookies, so no CSRF.
  - There are no CORS headers. `http.CrossOriginProtection` rejects cross-site
    POSTs.
* **Deny** needs only the request id. Denying is the safe direction.
* **Exposure.** `approval_page` in `config.json`:
  - `public` (default): reachable from anywhere, behind the secret path.
  - `tailnet`: requests that arrive over Funnel get 404 (`/r/` and `/app/`),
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
* **Pre-emptive codes.** `start_session(totp_code=…)` without a `request_id`
  opens the session immediately: there is no pending state. This
  suits a voice chat: "connect to my laptop, 603501".
  - A wrong code returns an error. It does not quietly create a request;
    Claude is told it may call `start_session` without a code instead.
* **Code for a pending request.** `start_session(request_id, totp_code)`. After 3
  wrong codes the request is cancelled.
* **Brute force.** A global lockout applies after 5 failures in 15 min. It lasts
  5 min, doubling up to 24 h. The other approval methods keep working.
* **Enrolment** is in Settings (behind Touch ID). It is confirmed with a
  current code before it replaces an existing secret.
* The code transits Anthropic's systems. That is acceptable because it is
  short-lived and single use.

### 6.3 Touch ID on the computer

When a request arrives and Sesame's window isn't in front, the **tray panel**
opens by itself under the menu-bar icon: reason, code, *Approve with Touch
ID*, *Deny*. It is a non-activating panel (an `NSPanel`): it never takes the
keyboard from the app in use, has no default button, and closes once the
request is decided anywhere. Requests also show on the dashboard. Approval
calls `LAContext evaluatePolicy:LAPolicyDeviceOwnerAuthentication` (Touch ID,
Apple Watch or the account password); the prompt is dismissed if another
method decides first.

The same check protects these actions in Sesame's window:
- adding a second (or later) passkey;
- revealing the connector key;
- changing how Claude signs in;
- replacing the URL and key;
- setting up or removing TOTP;
- removing a passkey;
- erasing Sesame.

There is no local approval on Linux or Windows yet (Windows Hello is next).
There, the passkey step comes before *Connect Claude* in setup, the panel
offers *Approve in browser* (the request link), and setup actions rely on the
window's own access control.

## 7. Sesame's window (desktop app)

* **Desktop:** a Wails v3 app. The main window and the tray panel load
  Sesame's page from the Wails asset server, which calls the page's handler in
  process: there is **no network listener**, so no launch link or cookie is
  needed. Single instance per data folder; closing the window hides it;
  quitting asks first while sessions are active (Claude can't reach a closed
  Sesame). "Open at login" is turned on when setup completes (never for test
  or development instances), with a switch in Settings.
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
dashboard (requests, sessions, activity) and Settings (Claude, ways to approve,
network, Erase Sesame).

**Erase Sesame** (Settings, or `sesame reset`) signs the machine out of
Tailscale (which removes it from the tailnet), deletes Sesame's files in the
data folder and its keychain items, and restarts into first run.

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
* **Keychain items** use the service `session-gate`. A non-default `--data-dir`
  gets its own `session-gate (<hash>)`, so development runs never touch the
  real items. The items are `master-key`, `tailscale-state-key` and
  `connector-key` (a `vapid-private-key` from earlier versions is deleted on
  reset).
* **Tailscale log upload** (`log.tailscale.com`) is **off** unless
  `tailscale_log_upload` is set (`logtail.Disable()`).

## 9. Tools (v1)

| tool | notes |
|------|-------|
| `start_session(reason?, totp_code?, request_id?)` | see §5 and §6 |
| `end_session(session_token)` | ends the session |
| `run_command(session_token, command, cwd?, timeout_seconds?)` | Runs in the login shell (`$SHELL -l -c`) with stdin from /dev/null. Has its own process group, killed on timeout (grandchildren too, tested). Sets `PAGER=cat` and `GIT_TERMINAL_PROMPT=0`. Default timeout 60 s, max 220 s: Claude.ai allows 240 s per call. **No output is lost**; see §9.1. |
| `read_file(session_token, path, offset?, max_bytes?)` | Returns UTF-8, or base64 for binary. Never splits a UTF-8 sequence. Returns at most 100 KB per call, with an offset to continue from. |
| `write_file(session_token, path, content, encoding?, mode?, create_dirs?)` | `overwrite` is atomic (temporary file, then rename) and keeps permissions and symlinks. Also `append` and `create`. Up to 2 MB. |

Results are plain text (no duplicated structured JSON), to stay under
Claude.ai's limit of about 150k characters.

### 9.1 Command output

* **Inline.** Each stream (stdout, stderr) returns its first and last 20 KB
  inline, never splitting a UTF-8 sequence. The bytes in between are replaced
  by a marker saying how many were left out.
* **Saved to a file.** Once a stream no longer fits inline, the *whole* stream
  is written to `<data>/command-output/<session>-<time>-<random>.<stream>.txt`.
  - The file is mode 0600 in a 0700 folder.
  - The result gives its path, so Claude can page through it with `read_file`
    or search it with `run_command` (`grep -n`, `sed -n`, `tail`).
  - Small outputs never touch the disk.
* **Expiry.** Saved output may contain secrets. It is deleted when its session
  ends (any reason), and at the latest after `output_retention` (24 h). At
  startup and every 5 minutes, files of sessions that no longer exist are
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
- time, tool, session id and source IP;
- the command and working directory, or the file path; for writes, the size
  and SHA-256;
- the outcome (exit code) and duration.

Output content is not logged. The newest 50,000 entries are kept.

### 9.2 The owner's own MCP servers (`internal/router`)

Sesame can offer the tools of the owner's local MCP servers (a Discord
bridge, Paseo, a notes app) through its one connector, behind the same
session approval. Sesame is each server's MCP client:

* **stdio servers** are commands Sesame starts: found on the login shell's
  PATH (an app opened from Finder only has `/usr/bin:/bin`), with their env
  vars, in their own process group (stopping one stops what it started).
  Their stderr is kept (last 200 lines) for the Tools page's log.
* **HTTP servers** must be on this computer (`localhost`); streamable HTTP,
  with SSE as a fallback.
* **Adding:** paste a command, an `mcpServers` JSON block or a URL; or import
  from Claude Desktop, Claude Code (user-level servers) and Cursor. Their
  configs are only read. Every server is started and its tools listed before
  it's saved ("Save anyway" keeps one that fails).
* **Names Claude sees:** a tool keeps its own name unless Sesame or an
  earlier server has it; then it is `<server>__<tool>`. Names are given out
  over every tool a server last listed (kept in its config), whether the
  tool or server is on or not, so switching something off never renames
  anything else. Titles are `<Server>: <Tool>`; the server's annotations
  (read-only, destructive) are kept, so Claude's per-tool "Always allow"
  works.
* **Calls:** every routed tool gets a required `session_token`. Sesame checks
  it like its own tools' (§5), removes it, and forwards the call. A server
  that has stopped keeps its tools listed and is restarted once on the next
  call; if that fails, Claude gets a plain error that names the server.
* **Audit:** each call is logged with the server, the tool, a short form of
  the arguments (300 characters at most) and the outcome. Results are not
  logged.
* **Claude's tool list:** Claude.ai fetches it when a chat starts. Sesame
  remembers when Claude last called `tools/list` and when the routed tools
  last changed, and tells the owner when Claude hasn't seen the latest.
* **Secrets:** env vars and headers live in the server's record, which is
  sealed in the database (§8). The Tools page only gets their names;
  showing a value needs Touch ID.
* **Approval** covers everything: "If you approve" names the servers a
  session would also reach.

## 10. Threats and mitigations

| threat | mitigation |
|--------|------------|
| Scanner finds the ts.net host name | secret paths (404); optional Anthropic IP allowlist |
| Connector URL/key leaks | a session still needs owner approval; requests show a verification code; rotation in Settings |
| OAuth endpoints are discoverable at the origin root | they need the owner's passkey or Touch ID to issue anything; codes go only to Claude's callback; tokens only work at the secret MCP path |
| Someone tricks the owner into approving their connection request | the consent page and Sesame show a verification code to match; a connection still can't run anything without a per-session approval |
| Metadata-document fetch used for SSRF | host allowlist, HTTPS only, no redirects, private/loopback addresses refused at connect time |
| Stolen refresh token | rotation with reuse detection revokes the connection; expiry after 30 days idle and 90 days total; disconnect in Settings |
| Prompt-injected Claude spams `start_session` | 3 pending at most, rate limit, deny button; requests show the reason and code |
| Owner approves the wrong request | verification code shown in Claude and on the phone |
| Guessing TOTP codes | global lockout, 3 attempts per request, replay protection, no future steps |
| Stolen session token | idle and absolute expiry, revocation, lockout on guessing |
| Someone gets a request link (`/r/<id>`) | they can see and deny that request; approving needs the owner's passkey; the link never reveals the app path |
| Phishing the passkey | WebAuthn origin binding |
| Replaying or redirecting an assertion | challenge bound to the action and request; single-use ceremonies |
| Disk or backup theft | database rows sealed with a key held in the keychain |
| Secrets in saved command output | owner-only files, deleted with the session (24 h at most); not encrypted, so the normal tools can read them |
| Database tampering | AEAD detects modified, moved or renumbered rows; whoever can read the keychain can forge rows (below) |
| Same-user local malware | **out of scope** (see below) |
| Database rollback (resurrecting a removed passkey) | not mitigated in v1 |
| A routed MCP server is called without approval | its tools need the session token like Sesame's own; the OAuth token alone never reaches them |
| A routed server misbehaves (prompt injection in results, crashes) | results go to Claude as the server returned them, as in any MCP client; crashes are contained to that server; the owner chose to add it |

Same-user local malware can already do anything the owner can. In particular,
`zalando/go-keyring` on macOS shells out to `/usr/bin/security`. The keychain
items' access list therefore trusts that tool, and any same-user process can
read them without a prompt. Touch ID stops synthetic clicks in the tray panel;
it does not stop a process that reads the keychain.

**Planned:** once binaries are signed, call Security.framework directly (cgo),
with items restricted to the signed app ([roadmap.md](roadmap.md) §2).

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

Unverified:
* **Tailscale's one-click Funnel link** (`QueryFeature("funnel")`) and the
  live checklist against the real control plane, on a fresh machine.
* **The waiting `start_session`** with the real Claude.ai: that Claude shows
  the link and code before its second call, in chat and in voice mode.
* The Touch ID **prompt** wording for an unbundled binary.
* Open at login from an unbundled binary (LaunchAgent) across reboots.
* The desktop app on Windows (WebView2) and Linux (GTK 4 / WebKitGTK 6 via
  purego): it builds; nothing has run there yet.
* Real-world Funnel behaviour: first-certificate latency and public DNS
  propagation for a new machine name.
