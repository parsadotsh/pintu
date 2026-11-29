# Session Gate: architecture

Status: v1. "Session Gate" is a working name.

## 1. Goal and non-goals

A single binary that runs on the owner's computer and exposes a remote MCP
server to Claude.ai (custom connector). Claude can run commands and read/write
files **only inside a session the owner approved**. There is no server operated by
us. The only third parties are:
- Tailscale, for coordination and the Funnel relay;
- the browser vendors' push services (Apple/Google/Mozilla/Microsoft).

The owner can approve with:
- a passkey on their phone, after a push notification;
- an authenticator code;
- Touch ID on the computer.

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
             │                       connector key → session token (per tool)     │
             │ /app/<app-secret>/…   approval PWA + JSON API (passkeys, push)     │
             │ /.well-known/…, /oauth/…  OAuth for the connector (oauth mode only) │
             │ anything else         404                                          │
             └────────────────────────────────────────────────────────────────────┘
                      │                          │
             gate (requests, sessions,   webpush (VAPID) ──▶ APNs / FCM / … ──▶ phone
             expiry, first-wins)         webauthn (passkeys)
                      │
             store: SQLite, every row AES-256-GCM sealed
             secrets: OS keychain (master key, Tailscale state key, connector key, VAPID key)

 Loopback only: http://127.0.0.1:<random>/  setup page (onboarding, QR codes, connector, activity)
 Menu bar (systray): status, pending requests → Approve with Touch ID / Deny, revoke all, setup page
```

| package     | responsibility | security-critical |
|-------------|----------------|-------------------|
| `gate`      | approval requests, session tokens, idle/absolute expiry, revocation, first approval wins | **yes** |
| `ratelimit` | token buckets, failure lockout with exponential backoff | **yes** |
| `totp`      | RFC 6238 with replay protection; persisted enrolment | **yes** |
| `store`     | encrypted record store on SQLite | **yes** |
| `secrets`   | keychain (zalando/go-keyring), plus file (development) and memory (test) backends | **yes** |
| `mcpserver` | MCP tools, HTTP auth chain | **yes** |
| `webapp`    | approval page API, WebAuthn ceremonies, embedded PWA | **yes** |
| `oauth`     | OAuth authorization server for the connector, consent page | **yes** |
| `localauth` | macOS LocalAuthentication via cgo | **yes** |
| `localui`   | loopback setup page | yes |
| `tools`     | run_command / read_file / write_file | no: by design it has full power |
| `audit`     | append-only, encrypted activity log | no |
| `push`      | Web Push sending | no |
| `netx`      | tsnet + Funnel; local development listener | moderate |
| `tray`, `icon`, `browser`, `app` | menu bar, generated icons, wiring | no |

The phone page is deliberately thin. It renders state and runs WebAuthn
ceremonies. Every decision is made in Go: whether a request can be approved,
whether an assertion is valid, whether a token grants access.

## 3. Trust model

| actor | trusted for | not trusted for |
|-------|-------------|-----------------|
| Owner at the computer | everything (setup, enrolment) | — |
| Owner's phone + passkey | approving, revoking, reading the activity log | — |
| Owner's authenticator app | approving (code passed through Claude) | — |
| Claude.ai (connector) | calling tools **within an approved session** | starting a session on its own |
| Anthropic infrastructure | carrying tool calls | — |
| Tailscale | routing; issuing the ts.net certificate; asserting the Funnel client IP | reading traffic |
| Push services | delivering opaque payloads (encrypted end to end, RFC 8291) | content |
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
on the setup page (changing it asks for Touch ID):

* **`oauth` (default).** Claude signs in with OAuth, and the owner consents
  once with a passkey or Touch ID. See §4.2.
* **`key`, for quick testing.** A static `Authorization: Bearer <key>` or
  `X-API-Key` header. Claude.ai's *Request headers* are a beta for a limited
  set of organisations (checked Nov 2026). A missing or wrong key gets **403**
  rather than 401, so that Claude.ai doesn't start an OAuth sign-in that can't
  succeed.
* **`url`.** The 256-bit secret path is the only connector credential.

*Replace URL and key* on the setup page does four things, without a restart:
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
    2. **With Touch ID on the computer**, from the menu bar or the setup page.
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
  - Revocation (RFC 7009) is supported. The setup page lists connected apps,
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

 start_session(totp_code) ── valid code ──▶ CLAIMED directly (no pending state, no push)
```

* **`start_session(reason)`** creates a pending request. It has a random 128-bit
  id and a **verification code** such as `K7Q-4MZ`, which Claude shows and the
  phone shows.
  - The reply tells Claude which approval methods are actually set up. It also
    tells Claude not to retry automatically.
  - If nothing is set up (no phone, no TOTP, no Touch ID), no request is
    created, and Claude is told to ask the user to finish setup.
* **Approval** only flips the state. Claude then calls
  `start_session(request_id)` and gets the token **once**; any later claim fails.
