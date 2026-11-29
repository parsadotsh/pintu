// Session Gate setup page (loopback only). Untrusted text is only ever
// inserted with textContent.

const $ = (id) => document.getElementById(id);
let state = null;
let auditBefore = 0;
let knownPasskeys = -1;
let keyRevealed = "";

function h(tag, attrs = {}, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (v !== false && v != null) el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

async function api(path, body) {
  const opts = { cache: "no-store", credentials: "same-origin" };
  if (body !== undefined) {
    opts.method = "POST";
    opts.headers = { "Content-Type": "application/json" };
    opts.body = JSON.stringify(body);
  }
  const res = await fetch("/api/" + path, opts);
  let data = null;
  try { data = await res.json(); } catch { /* empty */ }
  if (!res.ok) throw new Error((data && data.error) || `Request failed (${res.status}).`);
  return data;
}

function say(id, text, kind = "") {
  const el = $(id);
  el.textContent = text || "";
  el.className = "msg " + kind;
  el.dataset.sticky = "1";
  clearTimeout(el._t);
  el._t = setTimeout(() => { delete el.dataset.sticky; }, 6000);
}

const ago = (iso) => {
  const s = Math.round((Date.now() - new Date(iso)) / 1000);
  if (s < 45) return "just now";
  if (s < 3600) return Math.max(1, Math.round(s / 60)) + " min ago";
  if (s < 86400) return Math.round(s / 3600) + " h ago";
  return new Date(iso).toLocaleDateString();
};
const until = (iso) => {
  const s = Math.round((new Date(iso) - Date.now()) / 1000);
  if (s <= 0) return "now";
  if (s < 90) return "in " + s + " s";
  if (s < 5400) return "in " + Math.round(s / 60) + " min";
  return "in " + (s / 3600).toFixed(1) + " h";
};
const via = { passkey: "passkey", totp: "authenticator code", local: "Touch ID" };

function markStep(id, done) {
  $(id).classList.toggle("done", done);
  $(id).querySelector(".check").hidden = !done;
}

// ---------- render ----------

function render() {
  const s = state;
  const net = s.network || {};
  const online = net.phase === "ready";

  // 1. Network
  $("net-message").textContent = online
    ? (s.mode === "local" ? (net.message || "Local mode.") + " " + net.origin : "Online at " + net.origin + (net.message ? " — " + net.message : ""))
    : (net.message || "Starting…");
  $("net-login").hidden = !net.login_url;
  if (net.login_url) $("net-login").href = net.login_url;
  $("net-fix").hidden = !net.fix_url;
  if (net.fix_url) $("net-fix").href = net.fix_url;
  markStep("step-network", online);

  // 2. Phone
  $("tailnet-note").hidden = s.approval_page !== "tailnet" || s.mode === "local";
  const pk = s.passkeys || [];
  if (knownPasskeys >= 0 && pk.length > knownPasskeys) {
    $("phone-qr").hidden = true;
    say("phone-msg", "Phone connected. If it's an iPhone, add Session Gate to the Home Screen and turn on notifications there.", "ok");
  }
  knownPasskeys = pk.length;
  $("passkeys").replaceChildren(...(pk.length ? pk.map((k) => h("div", { class: "item" },
    h("div", { class: "top" },
      h("span", { class: "title" }, k.device || "Passkey"),
      h("button", { class: "danger-ghost small", onclick: () => removePasskey(k) }, "Remove")),
    h("div", { class: "meta" }, "Added " + ago(k.created_at) + " · last used " + ago(k.last_used_at)))) :
    [h("div", { class: "empty" }, "No phone connected yet.")]));
  $("phone-add").textContent = pk.length ? "Connect another phone" : "Connect a phone";
  $("phone-add").disabled = !online;

  const devs = s.push_devices || [];
  $("push-devices").replaceChildren(...(devs.length ? devs.map((d) => h("div", { class: "item" },
    h("div", { class: "top" },
      h("span", { class: "title" }, d.device || "Device"),
      h("button", { class: "ghost small", onclick: async () => { await api("push/" + d.id + "/delete", {}); refresh(); } }, "Remove")),
    h("div", { class: "meta" }, "Since " + ago(d.created_at)))) :
    [h("div", { class: "empty" }, pk.length ? "No device has notifications on yet. Open Session Gate on your phone and tap Turn on notifications." : "Connect a phone first.")]));
  $("push-test").hidden = devs.length === 0;
  markStep("step-phone", pk.length > 0 && devs.length > 0);

  // 3. Claude
  const c = s.connector || {};
  $("claude-wait").hidden = !!c.url;
  $("claude-ready").hidden = !c.url;
  $("mcp-url").textContent = c.url || "";
  for (const r of document.querySelectorAll('input[name="mode"]')) r.checked = r.value === c.mode;
  for (const m of ["oauth", "key", "url"]) {
    for (const el of document.querySelectorAll(".mode-" + m)) el.hidden = c.mode !== m;
  }
  const conns = s.connections || [];
  $("connections").replaceChildren(...(conns.length ? conns.map((g) => h("div", { class: "item" },
    h("div", { class: "top" },
      h("span", { class: "title" }, g.client),
      h("button", { class: "danger-ghost small", onclick: async () => {
        if (!confirm(`Disconnect ${g.client}? Claude will have to sign in again.`)) return;
        try { await api("connections/" + encodeURIComponent(g.id) + "/revoke", {}); } catch (e) { say("claude-msg", e.message, "err"); }
        refresh();
      } }, "Disconnect")),
    h("div", { class: "meta" }, `Approved with ${via[g.approved_via] || g.approved_via} ${ago(g.created_at)} · last used ${ago(g.last_used_at)} · expires ${until(g.expires_at)} if unused`))) :
    [h("div", { class: "empty" }, "Nothing connected yet.")]));
  if (c.last_seen && !$("claude-msg").dataset.sticky) {
    $("claude-msg").className = "msg ok";
    $("claude-msg").textContent = "Claude last connected " + ago(c.last_seen) + ".";
  }
  markStep("step-claude", !!c.url && !!c.last_seen);

  // 4. More methods
  const t = s.totp || {};
  $("totp-status").textContent = t.enrolled ? "On" : "Off";
  $("totp-status").className = "badge" + (t.enrolled ? " ok" : "");
  $("totp-begin").textContent = t.enrolled ? "Replace" : "Set up";
  $("totp-remove").hidden = !t.enrolled;
  const tid = s.touch_id || {};
  $("touch-status").textContent = tid.available ? "On" : "Unavailable";
  $("touch-status").className = "badge" + (tid.available ? " ok" : "");
  $("touch-detail").textContent = tid.available
    ? "Approve from the Session Gate menu-bar icon, or below. Nothing to set up."
    : (tid.detail || "Not available on this computer.");

  // Overall
  const ready = online && pk.length > 0 && !!c.url;
  $("overall").textContent = ready ? "Ready" : "Setup needed";
  $("overall").className = "pill " + (ready ? "ok" : "warn");

  renderSessions();
  $("footer").textContent = `Session Gate ${s.version} · ${s.mode} mode · data in ${s.data_dir} · sessions end after ${fmtDur(s.limits.idle)} idle, ${fmtDur(s.limits.max)} at most`;
}

function fmtDur(go) {
  // Go durations like "1h0m0s" → "1 h", "45m0s" → "45 min"
  const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:[\d.]+s)?$/.exec(go || "");
  if (!m) return go;
  const hh = +(m[1] || 0), mm = +(m[2] || 0);
  if (hh && !mm) return hh + " h";
  if (!hh) return mm + " min";
  return hh + " h " + mm + " min";
}

