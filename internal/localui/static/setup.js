// Sesame's page on the Mac (loopback only): first-run setup, then the
// dashboard and settings. Untrusted text is only ever inserted as text.

import { $, h, icon, spinner, client, say, busy, patch, copyButton, ago, until, clock, duration, activityRows, via, ask, toast, words, setCopier } from "/assets/ui.js";

const api = client("/api/");
let state = null;
let W = words("darwin");  // OS-specific nouns, set from the state
let desktop = null;       // { os, autostart } inside the desktop app
let view = null;          // "setup" | "dashboard" | "settings"
let inSetup = null;       // decided on first load; stays until the user leaves setup
const ui = {              // page-local choices
  openSteps: new Set(),   // finished steps the user re-opened
  passkey: "choose",      // choose | mac | qr | skipped
  enroll: null,           // { link, qr, expires_at }
  loginClicked: false,
  funnelClicked: false,
  totp: null,             // { qr, secret } while setting up
  keyShown: "",
};
try { if (localStorage.getItem("sesame_skip_passkey") === "1") ui.passkey = "skipped"; } catch { /* ignore */ }

// In the desktop app, links open in the default browser.
function openLink(url) {
  if (desktop) return api("desktop/open", { url }).catch((e) => toast(e.message, "err"));
  window.open(url, "_blank", "noopener");
}
document.addEventListener("click", (e) => {
  const a = e.target.closest && e.target.closest('a[target="_blank"]');
  if (a && desktop) { e.preventDefault(); openLink(a.href); }
}, true);
window.sesameShow = (v) => { if (!inSetup) go(v); };

const ext = (href, label, cls = "btn") => h("a", { class: cls, href, target: "_blank", rel: "noopener noreferrer" }, label, icon("external"));
const waiting = (text) => h("div", { class: "waiting" }, spinner(), text);
const check = () => icon("check");
const policySnippet = `"nodeAttrs": [
  { "target": ["autogroup:member"], "attr": ["funnel"] }
]`;

// ---------- status ----------