* **Session token.** It is `sgs_` followed by 256 random bits. Only its SHA-256
  is stored, both in memory and in the encrypted database, and lookup is by hash.
* **Expiry.** A session ends after an idle timeout (default 60 min) or an
  absolute lifetime (default 12 h), both configurable. `last_used` is written
  to the database at most every 30 s. After a crash a session can only look
  *more* idle, never less.
* **Ending a session.** Claude can call `end_session`; the owner can revoke one
  or all sessions from the phone, the setup page or the menu bar.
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

Passkeys, push subscriptions, the TOTP secret and Touch ID are enrolled and
stored independently, so any combination can be active.
- Approval is one atomic pending → approved transition in the gate. Whichever
  method acts first wins.
- Every later attempt (another phone, a TOTP code, the Touch ID prompt) gets
  "Request K7Q-4MZ was already approved *with Touch ID*" rather than an error.
- An open Touch ID prompt is dismissed (`LAContext invalidate`) as soon as
  another method approves or denies the request.
- A TOTP code sent with a `request_id` that is already approved is ignored, and
  the claim goes ahead.

Known limitation: a notification already shown on the phone can't be
withdrawn silently on iOS. Tapping it shows "already approved with …".

### 6.1 Phone: Web Push → PWA → passkey

* **Enrolment.** The setup page shows a QR code for
  `https://<host>/app/<app-secret>/#enroll=<token>`.
  - The token is in the fragment, so it is never sent in requests or logs.
  - It is single use and expires after 15 min. It is bound to the WebAuthn
    ceremony and consumed when that finishes.
* **iOS order.** Safari's storage and the Home Screen app's storage are
  separate, so nothing may depend on Safari storage carrying over:
  1. Scan the QR code. Safari opens; create the passkey.
  2. Add to Home Screen, open the installed app, and unlock with the passkey.
  3. Tap *Turn on notifications*. This must be a user gesture inside the
     installed app.
* **WebAuthn settings.**
  - RP ID is the Funnel host name.
  - User verification is **required** (checked server-side via the UV flag).
  - Resident key is preferred; attestation is none.
  - A sign-counter regression is rejected.
* **Action binding.** Each assertion is bound to its action. The challenge is
  `SHA-256(nonce ‖ action ‖ target)`, where the action is `approve` (target:
  the request id) or `unlock`. Ceremonies are server-side, single use and
  expire after 2 min. A signature made for request B is rejected for request A
  (tested).
* **UI token.** *Unlock*, and also a successful approval, returns a token that
  lasts 15 min idle and 2 h at most.
  - It is kept in sessionStorage and sent as `Authorization: Bearer`. There are
    no cookies, so no CSRF.
  - There are no CORS headers. `http.CrossOriginProtection` rejects cross-site
    POSTs.
  - It grants viewing the activity log and revoking sessions.
* **Push.**
  - The payload is `{id, code, reason}`, encrypted end to end.
  - The VAPID `sub` is the approval page's origin; no email address is sent.
  - Subscriptions are accepted only for known push services.
* **Deny** needs only the request id. Denying is the safe direction.
* **Exposure.** `approval_page` in `config.json`:
  - `public` (default): reachable from anywhere, behind the secret path.
  - `tailnet`: requests that arrive over Funnel get 404, so only devices on
    the owner's tailnet can reach the page. The phone then needs the
    Tailscale app connected to approve; the setup page says so.
  - In both modes the listener also accepts tailnet connections, because a
    phone running Tailscale resolves the ts.net name to the tailnet address.
  - Every connection is tagged `funnel` or `tailnet` (`clientip.Route`):
    Funnel connections are `ipn.FunnelConn`, and everything else on the
    listener came over the tailnet.
  - The host name, and therefore the passkey RP ID, is the same either way.
* **Headers.** A strict CSP (no inline script), `Referrer-Policy: no-referrer`
  (the secret path never leaks), and `frame-ancestors 'none'`.

### 6.2 Authenticator app (TOTP)

* RFC 6238: SHA-1, 30 s steps, 6 digits.
* **Window.** The current and the previous step are accepted, which covers
  saying the code aloud. Future steps are never accepted.
* **Replay.** The last accepted step is persisted, and steps at or before it
  are rejected, including across restarts.
* **Pre-emptive codes.** `start_session(totp_code=…)` without a `request_id`
  opens the session immediately: there is no pending state and no push. This
  suits a voice chat: "connect to my laptop, 603501".
  - A wrong code returns an error. It does not quietly create a push request;
    Claude is told it may call `start_session` without a code instead.
* **Code for a pending request.** `start_session(request_id, totp_code)`. After 3
  wrong codes the request is cancelled.
* **Brute force.** A global lockout applies after 5 failures in 15 min. It lasts
  5 min, doubling up to 24 h. Approval on the phone keeps working meanwhile.
* **Enrolment** is on the setup page (behind Touch ID). It is confirmed with a
  current code before it replaces an existing secret.