function renderSessions() {
  const s = state;
  const pend = [
    ...(s.connect_requests || []).map((r) => ({ id: r.id, code: r.code, created_at: r.created_at, expires_at: r.expires_at, origin: r.origin,
      title: "Connect Claude: " + r.code, reason: (r.client_name || "Claude") + " wants to connect. Each session will still need your approval." })),
    ...(s.pending || []).map((r) => ({ ...r, title: "Session: " + r.code })),
  ];
  $("pending-list").replaceChildren(...pend.map((r) => {
    const msg = h("p", { class: "msg" });
    const approve = h("button", { class: "secondary small", disabled: !(s.touch_id || {}).available, onclick: async () => {
      approve.disabled = deny.disabled = true;
      msg.textContent = "Confirm with Touch ID…"; msg.className = "msg";
      try {
        await api("requests/" + r.id + "/approve", {});
        msg.textContent = r.id.startsWith("auth_") ? "Approved. Claude is now connected." : `Approved. Tell Claude you approved ${r.code}.`;
        msg.className = "msg ok";
      } catch (e) { msg.textContent = e.message; msg.className = "msg err"; approve.disabled = deny.disabled = false; }
      setTimeout(refresh, 1200);
    } }, "Approve with Touch ID");
    const deny = h("button", { class: "danger-ghost small", onclick: async () => {
      try { await api("requests/" + r.id + "/deny", {}); } catch (e) { msg.textContent = e.message; msg.className = "msg err"; }
      refresh();
    } }, "Deny");
    return h("div", { class: "item" },
      h("div", { class: "top" }, h("span", { class: "title mono" }, r.title), h("span", { class: "meta" }, ago(r.created_at))),
      h("div", { class: "body" }, r.reason || "No reason given"),
      h("div", { class: "meta" }, "From " + (r.origin || "unknown") + " · expires " + until(r.expires_at)),
      h("div", { class: "actions" }, approve, deny), msg);
  }));
  const sess = s.sessions || [];
  $("revoke-all").hidden = sess.length < 2;
  $("session-list").replaceChildren(...(sess.length ? sess.map((x) => h("div", { class: "item" },
    h("div", { class: "top" },
      h("span", { class: "title mono" }, x.request_code),
      h("button", { class: "danger-ghost small", onclick: async () => {
        try { await api("sessions/" + x.id + "/revoke", {}); } catch { /* gone */ }
        refresh();
      } }, "Revoke")),
    x.reason ? h("div", { class: "body" }, x.reason) : null,
    h("div", { class: "meta" }, `Approved with ${via[x.approved_via] || x.approved_via} · last used ${ago(x.last_used_at)} · ends ${until(x.idle_expires_at)} if idle`))) :
    (pend.length ? [] : [h("div", { class: "empty" }, "No active sessions.")])));
}