function online(s) { return s.network.phase === "ready"; }
function connected(s) { return (s.connections || []).length > 0 || !!s.connector.last_seen; }
function host(s) { return (s.network.origin || "").replace(/^https?:\/\//, ""); }

function renderStatus() {
  const n = state.network;
  const pending = (state.pending || []).length + (state.connect_requests || []).length;
  let tone = "warn", text = "Setting up";
  if (n.phase === "ready") { tone = "ok"; text = n.local ? "Local mode" : "Online"; }
  else if (n.phase === "error") { tone = "err"; text = "Offline"; }
  else if (n.phase === "starting" || n.phase === "connecting" || n.phase === "certificate") { text = "Connecting"; }
  if (!inSetup && pending) { tone = "warn"; text = pending === 1 ? "1 request waiting" : pending + " requests waiting"; }
  $("status-dot").className = "dot " + tone + (tone === "warn" && pending ? " pulse" : "");
  $("status-text").textContent = text;
  $("tab-count").hidden = !pending;
  $("tab-count").textContent = pending;
  document.title = pending ? `(${pending}) Sesame` : "Sesame";
}

// ---------- first run ----------

function stepState(id, st) {
  const el = $("step-" + id);
  el.classList.toggle("active", st === "active");
  el.classList.toggle("done", st === "done");
  el.classList.toggle("todo", st === "todo");
  el.classList.toggle("open", st === "done" && ui.openSteps.has(id));
  const m = el.querySelector(".marker");
  if (st === "done") m.replaceChildren(check());
  else m.textContent = el.dataset.n || "";
}

for (const id of ["online", "claude", "passkey"]) {
  $("step-" + id).querySelector(".step-head").addEventListener("click", () => {
    if (!$("step-" + id).classList.contains("done")) return;
    if (ui.openSteps.has(id)) ui.openSteps.delete(id); else ui.openSteps.add(id);
    renderSetup();
  });
}

function renderSetup() {
  const s = state;
  const isOnline = online(s), isConnected = connected(s);
  const hasPasskey = (s.passkeys || []).length > 0;
  const touch = s.touch_id.available;
  const passkeyDone = hasPasskey || (touch && ui.passkey === "skipped");
  // Without local approval, the passkey comes before Claude: the connect
  // page needs a way to approve.
  const order = touch ? ["online", "claude", "passkey"] : ["online", "passkey", "claude"];
  order.forEach((id, i) => {
    const el = $("step-" + id);
    el.dataset.n = String(i + 1);
    if ($("setup-steps").children[i] !== el) $("setup-steps").append(el);
  });

  // 1. Online
  stepState("online", isOnline ? "done" : "active");
  $("online-summary").textContent = isOnline ? (s.network.local ? "Local mode · " + s.network.origin : host(s)) : "";
  patch($("online-body"), JSON.stringify([{ ...s.network, detail: s.network.phase === "certificate" ? "" : s.network.detail }, ui.loginClicked, ui.funnelClicked]), () => onlineBody(s));

  // Connect Claude (after the passkey when there's no local approval)
  const claudeReady = isOnline && (touch || passkeyDone);
  stepState("claude", !claudeReady ? "todo" : isConnected ? "done" : "active");
  const client = (s.connections || [])[0];
  $("claude-summary").textContent = isConnected ? "Connected" : "";
  patch($("claude-body"), JSON.stringify([s.connector, s.connect_requests, claudeReady]), () => claudeReady ? claudeBody(s) : [h("p", { class: "muted" }, "Available once the steps above are done.")]);

  // 3. Passkey (optional with Touch ID)
  $("passkey-title").textContent = touch ? "Add a passkey" : "Create a passkey";
  const passkeyReady = touch ? isOnline && isConnected : isOnline;
  stepState("passkey", !passkeyReady ? "todo" : passkeyDone ? "done" : "active");
  $("passkey-summary").textContent = hasPasskey ? "Ready · " + s.passkeys[s.passkeys.length - 1].device
    : ui.passkey === "skipped" ? `Skipped · using ${W.local}` : touch ? "Optional" : "";
  patch($("passkey-body"), JSON.stringify([ui.passkey, ui.enroll, s.passkeys, touch]), () => passkeyBody(s));

  // Done
  const allDone = isOnline && isConnected && passkeyDone;
  $("setup-done").hidden = !allDone;
  patch($("setup-done"), "done" + hasPasskey + (desktop && desktop.autostart), () => [
    h("div", { class: "ready-head" }, h("div", { class: "seal small" }, check()), h("h2", {}, "Sesame is ready")),
    h("p", { class: "muted mt-8" }, "Open a chat in Claude and try your first session:"),
    tryPrompt(),
    h("p", { class: "faint small mt-12" }, hasPasskey
      ? "Claude shows you a link and a code. Approve it, and Claude carries on."
      : `Claude shows you a code. Approve it from the Sesame icon in the ${W.tray}, and Claude carries on.`),
    desktop ? autostartRow() : null,
    h("div", { class: "actions" }, h("button", { class: "btn primary", type: "button", onclick: () => { inSetup = false; go("dashboard"); } }, "Open dashboard", icon("arrow"))),
  ]);
}

function tryPrompt() {
  const text = "Use Sesame to show me what's on my Desktop.";
  return h("div", { class: "prompt" }, h("q", {}, text), copyButton(text));
}

function checklist(n) {
  const c = n.checks || {};
  const item = (ok, label, sub, wait) => h("li", { class: ok ? "ok" : wait ? "wait" : "" },
    h("span", { class: "mark" }, ok ? check() : wait ? spinner() : null),
    h("span", { class: "label" }, label, sub ? h("span", { class: "faint" }, " · " + sub) : null));
  const items = [
    item(true, "Signed in to Tailscale", n.account),
    item(c.magic_dns, "MagicDNS", c.magic_dns ? "" : "off"),
    item(c.https, "HTTPS certificates", c.https ? "" : "off"),
    item(c.funnel, "Funnel", c.funnel ? "" : "not allowed for this machine"),
  ];
  if (n.phase === "certificate") {
    items.push(h("li", { class: "wait" }, h("span", { class: "mark" }, spinner()),
      h("span", { class: "label" }, h("span", { id: "cert-what" }, "Requesting certificate from Tailscale…"), h("span", { class: "faint", id: "cert-elapsed" }, ""))));
  }
  return h("ul", { class: "checks mt-16" }, items);
}

// The certificate usually takes under a minute, sometimes longer: count the
// seconds so it's clear Sesame is working, and explain a long wait.
// Between attempts, say so ("trying again in 8 s") rather than counting up
// as if a request were out.
function tickCertificate() {
  const el = document.getElementById("cert-elapsed");
  if (!state || state.network.phase !== "certificate") { ui.certSince = 0; return; }
  if (!ui.certSince) ui.certSince = Date.now();
  if (!el) return;
  const n = state.network;
  const s = Math.floor((Date.now() - ui.certSince) / 1000);
  const retryIn = n.cert_retry_at ? Math.max(0, Math.ceil(n.cert_retry_at - Date.now() / 1000)) : 0;
  const attempt = n.cert_attempt > 1 ? ` (attempt ${n.cert_attempt})` : "";
  if (n.cert_retry_at && retryIn > 0) {
    $("cert-what").textContent = "Certificate not ready yet";
    el.textContent = ` · checking again in ${retryIn} s`;
  } else {
    $("cert-what").textContent = "Requesting certificate from Tailscale…" + attempt;
    el.textContent = " · " + (s < 60 ? s + " s" : Math.floor(s / 60) + " min " + String(s % 60).padStart(2, "0") + " s");
  }
  const slow = document.getElementById("cert-slow");
  if (slow) slow.hidden = s < 90;
}
setInterval(tickCertificate, 1000);

function onlineBody(s) {
  const n = s.network;
  switch (n.phase) {
    case "starting":
    case "connecting":
      return [waiting(n.phase === "starting" ? "Starting Tailscale…" : "Connecting to Tailscale…")];
    case "needs_login":
      return [
        h("p", { class: "muted" }, `Sesame uses Tailscale to give ${W.computer} a secure web address that Claude can reach. Sign in, or create a free account.`),
        h("div", { class: "actions" }, Object.assign(ext(n.login_url, "Sign in to Tailscale", "btn primary"), { onclick: () => { ui.loginClicked = true; setTimeout(render, 0); } })),
        ui.loginClicked ? waiting("Waiting for you to finish signing in…") : null,
      ];
    case "needs_approval":
      return [
        h("p", { class: "muted" }, `Your Tailscale network requires an admin to approve new devices. Approve ${W.computer} in the Tailscale admin console.`),
        h("div", { class: "actions" }, ext(s.fix.machines_url, "Open Tailscale machines", "btn primary")),
        waiting("Checking automatically…"),
      ];
    case "needs_funnel":
    case "certificate": {
      const out = [
        h("p", { class: "muted" }, n.phase === "certificate"
          ? "Everything's on. Tailscale is setting up your HTTPS certificate. Usually takes about a minute on first setup."
          : "Claude reaches Sesame through Tailscale Funnel, which needs these turned on for your tailnet:"),
        checklist(n),
      ];
      if (n.phase === "certificate") {
        out.push(h("div", { class: "callout mt-16", id: "cert-slow", hidden: true }, icon("info"),
          h("span", {}, "Taking longer than usual. Tailscale is still issuing the certificate and Sesame keeps checking. Nothing you need to do; if it's still waiting after a few minutes, check your connection or quit and reopen Sesame.")));
      }
      if (n.phase === "needs_funnel") {
        if (n.enable_url) {
          out.push(h("div", { class: "actions" },
            Object.assign(ext(n.enable_url, "Turn on Funnel in Tailscale", "btn primary"), { onclick: () => { ui.funnelClicked = true; setTimeout(render, 0); } })));
          out.push(ui.funnelClicked ? waiting(`Waiting for Tailscale… ${desktop ? "Sesame" : "this page"} updates by itself.`)
            : h("p", { class: "faint small mt-12" }, `Opens Tailscale, where one click turns on everything above. ${desktop ? "Sesame" : "This page"} updates by itself.`));
        } else if (n.enable_text) {
          out.push(h("div", { class: "callout warn mt-16" }, icon("info"), h("span", {}, n.enable_text)));
        }
        out.push(manualFix(s, !n.enable_url));
        out.push(h("p", { class: "faint small mt-16" },
          `Every HTTPS address goes into a public certificate log, so ${W.computer} uses a name that says nothing about it: `,
          h("span", { class: "mono" }, n.machine || "—"), "."));
      }
      return out;
    }
    case "error":
      return [h("div", { class: "callout err" }, icon("alert"), h("span", {}, "Sesame couldn't reach Tailscale. Check your internet connection, then quit and reopen Sesame.", n.detail ? h("span", { class: "faint" }, " (" + n.detail + ")") : null))];
    default:
      return [waiting("Starting…")];
  }
}

function manualFix(s, open) {
  const c = s.network.checks || {};
  const steps = [];
  if (!c.magic_dns || !c.https) {
    steps.push(h("li", {}, h("p", {}, "In Tailscale's DNS settings, turn on ", h("strong", {}, "MagicDNS"), " and ", h("strong", {}, "HTTPS certificates"), "."),
      h("div", { class: "actions mt-8" }, ext(s.fix.dns_url, "Open DNS settings", "btn small"))));
  }
  if (!c.funnel) {
    steps.push(h("li", {}, h("p", {}, "In your access policy, allow Funnel by adding this to the top level:"),
      h("div", { class: "copy block mt-8" }, h("code", {}, policySnippet), copyButton(policySnippet)),
      h("div", { class: "actions mt-8" }, ext(s.fix.policy_url, "Open access controls", "btn small"))));
  }
  const d = h("details", { class: "more" }, h("summary", {}, "Set it up yourself"), h("div", { class: "body" }, h("ol", { class: "steps" }, steps)));
  if (open) d.open = true;
  return d;
}

function claudeBody(s) {
  if (!online(s)) return [h("p", { class: "muted" }, "Available once Sesame is online.")];
  const url = s.connector.url;
  const mode = s.connector.mode;
  const reqs = s.connect_requests || [];
  if (reqs.length) {
    // Claude is asking: that's all that matters now.
    setTimeout(() => $("step-claude").scrollIntoView({ behavior: "smooth", block: "start" }), 50);
    return reqs.map((r) => incoming(r, s));
  }
  const out = [h("ol", { class: "steps" },
    h("li", {}, "In Claude, open ", h("strong", {}, "Customize → Connectors"), " and choose ", h("strong", {}, "Add custom connector"), ".",
      h("div", { class: "faint small" }, "On a Team or Enterprise plan, an owner adds it under Settings → Connectors.")),
    h("li", {}, "Name it ", h("strong", {}, "Sesame"), " and paste this URL:",
      h("div", { class: "copy mt-8" }, h("code", {}, url), copyButton(url))),
    mode === "oauth" ? h("li", {}, "Click ", h("strong", {}, "Add"), ". Claude opens a Sesame page to confirm the connection.")
      : mode === "key" ? h("li", {}, "Under ", h("strong", {}, "Request headers"), ", add the key from Settings → Claude → Advanced, then click Add.")
        : h("li", {}, "Click ", h("strong", {}, "Add"), ". Nothing else to enter.")),
  sketch(url)];
  out.push(waiting(mode === "oauth" ? "Waiting for Claude…" : "Waiting for Claude to connect…"));
  return out;
}

// A picture of Claude's dialog (not something to click): a small framed
// screenshot with a caption and a pointer at the field to paste into.
function sketch(url) {
  return h("figure", { class: "sketch", "aria-hidden": "true" },
    h("figcaption", {}, "What you'll see in Claude", h("span", { class: "tag-preview" }, "Preview")),
    h("div", { class: "shot" },
      h("div", { class: "chrome" }, h("i"), h("i"), h("i"), h("span", {}, "Claude")),
      h("div", { class: "win" },
        h("div", { class: "t" }, "Add custom connector"),
        h("div", { class: "fieldset" },
          h("div", { class: "f name" }, h("span", {}, "Name"), h("div", {}, "Sesame")),
          h("div", { class: "f hl" }, h("span", {}, "Remote MCP server URL"), h("div", {}, url),
            h("b", { class: "pin" }, "Paste here")),
          h("div", { class: "add" }, "Add")))));
}

function incoming(r, s) {
  const note = h("p", { class: "note", role: "status" });
  const approve = h("button", { class: "btn primary", type: "button", hidden: !s.touch_id.available }, icon("touch"), "Approve with " + W.local);
  const deny = h("button", { class: "btn quiet", type: "button" }, "Deny");
  approve.onclick = () => decide(r.id, true, approve, deny, note, "Connected. Claude is finishing up.");
  deny.onclick = () => decide(r.id, false, approve, deny, note);
  return h("div", { class: "incoming" },
    h("p", { class: "eyebrow" }, "Connection request"),
    h("p", { class: "mt-8" }, h("strong", {}, (r.client_name || "Claude") + " wants to connect."), " Check that the page Claude opened in your browser shows the same code, then approve."),
    h("div", { class: "code-tray" }, h("div", { class: "label" }, "Verification code"), h("div", { class: "code" }, r.code)),
    s.touch_id.available ? null : h("p", { class: "muted small mt-12" }, "Approve it with your passkey on the page Claude opened."),
    h("div", { class: "actions" }, approve, deny), note);
}

async function decide(id, approve, approveBtn, denyBtn, note, okText) {
  approveBtn.disabled = denyBtn.disabled = true;
  say(note, approve ? `Confirm with ${W.local}…` : "");
  try {
    await api(`requests/${encodeURIComponent(id)}/${approve ? "approve" : "deny"}`, {});
    say(note, "");
    toast(approve ? okText : "Denied.");
  } catch (e) {
    say(note, e.message, "err");
    approveBtn.disabled = false;
    denyBtn.disabled = false;
  }
  setTimeout(refresh, 600);
}

function passkeyBody(s) {
  const touch = s.touch_id.available;
  if (ui.passkey === "mac" && ui.enroll) {
    return [
      h("p", { class: "muted" }, "Finish creating your passkey in the browser tab that just opened, then come back here. Sesame moves on by itself."),
      waiting("Waiting for your passkey…"),
      h("div", { class: "actions" },
        h("a", { class: "btn", href: ui.enroll.link, target: "_blank", rel: "noopener noreferrer" }, "Open the tab again", icon("external")),
        h("button", { class: "btn quiet", type: "button", onclick: () => startEnroll("qr") }, "Use my phone instead")),
    ];
  }
  if (ui.passkey === "qr" && ui.enroll) {
    return [
      h("div", { class: "qr" },
        h("img", { src: ui.enroll.qr, alt: "QR code that adds your phone", width: 168, height: 168 }),
        h("div", { class: "how" }, h("ol", { class: "steps" },
          h("li", {}, "Scan this with your phone's camera and open the link."),
          h("li", {}, "Tap ", h("strong", {}, "Create passkey"), " and confirm with Face ID or Touch ID.")),
          h("p", { class: "faint small mt-12" }, "The code works once and expires " + until(ui.enroll.expires_at) + "."))),
      waiting("Waiting for your phone…"),
      h("div", { class: "actions" },
        copyButton(ui.enroll.link, "Copy link"),
        h("button", { class: "btn quiet", type: "button", onclick: () => { ui.passkey = "choose"; renderSetup(); } }, "Back")),
    ];
  }
  const note = h("p", { class: "note", role: "status" });
  const mac = h("button", { class: "option primary", type: "button" },
    h("span", { class: "title" }, icon("touch"), `Create a passkey on ${W.computer}`),
    h("span", { class: "muted" }, desktop && desktop.os === "darwin"
      ? "Uses Touch ID in your browser. With iCloud Keychain or a password manager, it syncs to your phone too."
      : "Uses your browser. If your passkeys sync, your phone can approve too."));
  const phone = h("button", { class: "option", type: "button" },
    h("span", { class: "title" }, icon("phone"), "Use my phone instead"),
    h("span", { class: "muted" }, "Scan a QR code. Works with any phone."));
  mac.onclick = () => startEnroll("mac", note);
  phone.onclick = () => startEnroll("qr", note);
  return [
    h("p", { class: "muted" }, touch
      ? `${W.local} already works when you're at ${W.computer}. Add a passkey to also approve from your phone, or from the link Claude shows in the chat.`
      : "A passkey lets you approve Claude's sessions with Face ID, Touch ID or your device's lock. You need one before Claude can connect."),
    h("div", { class: "choice" }, mac, phone),
    note,
    touch ? h("div", { class: "actions" }, h("button", { class: "btn quiet", type: "button", onclick: () => {
      ui.passkey = "skipped";
      try { localStorage.setItem("sesame_skip_passkey", "1"); } catch { /* ignore */ }
      renderSetup();
    } }, "Skip for now")) : null,
  ];
}

async function startEnroll(how, note) {
  try {
    const r = await api("phone/link", {});
    ui.enroll = r;
    ui.passkey = how;
    if (how === "mac") openLink(r.link);
    render();
  } catch (e) {
    if (note) say(note, e.message, "err");
  }
}

// "Open Sesame at login": a switch, on by default.
function autostartRow() {
  const input = h("input", { type: "checkbox", role: "switch", checked: !!desktop.autostart, id: "autostart" });
  input.onchange = async () => {
    try { await api("desktop/autostart", { on: input.checked }); }
    catch (e) { toast(e.message, "err"); input.checked = !input.checked; }
    refresh();
  };
  return h("label", { class: "switch-row", for: "autostart" },
    h("span", {}, h("span", { class: "t" }, "Open Sesame at login"),
      h("span", { class: "d" }, "Claude can only reach " + W.computer + " while Sesame is running.")),
    h("span", { class: "switch" }, input, h("span", { class: "knob", "aria-hidden": "true" })));
}

// ---------- dashboard ----------

let auditBefore = 0, auditDay = { lastDay: "" }, auditTop = null, sawSession = false;

function renderDashboard() {
  const s = state;
  const reqs = [...(s.connect_requests || []).map((r) => ({ ...r, kind: "connect" })), ...(s.pending || []).map((r) => ({ ...r, kind: "session" }))];
  patch($("dash-pending"), JSON.stringify(reqs.map((r) => r.id)), () => reqs.length ? [
    h("div", { class: "section-title" }, h("h2", {}, "Waiting for approval")),
    ...reqs.map((r) => pendingCard(r, s)),
  ] : []);

  const sess = s.sessions || [];
  $("revoke-all").hidden = sess.length < 2;
  patch($("session-list"), JSON.stringify(sess.map((x) => [x.id, x.last_used_at])), () => sess.length ? sess.map(sessionRow)
    : [h("p", { class: "empty" }, `No active sessions. When Claude asks to use ${W.computer}, the request shows up here.`)]);

  const showTry = !sawSession && !sess.length && !reqs.length;
  try { if (localStorage.getItem("sesame_try_dismissed") === "1") sawSession = true; } catch { /* ignore */ }
  patch($("try"), String(showTry && !sawSession), () => showTry && !sawSession ? [h("div", { class: "panel" },
    h("div", { class: "head-row" }, h("h2", {}, "Try your first session")),
    h("p", { class: "muted mt-8" }, "Open a chat in Claude and say:"),
    tryPrompt(),
    h("div", { class: "actions" }, h("button", { class: "btn quiet small", type: "button", onclick: () => {
      try { localStorage.setItem("sesame_try_dismissed", "1"); } catch { /* ignore */ }
      sawSession = true; renderDashboard();
    } }, "Dismiss")))] : []);
}

function pendingCard(r, s) {
  const note = h("p", { class: "note", role: "status" });
  const local = s.touch_id.available;
  const link = r.kind === "session" && s.request_base ? s.request_base + r.id : "";
  // Without local approval, sessions are approved with a passkey on the
  // request page; connection requests on the page Claude opened.
  const approve = local
    ? h("button", { class: "btn primary", type: "button" }, icon("touch"), "Approve with " + W.local)
    : h("button", { class: "btn primary", type: "button", hidden: !link }, "Approve in browser", icon("external"));
  const deny = h("button", { class: "btn quiet", type: "button" }, "Deny");
  approve.onclick = () => local
    ? decide(r.id, true, approve, deny, note, r.kind === "connect" ? "Approved. Claude is now connected." : "Approved. Claude carries on by itself.")
    : openLink(link);
  deny.onclick = () => decide(r.id, false, approve, deny, note);
  return h("div", { class: "panel pending-card" },
    h("div", { class: "head" }, h("p", { class: "eyebrow" }, r.kind === "connect" ? "Connection request" : "Session request"), h("span", { class: "faint small" }, ago(r.created_at))),
    r.kind === "connect"
      ? h("p", { class: "quote" }, (r.client_name || "Claude") + " wants to connect")
      : h("p", { class: "quote" }, r.reason ? "“" + r.reason + "”" : "No reason given"),
    h("div", { class: "code-tray mt-16" }, h("div", { class: "label" }, "Verification code"), h("div", { class: "code" }, r.code)),
    h("p", { class: "faint small mt-8" }, "Expires " + until(r.expires_at) + "."),
    h("div", { class: "actions" }, approve, deny), note);
}

function sessionRow(x) {
  const btn = h("button", { class: "btn small danger", type: "button" }, "End");
  btn.onclick = () => busy(btn, async () => {
    try { await api("sessions/" + encodeURIComponent(x.id) + "/revoke", {}); } catch { /* already gone */ }
    refresh();
  });
  return h("div", { class: "row" },
    h("div", { class: "main" },
      h("div", { class: "title" }, x.reason || "Session " + x.request_code),
      h("div", { class: "meta" }, `Since ${clock(x.created_at)} · approved with ${via[x.approved_via] || x.approved_via} · last used ${ago(x.last_used_at)} · ends ${until(x.idle_expires_at)} if idle`)),
    h("div", { class: "side" }, btn));
}

$("revoke-all").onclick = async () => {
  if (!await ask({ title: "End all sessions?", body: `Claude loses access to ${W.computer} right away.`, ok: "End all sessions", danger: true })) return;
  try { await api("sessions/revoke-all", {}); } finally { refresh(); }
};

function appendAudit(items) {
  if (items.length) auditBefore = items[items.length - 1].seq;
  if (items.some((e) => e.event === "session_started")) sawSession = true;
  $("audit-more-wrap").hidden = items.length < 50;
  if (!items.length && !$("audit-list").children.length) {
    $("audit-list").append(h("p", { class: "empty" }, "Nothing yet."));
    return;
  }
  $("audit-list").append(...activityRows(items, auditDay));
}

async function loadAudit(reset) {
  if (reset) { auditBefore = 0; auditDay = { lastDay: "" }; }
  let data;
  try { data = await api("audit" + (auditBefore && !reset ? "?before=" + auditBefore : "")); } catch { return; }
  if (reset) $("audit-list").replaceChildren();
  appendAudit(data.items || []);
}
$("audit-more").onclick = () => busy($("audit-more"), () => loadAudit(false));

// ---------- settings ----------

// Each settings panel keeps one message line across re-renders, so a
// confirmation isn't wiped by the refresh that follows it.
function section(id) {
  const el = $(id);
  if (!el._body) {
    el._body = h("div");
    el._note = h("p", { class: "note", role: "status" });
    el.replaceChildren(el._body, el._note);
  }
  return el;
}

function renderSettings() {
  const s = state;
  const c = section("set-claude"), m = section("set-methods"), n = section("set-network"), e = section("set-erase");
  patch(c._body, JSON.stringify([s.connector, s.connections, ui.keyShown]), () => settingsClaude(s, c._note));
  patch(m._body, JSON.stringify([s.passkeys, s.totp, s.touch_id, ui.totp, ui.enroll && ui.passkey]), () => settingsMethods(s, m._note));
  patch(n._body, JSON.stringify([s.network, s.limits]), () => settingsNetwork(s));
  patch(e._body, "erase" + W.computer, () => settingsErase(e._note));
  $("set-general-wrap").hidden = !desktop;
  if (desktop) patch($("set-general"), JSON.stringify(desktop), () => [autostartRow()]);
  $("footer").textContent = `Sesame ${s.version} · ${s.mode} mode · data in ${s.data_dir}`;
}

function settingsClaude(s, note) {
  const c = s.connector;
  const conns = s.connections || [];
  const modes = [
    ["oauth", "Sign in with Sesame", "Claude signs in once and you confirm it. Recommended."],
    ["key", "Key in a request header", "For Claude accounts with Request headers. Add the key below."],
    ["url", "URL only", "No sign-in: the secret URL is the only credential. Keep it private."],
  ];
  const keyRow = c.mode === "key" ? h("div", { class: "sub" },
    h("p", { class: "small muted" }, "Header ", h("code", {}, "Authorization"), " with this value:"),
    h("div", { class: "copy mt-8" }, h("code", {}, ui.keyShown ? "Bearer " + ui.keyShown : "Bearer ••••••••••••••••••••"),
      ui.keyShown ? copyButton("Bearer " + ui.keyShown) : null,
      h("button", { class: "btn small", type: "button", onclick: async () => {
        if (ui.keyShown) { ui.keyShown = ""; return renderSettings(); }
        try { ui.keyShown = (await api("connector/key", {})).key; renderSettings(); } catch (e) { say(note, e.message, "err"); }
      } }, ui.keyShown ? "Hide" : "Show"))) : null;
  return [
    h("div", { class: "set-row" }, h("div", { class: "main" },
      h("div", { class: "title" }, "Connector URL"),
      c.url ? h("div", { class: "copy mt-8" }, h("code", {}, c.url), copyButton(c.url)) : h("p", { class: "desc" }, "Shown once Sesame is online."),
      h("p", { class: "desc" }, "In Claude: Customize → Connectors → Add custom connector, named Sesame."))),
    h("div", { class: "set-row" }, h("div", { class: "main" },
      h("div", { class: "title" }, "Connected"),
      conns.length ? h("div", { class: "list sub" }, conns.map((g) => {
        const btn = h("button", { class: "btn small danger", type: "button" }, "Disconnect");
        btn.onclick = async () => {
          if (!await ask({ title: `Disconnect ${g.client}?`, body: "Claude will have to sign in again before it can ask for sessions.", ok: "Disconnect", danger: true })) return;
          try { await api("connections/" + encodeURIComponent(g.id) + "/revoke", {}); } catch (e) { say(note, e.message, "err"); }
          refresh();
        };
        return h("div", { class: "row" }, h("div", { class: "main" },
          h("div", { class: "title" }, g.client),
          h("div", { class: "meta" }, `Approved with ${via[g.approved_via] || g.approved_via} ${ago(g.created_at)} · last used ${ago(g.last_used_at)} · expires ${until(g.expires_at)} if unused`)),
          h("div", { class: "side" }, btn));
      })) : h("p", { class: "desc" }, c.mode === "oauth" ? "Nothing connected yet." : c.last_seen ? "Claude last connected " + ago(c.last_seen) + "." : "Claude hasn't connected yet."))),
    h("details", { class: "more" }, h("summary", {}, "Advanced"), h("div", { class: "body" },
      h("div", { class: "title" }, "How Claude signs in"),
      h("div", { class: "modes" }, modes.map(([m, t, d]) => {
        const input = h("input", { type: "radio", name: "mode", value: m, checked: c.mode === m });
        input.onchange = async () => {
          try { await api("connector/mode", { mode: m }); say(note, m === "oauth" ? "Done. If Claude was already connected, remove Sesame in Claude and add it again." : "Done.", "ok"); }
          catch (e) { say(note, e.message, "err"); }
          refresh();
        };
        return h("label", {}, input, h("span", { class: "t" }, t), h("span", { class: "d" }, d));
      })),
      keyRow,
      h("p", { class: "faint small mt-12" }, "Whichever you choose, every session still needs your approval."),
      h("hr", { class: "rule" }),
      h("div", { class: "title" }, "Replace URL and key"),
      h("p", { class: "desc" }, "If the URL or key may have leaked. Every session ends, Claude is signed out, and you add Sesame to Claude again."),
      h("div", { class: "actions" }, h("button", { class: "btn danger", type: "button", onclick: async () => {
        if (!await ask({ title: "Replace URL and key?", body: "Every active session ends and Claude is signed out. You'll add Sesame to Claude again with the new URL.", ok: "Replace", danger: true })) return;
        try { await api("connector/rotate", {}); ui.keyShown = ""; say(note, "Replaced. Remove the old Sesame connector in Claude and add the new URL.", "ok"); }
        catch (e) { say(note, e.message, "err"); }
        refresh();
      } }, "Replace URL and key…")))),
  ];
}

function settingsMethods(s, note) {
  const tid = s.touch_id;
  const keys = s.passkeys || [];
  const t = s.totp;
  const status = (on, onText, offText) => h("span", { class: "tag" }, h("span", { class: "dot " + (on ? "ok" : "") }), on ? onText : offText);

  const passkeyRows = keys.map((k) => {
    const btn = h("button", { class: "btn small danger", type: "button" }, "Remove");
    btn.onclick = async () => {
      if (!await ask({ title: "Remove this passkey?", body: `“${k.device}” won't be able to approve sessions any more.`, ok: "Remove", danger: true })) return;
      try { await api("passkeys/" + encodeURIComponent(k.id) + "/delete", {}); say(note, "Passkey removed.", "ok"); }
      catch (e) { say(note, e.message, "err"); }
      refresh();
    };
    return h("div", { class: "row" }, h("div", { class: "main" },
      h("div", { class: "title" }, k.device || "Passkey"),
      h("div", { class: "meta" }, `Added ${ago(k.created_at)} · last used ${ago(k.last_used_at)}`)), h("div", { class: "side" }, btn));
  });
  const addMac = h("button", { class: "btn small", type: "button" }, icon("touch"), "Add on " + W.computer);
  const addPhone = h("button", { class: "btn small", type: "button" }, icon("phone"), "Add a phone");
  addMac.onclick = () => busy(addMac, () => startEnroll("mac", note));
  addPhone.onclick = () => busy(addPhone, () => startEnroll("qr", note));
  const enrollPanel = ui.enroll && ui.passkey === "qr" && !inSetup ? h("div", { class: "inset sub" },
    h("div", { class: "qr" }, h("img", { src: ui.enroll.qr, alt: "QR code that adds your phone", width: 168, height: 168 }),
      h("div", { class: "how" }, h("p", {}, "Scan with your phone's camera, then tap ", h("strong", {}, "Create passkey"), "."),
        h("p", { class: "faint small" }, "Works once, expires " + until(ui.enroll.expires_at) + "."),
        h("div", { class: "actions" }, copyButton(ui.enroll.link, "Copy link"), h("button", { class: "btn quiet small", type: "button", onclick: () => { ui.enroll = null; renderSettings(); } }, "Done"))))) : null;

  let totpBody;
  if (ui.totp) {
    const input = h("input", { inputmode: "numeric", autocomplete: "one-time-code", maxlength: 7, placeholder: "123456", "aria-label": "Current code" });
    const confirmBtn = h("button", { class: "btn primary", type: "submit" }, "Confirm");
    const form = h("form", { class: "field mt-12" }, input, confirmBtn,
      h("button", { class: "btn quiet", type: "button", onclick: () => { ui.totp = null; renderSettings(); } }, "Cancel"));
    form.onsubmit = (ev) => {
      ev.preventDefault();
      busy(confirmBtn, async () => {
        try {
          await api("totp/confirm", { code: input.value });
          ui.totp = null;
          say(note, "Authenticator app is on. You can give Claude a 6-digit code to start a session.", "ok");
          refresh();
        } catch (e) { say(note, e.message, "err"); }
      });
    };
    totpBody = h("div", { class: "inset sub" }, h("div", { class: "qr" },
      h("img", { src: ui.totp.qr, alt: "QR code for your authenticator app", width: 168, height: 168 }),
      h("div", { class: "how" },
        h("p", { class: "small" }, "Scan with your authenticator app (Apple Passwords, 1Password, Google Authenticator…), or enter this key:"),
        h("div", { class: "copy mt-8" }, h("code", {}, ui.totp.secret), copyButton(ui.totp.secret.replace(/\s/g, ""))),
        h("p", { class: "small mt-12" }, "Then enter the code it shows:"), form)));
    setTimeout(() => input.focus(), 0);
  }
  const totpBtn = h("button", { class: "btn small", type: "button" }, t.enrolled ? "Replace" : "Set up");
  totpBtn.onclick = () => busy(totpBtn, async () => {
    try { ui.totp = await api("totp/begin", {}); renderSettings(); } catch (e) { say(note, e.message, "err"); }
  });
  const totpRemove = h("button", { class: "btn small danger", type: "button" }, "Remove");
  totpRemove.onclick = async () => {
    if (!await ask({ title: "Remove the authenticator app?", body: "Its codes stop working right away.", ok: "Remove", danger: true })) return;
    try { await api("totp/remove", {}); say(note, "Authenticator app removed.", "ok"); } catch (e) { say(note, e.message, "err"); }
    refresh();
  };

  return [
    h("p", { class: "small muted" }, "Use whichever is handy. The first one you use approves the request."),
    h("div", { class: "set-row mt-16" }, h("div", { class: "main" },
      h("div", { class: "title" }, (W.local || "Approval") + " on " + W.computer, status(tid.available, "On", "Unavailable")),
      h("p", { class: "desc" }, tid.available ? `Approve from the Sesame icon in the ${W.tray}, or from the dashboard. Nothing to set up.` : (tid.detail || "Not available on this computer.")))),
    h("div", { class: "set-row" }, h("div", { class: "main" },
      h("div", { class: "title" }, "Passkeys", status(keys.length > 0, keys.length === 1 ? "1 passkey" : keys.length + " passkeys", "None yet")),
      h("p", { class: "desc" }, "Approve from the link Claude shows in the chat, on your phone or in a browser."),
      s.approval_page === "tailnet" ? h("p", { class: "desc" }, "Approval pages are limited to your tailnet, so your phone needs Tailscale connected.") : null,
      keys.length ? h("div", { class: "list sub" }, passkeyRows) : null,
      h("div", { class: "actions" }, addMac, addPhone), enrollPanel)),
    h("div", { class: "set-row" }, h("div", { class: "main" },
      h("div", { class: "title" }, "Authenticator app", status(t.enrolled, "On", "Not set up")),
      h("p", { class: "desc" }, `Give Claude a 6-digit code and the session starts straight away, as in “connect to ${W.computer.replace("this", "my")}, 603501”. Handy in voice chats.`),
      totpBody || h("div", { class: "actions" }, totpBtn, t.enrolled ? totpRemove : null))),
  ];
}

function settingsNetwork(s) {
  const n = s.network;
  const rows = [["Status", n.phase === "ready" ? (n.local ? "Local mode" : "Online") : n.phase.replace(/_/g, " ")]];
  if (n.origin) rows.push(["Address", n.origin]);
  if (n.machine) rows.push(["Machine name", n.machine]);
  if (n.account) rows.push(["Tailscale account", n.account]);
  rows.push(["Sessions end", `after ${duration(s.limits.idle_seconds)} idle, ${duration(s.limits.max_seconds)} at most`]);
  return [
    h("dl", { class: "facts" }, rows.flatMap(([k, v]) => [h("dt", {}, k), h("dd", {}, v)])),
    n.local ? null : h("p", { class: "faint small mt-16" }, `Every HTTPS address goes into a public certificate log, so ${W.computer} uses a name that says nothing about it.`),
  ];
}

function settingsErase(note) {
  const btn = h("button", { class: "btn danger", type: "button" }, "Erase Sesame…");
  btn.onclick = async () => {
    if (!await ask({ title: "Erase Sesame and start over?", body: `This signs ${W.computer} out of Tailscale, deletes Sesame's data and ${W.keychain}, ends every session and restarts setup.`, ok: "Erase everything", danger: true })) return;
    busy(btn, async () => {
      try {
        await api("reset", {});
        clearInterval(timer);
        go("erased");
      } catch (e) { say(note, e.message, "err"); }
    }, "Erasing…");
  };
  return [
    h("p", { class: "muted" }, `Sign ${W.computer} out of Tailscale, delete Sesame's data and ${W.keychain}, and go through setup again.`),
    h("div", { class: "actions" }, btn),
  ];
}

// ---------- navigation ----------

function go(v) {
  view = v;
  for (const id of ["setup", "dashboard", "settings", "erased"]) $("view-" + id).hidden = id !== v;
  $("tabs").hidden = v === "setup" || v === "erased";
  for (const t of document.querySelectorAll(".tab")) t.setAttribute("aria-current", t.dataset.view === v ? "page" : "false");
  if (v === "erased") {
    $("erased-seal").replaceChildren(icon("check"));
    $("status-dot").className = "dot warn pulse";
    $("status-text").textContent = "Restarting";
    $("erased-text").textContent = desktop
      ? "Sesame is restarting and will open setup in a moment."
      : "Sesame is restarting, and a new setup page will open in a moment. You can close this tab.";
    $("erased-links").replaceChildren(ext(state.fix.machines_url, "Tailscale machines", "btn small"), ext(state.fix.policy_url, "Access controls", "btn small"));
    $("footer").textContent = "";
    return;
  }
  if (v === "dashboard" && auditTop === null) loadAudit(true);
  render();
  window.scrollTo(0, 0);
}
for (const t of document.querySelectorAll(".tab")) t.addEventListener("click", () => go(t.dataset.view));

function render() {
  if (!state || view === "erased") return;
  renderStatus();
  if (view === "setup") renderSetup();
  if (view === "dashboard") renderDashboard();
  if (view === "settings") renderSettings();
  $("footer").textContent = `Sesame ${state.version}` + (state.mode === "local" ? " · local mode" : "");
  if (view === "settings") $("footer").textContent = `Sesame ${state.version} · ${state.mode} mode · data in ${state.data_dir}`;
}

// ---------- loop ----------

async function refresh() {
  if (view === "erased") return; // Sesame is restarting; this page is done
  try {
    state = await api("state");
    $("offline").hidden = true;
    W = words(state.os);
    if (state.desktop && !desktop) {
      // The Wails runtime lets the app talk to this window (⌘, → Settings).
      import("/wails/runtime.js").catch(() => {});
      document.body.classList.add("desktop", "os-" + state.desktop.os);
      setCopier((text) => api("desktop/copy", { text }));
    }
    desktop = state.desktop;
  } catch {
    if (view === "erased") return;
    $("offline").hidden = false;
    $("offline").replaceChildren(icon("alert"), h("span", {}, "Sesame isn't running. Open Sesame again to reconnect."));
    $("status-dot").className = "dot err";
    $("status-text").textContent = "Not running";
    return;
  }
  if (inSetup === null) {
    inSetup = !state.setup_done;
    go(inSetup ? "setup" : "dashboard");
  } else {
    render();
  }
  if (view === "dashboard") {
    try {
      const top = await api("audit");
      const seq = top.items && top.items[0] ? top.items[0].seq : 0;
      if (seq !== auditTop) { auditTop = seq; loadAudit(true); }
    } catch { /* ignore */ }
  }
}

refresh();
const timer = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 2000);
document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") refresh(); });