* The code transits Anthropic's systems. That is acceptable because it is
  short-lived and single use.

### 6.3 Touch ID on the computer

Pending requests appear in the menu bar (*Approve with Touch ID… / Deny*) and
on the setup page. Approval calls
`LAContext evaluatePolicy:LAPolicyDeviceOwnerAuthentication`, which accepts
Touch ID, Apple Watch or the account password.

The same check protects these setup-page actions:
- showing an enrolment QR code;
- revealing the connector key;
- switching to URL-only mode;
- replacing the URL and key;
- setting up or removing TOTP;
- removing a passkey.

It is not available on Linux or Windows in v1. There, the menu item is
disabled; setup actions rely on the loopback page's own access control.

## 7. Setup page (loopback)

* It listens on `127.0.0.1` on a random port.
* The menu bar opens a **one-time launch link**, which sets an
  `HttpOnly; SameSite=Strict` cookie. The link expires after 2 min and stops
  working once used.
* `Host` must be `127.0.0.1:<port>` or `localhost:<port>`, which defends
  against DNS rebinding.
* POSTs are protected with `CrossOriginProtection`, and the same strict CSP
  applies.
* On the first run the menu-bar app opens the page automatically.

The page walks through four steps:
1. Go online (Tailscale sign-in, Funnel problems with a fix link).
2. Connect a phone (QR code, passkeys, notification devices, test notification).
3. Add to Claude (URL, key header or URL-only, *Claude last connected …*).
4. Optional methods (authenticator app, Touch ID status).

It then shows requests and sessions, and the activity log.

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
  real items. The items are `master-key`, `tailscale-state-key`,
  `connector-key` and `vapid-private-key`.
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

## 10. Threats and mitigations

| threat | mitigation |
|--------|------------|
| Scanner finds the ts.net host name | secret paths (404); optional Anthropic IP allowlist |
| Connector URL/key leaks | a session still needs owner approval; requests show a verification code; rotation on the setup page |
| OAuth endpoints are discoverable at the origin root | they need the owner's passkey or Touch ID to issue anything; codes go only to Claude's callback; tokens only work at the secret MCP path |
| Someone tricks the owner into approving their connection request | the consent page and menu bar show a verification code to match; a connection still can't run anything without a per-session approval |
| Metadata-document fetch used for SSRF | host allowlist, HTTPS only, no redirects, private/loopback addresses refused at connect time |
| Stolen refresh token | rotation with reuse detection revokes the connection; expiry after 30 days idle and 90 days total; disconnect on the setup page |
| Prompt-injected Claude spams `start_session` | 3 pending at most, rate limit, deny button; requests show the reason and code |
| Owner approves the wrong request | verification code shown in Claude and on the phone |
| Guessing TOTP codes | global lockout, 3 attempts per request, replay protection, no future steps |
| Stolen session token | idle and absolute expiry, revocation, lockout on guessing |
| Push service reads or forges notifications | RFC 8291 encryption; a notification only links to the page, and approving needs a passkey |
| Phishing the passkey | WebAuthn origin binding |
| Replaying or redirecting an assertion | challenge bound to the action and request; single-use ceremonies |
| Disk or backup theft | database rows sealed with a key held in the keychain |
| Secrets in saved command output | owner-only files, deleted with the session (24 h at most); not encrypted, so the normal tools can read them |
| Database tampering | AEAD detects modified, moved or renumbered rows; whoever can read the keychain can forge rows (below) |
| Same-user local malware | **out of scope** (see below) |
| Database rollback (resurrecting a removed passkey) | not mitigated in v1 |

Same-user local malware can already do anything the owner can. In particular,
`zalando/go-keyring` on macOS shells out to `/usr/bin/security`. The keychain
items' access list therefore trusts that tool, and any same-user process can
read them without a prompt. Touch ID stops synthetic clicks in the menu bar;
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

Unverified:
* **OAuth with the real Claude.ai.** The flow is tested end to end against
  our own client implementation, not against Claude. Open points:
  - which client Claude.ai uses: the host of its "published identity" (CIMD)
    document is assumed to be claude.ai, claude.com or anthropic.com;
  - whether Claude sends the `resource` parameter, and which token endpoint
    authentication its DCR registration asks for;
  - whether it accepts protected resource metadata at a path-inserted URL.
* The Touch ID **prompt** itself, and its "<app> is trying to …" wording for an
  unbundled binary.
* iOS PWA push: it needs iOS 16.4+, Home Screen install, and a user gesture.
  Also unverified: whether Apple accepts `sub = https://<host>.ts.net` in the
  VAPID JWT.
* Whether the owner's Claude.ai account has *Request headers*. Also how
  Claude.ai behaves with a stateless server in practice.
* Real-world Funnel behaviour: first-certificate latency, and the error text
  when the tailnet policy lacks the `funnel` attribute.
* Linux tray (StatusNotifierItem over D-Bus) and anything on Windows.