// ---------- actions ----------

$("phone-add").onclick = async () => {
  say("phone-msg", "");
  $("phone-add").disabled = true;
  try {
    const r = await api("phone/link", {});
    $("phone-qr-img").src = r.qr;
    $("phone-qr-exp").textContent = until(r.expires_at);
    $("phone-copy").onclick = async () => { await navigator.clipboard.writeText(r.link); say("phone-msg", "Link copied. Open it on your phone.", "ok"); };
    $("phone-qr").hidden = false;
  } catch (e) {
    say("phone-msg", e.message, "err");
  } finally {
    $("phone-add").disabled = false;
  }
};

async function removePasskey(k) {
  if (!confirm(`Remove the passkey on “${k.device}”? That phone will no longer be able to approve sessions.`)) return;
  try { await api("passkeys/" + encodeURIComponent(k.id) + "/delete", {}); say("phone-msg", "Passkey removed.", "ok"); }
  catch (e) { say("phone-msg", e.message, "err"); }
  refresh();
}

$("push-test").onclick = async () => {
  say("phone-msg", "Sending…");
  try {
    const r = await api("push/test", {});
    say("phone-msg", r.sent ? `Sent to ${r.sent} device(s).` : "No device accepted the notification.", r.sent ? "ok" : "err");
  } catch (e) { say("phone-msg", e.message, "err"); }
};

for (const btn of document.querySelectorAll("[data-copy]")) {
  btn.addEventListener("click", async () => {
    await navigator.clipboard.writeText($(btn.dataset.copy).textContent);
    const old = btn.textContent;
    btn.textContent = "Copied";
    setTimeout(() => { btn.textContent = old; }, 1500);
  });
}

$("key-reveal").onclick = async () => {
  if (keyRevealed) {
    keyRevealed = "";
    $("key-value").textContent = "Bearer ••••••••••••••••";
    $("key-reveal").textContent = "Show";
    $("key-copy").hidden = true;
    return;
  }
  try {
    const r = await api("connector/key", {});
    keyRevealed = r.key;
    $("key-value").textContent = "Bearer " + r.key;
    $("key-reveal").textContent = "Hide";
    $("key-copy").hidden = false;
  } catch (e) { say("claude-msg", e.message, "err"); }
};

for (const radio of document.querySelectorAll('input[name="mode"]')) {
  radio.addEventListener("change", async (ev) => {
    const mode = ev.target.value;
    const msg = {
      oauth: "Claude now signs in with your approval. If the connector was already added, remove it in Claude and add it again.",
      key: "Claude must now send the key header.",
      url: "Claude can now connect with the URL alone.",
    }[mode];
    try { await api("connector/mode", { mode }); say("claude-msg", msg, "ok"); }
    catch (e) { say("claude-msg", e.message, "err"); }
    refresh();
  });
}

$("rotate").onclick = async () => {
  if (!confirm("Replace the connector URL and key? Every active session ends, and you'll need to add the connector to Claude again.")) return;
  try {
    await api("connector/rotate", {});
    keyRevealed = "";
    $("key-value").textContent = "Bearer ••••••••••••••••";
    $("key-reveal").textContent = "Show";
    $("key-copy").hidden = true;
    say("claude-msg", "Replaced. Remove the old connector in Claude and add the new URL.", "ok");
  } catch (e) { say("claude-msg", e.message, "err"); }
  refresh();
};

$("totp-begin").onclick = async () => {
  say("more-msg", "");
  try {
    const r = await api("totp/begin", {});
    $("totp-qr").src = r.qr;
    $("totp-secret").textContent = r.secret;
    $("totp-setup").hidden = false;
    $("totp-code").value = "";
    $("totp-code").focus();
  } catch (e) { say("more-msg", e.message, "err"); }
};

$("totp-form").onsubmit = async (ev) => {
  ev.preventDefault();
  try {
    await api("totp/confirm", { code: $("totp-code").value });
    $("totp-setup").hidden = true;
    say("more-msg", "Authenticator app set up. You can now give Claude a code instead of approving on your phone.", "ok");
  } catch (e) { say("more-msg", e.message, "err"); }
  refresh();
};

$("totp-remove").onclick = async () => {
  if (!confirm("Remove the authenticator app? Codes from it will stop working.")) return;
  try { await api("totp/remove", {}); say("more-msg", "Authenticator app removed.", "ok"); }
  catch (e) { say("more-msg", e.message, "err"); }
  refresh();
};

$("revoke-all").onclick = async () => {
  if (!confirm("End every active session now?")) return;
  try { await api("sessions/revoke-all", {}); } finally { refresh(); }
};

// ---------- activity ----------

const eventLabels = {
  tool_call: "Tool call", session_requested: "Requested", session_approved: "Approved",
  session_denied: "Denied", session_started: "Session started", session_ended: "Session ended",
  auth_failed: "Auth failure", lockout: "Lockout", setup: "Setup", connection: "Connection",
};

async function loadAudit(reset) {
  if (reset) { auditBefore = 0; $("audit-list").replaceChildren(); }
  let data;
  try { data = await api("audit" + (auditBefore ? "?before=" + auditBefore : "")); } catch { return; }
  const items = data.items || [];
  if (items.length) auditBefore = items[items.length - 1].seq;
  $("audit-more").hidden = items.length < 50;
  if (!items.length && !$("audit-list").children.length) {
    $("audit-list").append(h("div", { class: "empty" }, "Nothing yet."));
    return;
  }
  $("audit-list").append(...items.map((e) => {
    const detail = [];
    if (e.detail && e.detail.exit_code !== undefined) detail.push("exit " + e.detail.exit_code);
    if (e.detail && e.detail.timed_out) detail.push("timed out");
    if (e.duration_ms) detail.push((e.duration_ms / 1000).toFixed(1) + " s");
    if (e.source) detail.push(e.source);
    return h("div", { class: "item" },
      h("div", { class: "top" },
        h("span", {}, h("span", { class: "badge " + e.outcome }, e.tool || eventLabels[e.event] || e.event)),
        h("span", { class: "meta" }, new Date(e.time).toLocaleString())),
      h("div", { class: "summary" + (e.tool === "run_command" ? " code" : "") }, e.summary),
      detail.length ? h("div", { class: "meta" }, detail.join(" · ")) : null);
  }));
}
$("audit-more").onclick = () => loadAudit(false);

// ---------- loop ----------

let lastAuditTop = null;
async function refresh() {
  try {
    state = await api("state");
    render();
  } catch (e) {
    $("overall").textContent = "Disconnected";
    $("overall").className = "pill warn";
    return;
  }
  // Reload the activity list when something new happened.
  try {
    const top = await api("audit");
    const seq = top.items && top.items[0] ? top.items[0].seq : 0;
    if (seq !== lastAuditTop) { lastAuditTop = seq; loadAudit(true); }
  } catch { /* ignore */ }
}

refresh();
setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 2000);
