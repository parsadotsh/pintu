// Session Gate approval page. Deliberately thin: it shows state and runs
// WebAuthn ceremonies. Every decision is made by the Go server.
//
// Untrusted text (reasons, commands, file paths) is only ever inserted with
// textContent.

const base = location.pathname.replace(/[^/]*$/, "");
const $ = (id) => document.getElementById(id);
const isIOS = /iPhone|iPad|iPod/.test(navigator.userAgent) ||
  (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
const isStandalone = matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;

let uiToken = sessionStorage.getItem("sg_ui") || "";
let status = null;
let refreshTimer = null;
let auditBefore = 0;

// ---------- helpers ----------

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

async function api(path, { method = "GET", body, raw } = {}) {
  const headers = {};
  if (uiToken) headers["Authorization"] = "Bearer " + uiToken;
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(base + "api/" + path, {
    method, headers, body: body === undefined ? undefined : (raw ? body : JSON.stringify(body)),
    cache: "no-store", credentials: "omit",
  });
  let data = null;
  try { data = await res.json(); } catch { /* empty body */ }
  if (res.status === 401) { setToken(""); }
  if (!res.ok) {
    const err = new Error((data && data.error) || `Request failed (${res.status}).`);
    err.status = res.status;
    throw err;
  }
  return data;
}

function setToken(t) {
  uiToken = t;
  if (t) sessionStorage.setItem("sg_ui", t); else sessionStorage.removeItem("sg_ui");
  $("lock").hidden = !t;
}

function show(view) {
  for (const s of document.querySelectorAll(".view")) s.hidden = s.id !== "view-" + view;
  if (view !== "dashboard") stopRefresh();
  window.scrollTo(0, 0);
}

function say(id, text, kind = "") {
  const el = $(id);
  el.textContent = text || "";
  el.className = "msg " + kind;
}

function ago(iso) {
  const s = Math.round((Date.now() - new Date(iso)) / 1000);
  if (s < 45) return "just now";
  if (s < 90) return "a minute ago";
  if (s < 3600) return Math.round(s / 60) + " min ago";
  if (s < 86400) return Math.round(s / 3600) + " h ago";
  return new Date(iso).toLocaleString();
}

function until(iso) {
  const s = Math.round((new Date(iso) - Date.now()) / 1000);
  if (s <= 0) return "now";
  if (s < 90) return "in " + s + " s";
  if (s < 5400) return "in " + Math.round(s / 60) + " min";
  return "in " + (s / 3600).toFixed(1) + " h";
}

function clock(iso) {
  return new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

// ---------- WebAuthn (JSON <-> ArrayBuffer) ----------

const b64uToBuf = (s) => {
  s = s.replace(/-/g, "+").replace(/_/g, "/");
  const bin = atob(s + "===".slice((s.length + 3) % 4));
  return Uint8Array.from(bin, (c) => c.charCodeAt(0)).buffer;
};
const bufToB64u = (buf) => {
  let bin = "";
  for (const b of new Uint8Array(buf)) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
};

async function createPasskey(options) {
  const pk = options.publicKey;
  pk.challenge = b64uToBuf(pk.challenge);
  pk.user.id = b64uToBuf(pk.user.id);
  for (const c of pk.excludeCredentials || []) c.id = b64uToBuf(c.id);
  const cred = await navigator.credentials.create({ publicKey: pk });
  return {
    id: cred.id, rawId: bufToB64u(cred.rawId), type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: bufToB64u(cred.response.clientDataJSON),
      attestationObject: bufToB64u(cred.response.attestationObject),
      transports: cred.response.getTransports ? cred.response.getTransports() : [],
    },
  };
}

async function usePasskey(options) {
  const pk = options.publicKey;
  pk.challenge = b64uToBuf(pk.challenge);
  for (const c of pk.allowCredentials || []) c.id = b64uToBuf(c.id);
  const cred = await navigator.credentials.get({ publicKey: pk });
  return {
    id: cred.id, rawId: bufToB64u(cred.rawId), type: cred.type,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: bufToB64u(cred.response.clientDataJSON),
      authenticatorData: bufToB64u(cred.response.authenticatorData),
      signature: bufToB64u(cred.response.signature),
      userHandle: cred.response.userHandle ? bufToB64u(cred.response.userHandle) : undefined,
    },
  };
}

function passkeyError(e) {
  if (e && e.name === "NotAllowedError") return "Cancelled. Try again when you're ready.";
  if (e && e.name === "InvalidStateError") return "This device already has a Session Gate passkey.";
  return (e && e.message) || "Something went wrong.";
}

// Runs a passkey assertion bound to `action` (and `target`) on the server.
async function assertPasskey(action, target = "") {
  const begin = await api("auth/begin", { method: "POST", body: { action, target } });
  const assertion = await usePasskey(begin.options);
  const res = await api("auth/finish?ceremony=" + encodeURIComponent(begin.ceremony),
    { method: "POST", body: assertion });
  if (res.ui_token) setToken(res.ui_token);
  return res;
}

// ---------- views ----------

async function enroll(token) {
  show("enroll");
  $("enroll-btn").onclick = async () => {
    $("enroll-btn").disabled = true;
    say("enroll-msg", "Waiting for your passkey…");
    try {
      const begin = await api("enroll/begin", { method: "POST", body: { token } });
      const cred = await createPasskey(begin.options);
      const res = await api("enroll/finish?ceremony=" + encodeURIComponent(begin.ceremony),
        { method: "POST", body: cred });
      setToken(res.ui_token);
      history.replaceState(null, "", base);
      if (isIOS && !isStandalone) {
        show("install");
      } else {
        await dashboard();
      }
    } catch (e) {
      say("enroll-msg", passkeyError(e), "err");
      $("enroll-btn").disabled = false;
    }
  };
}

function locked() {
  show("locked");
  if (status && !status.enrolled) {
    $("locked-hint").textContent = "This phone isn't set up yet. On your computer, open Session Gate → Set up phone… and scan the QR code.";
    $("unlock-btn").hidden = true;
    return;
  }
  $("unlock-btn").hidden = false;
  $("unlock-btn").onclick = async () => {
    $("unlock-btn").disabled = true;
    say("unlock-msg", "");
    try {
      await assertPasskey("unlock");
      await dashboard();
    } catch (e) {
      say("unlock-msg", passkeyError(e), "err");
    } finally {
      $("unlock-btn").disabled = false;
    }
  };
}

async function approveView(id) {
  show("approve");
  let req;
  try {
    req = await api("requests/" + encodeURIComponent(id));
  } catch (e) {
    $("approve-actions").hidden = true;
    say("approve-msg", e.message, "err");
    showContinue();
    return;
  }
  $("approve-code").textContent = req.code;
  $("approve-reason").textContent = req.reason || "No reason given";
  $("approve-when").textContent = ago(req.created_at) + " · expires " + until(req.expires_at);
  $("approve-origin").textContent = req.origin || "unknown";

  if (req.state !== "pending") {
    $("approve-actions").hidden = true;
    const via = { passkey: " with a passkey", totp: " with an authenticator code", local: " on the computer (Touch ID)" }[req.approved_via] || "";
    const words = { approved: "already approved" + via, claimed: "already approved" + via, denied: "denied", expired: "expired" };
    say("approve-msg", "This request was " + (words[req.state] || req.state) + ".", req.state === "denied" || req.state === "expired" ? "err" : "ok");
    showContinue();
    return;
  }
  $("approve-actions").hidden = false;
  $("approve-btn").onclick = async () => {
    setBusy(true);
    say("approve-msg", "Confirm with your passkey…");
    try {
      await assertPasskey("approve", id);
      $("approve-actions").hidden = true;
      say("approve-msg", `Approved. Tell Claude you approved ${req.code}.`, "ok");
      showContinue();
    } catch (e) {
      say("approve-msg", passkeyError(e), "err");
    } finally {
      setBusy(false);
    }
  };
  $("deny-btn").onclick = async () => {
    setBusy(true);
    try {
      await api("requests/" + encodeURIComponent(id) + "/deny", { method: "POST", body: {} });
      $("approve-actions").hidden = true;
      say("approve-msg", "Denied. Claude can't use this request.", "ok");
      showContinue();
    } catch (e) {
      say("approve-msg", e.message, "err");
    } finally {
      setBusy(false);
    }
  };
}

function setBusy(b) {
  $("approve-btn").disabled = b;
  $("deny-btn").disabled = b;
}

function showContinue() {
  const btn = $("approve-continue");
  btn.hidden = false;
  btn.onclick = () => { history.replaceState(null, "", base); route(); };
}

// ---------- dashboard ----------

async function dashboard() {
  history.replaceState(null, "", base);
  show("dashboard");
  auditBefore = 0;
  $("audit-list").replaceChildren();
  await Promise.all([refresh(), loadAudit(), pushState()]);
  startRefresh();
}

function startRefresh() {
  stopRefresh();
  refreshTimer = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 5000);
}
function stopRefresh() { if (refreshTimer) clearInterval(refreshTimer); refreshTimer = null; }

async function refresh() {
  let ov;
  try {
    ov = await api("overview");
  } catch (e) {
    if (e.status === 401) { stopRefresh(); locked(); }
    return;
  }
  renderPending(ov.pending || []);
  renderSessions(ov.sessions || []);
}

function renderPending(list) {
  $("pending-section").hidden = list.length === 0;
  $("pending-list").replaceChildren(...list.map((r) => {
    const msg = h("p", { class: "msg" });
    const approve = h("button", { class: "secondary small", onclick: async () => {
      approve.disabled = deny.disabled = true;
      msg.textContent = "Confirm with your passkey…"; msg.className = "msg";
      try {
        await assertPasskey("approve", r.id);
        msg.textContent = `Approved. Tell Claude you approved ${r.code}.`; msg.className = "msg ok";
        setTimeout(refresh, 1500);
      } catch (e) {
        msg.textContent = passkeyError(e); msg.className = "msg err";
        approve.disabled = deny.disabled = false;
      }
    } }, "Approve");
    const deny = h("button", { class: "danger-ghost small", onclick: async () => {
      approve.disabled = deny.disabled = true;
      try { await api("requests/" + encodeURIComponent(r.id) + "/deny", { method: "POST", body: {} }); refresh(); }
      catch (e) { msg.textContent = e.message; msg.className = "msg err"; approve.disabled = deny.disabled = false; }
    } }, "Deny");
    return h("div", { class: "item" },
      h("div", { class: "top" }, h("span", { class: "title mono" }, r.code), h("span", { class: "meta" }, ago(r.created_at))),
      h("div", { class: "body" }, r.reason || "No reason given"),
      h("div", { class: "meta" }, "From " + (r.origin || "unknown") + " · expires " + until(r.expires_at)),
      h("div", { class: "actions" }, approve, deny),
      msg);
  }));
}

function renderSessions(list) {
  $("revoke-all").hidden = list.length < 2;
  if (list.length === 0) {
    $("session-list").replaceChildren(h("div", { class: "empty" }, "No active sessions."));
    return;
  }
  $("session-list").replaceChildren(...list.map((s) => {
    const btn = h("button", { class: "danger-ghost small", onclick: async () => {
      btn.disabled = true;
      try { await api("sessions/" + encodeURIComponent(s.id) + "/revoke", { method: "POST", body: {} }); } catch { /* already gone */ }
      refresh();
    } }, "Revoke");
    return h("div", { class: "item" },
      h("div", { class: "top" }, h("span", { class: "title mono" }, s.request_code), h("span", { class: "meta" }, "since " + clock(s.created_at))),
      s.reason ? h("div", { class: "body" }, s.reason) : null,
      h("div", { class: "meta" }, `Approved via ${s.approved_via} · last used ${ago(s.last_used_at)} · ends ${until(s.idle_expires_at)} if idle`),
      h("div", { class: "actions" }, btn));
  }));
}

$("revoke-all").onclick = async () => {
  if (!confirm("End every active session now?")) return;
  try { await api("sessions/revoke-all", { method: "POST", body: {} }); } finally { refresh(); }
};

const eventLabels = {
  tool_call: "Tool call", session_requested: "Requested", session_approved: "Approved",
  session_denied: "Denied", session_started: "Session started", session_ended: "Session ended",
  auth_failed: "Auth failure", lockout: "Lockout", setup: "Setup",
};

async function loadAudit() {
  let data;
  try { data = await api("audit" + (auditBefore ? "?before=" + auditBefore : "")); }
  catch { return; }
  const items = data.items || [];
  if (items.length) auditBefore = items[items.length - 1].seq;
  $("audit-more").hidden = items.length < 50;
  if (!items.length && !$("audit-list").children.length) {
    $("audit-list").append(h("div", { class: "empty" }, "Nothing yet."));
    return;
  }
  $("audit-list").append(...items.map((e) => {
    const label = e.tool || eventLabels[e.event] || e.event;
    const detail = [];
    if (e.detail && e.detail.exit_code !== undefined) detail.push("exit " + e.detail.exit_code);
    if (e.detail && e.detail.timed_out) detail.push("timed out");
    if (e.duration_ms) detail.push((e.duration_ms / 1000).toFixed(1) + " s");
    if (e.source) detail.push(e.source);
    return h("div", { class: "item" },
      h("div", { class: "top" },
        h("span", {}, h("span", { class: "badge " + e.outcome }, label)),
        h("span", { class: "meta" }, new Date(e.time).toLocaleString())),
      h("div", { class: "summary" + (e.tool === "run_command" ? " code" : "") }, e.summary),
      detail.length ? h("div", { class: "meta" }, detail.join(" · ")) : null);
  }));
}
$("audit-more").onclick = loadAudit;

// ---------- notifications ----------

async function pushState() {
  const statusEl = $("push-status");
  $("push-enable").hidden = $("push-test").hidden = true;
  if (!("serviceWorker" in navigator) || !("PushManager" in window)) {
    statusEl.textContent = isIOS && !isStandalone
      ? "To get notifications, add Session Gate to your Home Screen (Share → Add to Home Screen) and open it from there."
      : "This browser doesn't support notifications.";
    return;
  }
  const reg = await navigator.serviceWorker.ready;
  const sub = await reg.pushManager.getSubscription();
  if (sub && Notification.permission === "granted") {
    statusEl.textContent = "On for this device. You'll be notified when Claude asks for a session.";
    $("push-test").hidden = false;
    // Re-send in case the server lost it (e.g. data reset); idempotent.
    api("push/subscribe", { method: "POST", body: sub.toJSON() }).catch(() => {});
  } else if (Notification.permission === "denied") {
    statusEl.textContent = "Notifications are blocked for Session Gate. Allow them in Settings, then come back.";
  } else {
    statusEl.textContent = "Off. Turn them on to get approval requests on this device.";
    $("push-enable").hidden = false;
  }
}

$("push-enable").onclick = async () => {
  say("push-msg", "");
  try {
    const perm = await Notification.requestPermission();
    if (perm !== "granted") { say("push-msg", "Notifications were not allowed.", "err"); return pushState(); }
    const reg = await navigator.serviceWorker.ready;
    const sub = await reg.pushManager.subscribe({
      userVisibleOnly: true, applicationServerKey: b64uToBuf(status.vapid_public_key),
    });
    await api("push/subscribe", { method: "POST", body: sub.toJSON() });
    say("push-msg", "Notifications are on.", "ok");
  } catch (e) {
    say("push-msg", e.message || "Could not turn on notifications.", "err");
  }
  pushState();
};

$("push-test").onclick = async () => {
  say("push-msg", "Sending…");
  try {
    const r = await api("push/test", { method: "POST", body: {} });
    say("push-msg", r.sent ? "Sent. It should arrive in a few seconds." : "No device accepted the notification.", r.sent ? "ok" : "err");
  } catch (e) { say("push-msg", e.message, "err"); }
};

$("lock").onclick = async () => {
  try { await api("lock", { method: "POST", body: {} }); } catch { /* ignore */ }
  setToken("");
  locked();
};

// ---------- routing ----------

async function route() {
  const params = new URLSearchParams(location.search);
  const hash = new URLSearchParams(location.hash.slice(1));
  if (hash.get("enroll")) return enroll(hash.get("enroll"));
  if (params.get("r")) return approveView(params.get("r"));
  if (uiToken) {
    try { await api("overview"); return dashboard(); } catch { /* fall through */ }
  }
  locked();
}

async function main() {
  setToken(uiToken);
  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register(base + "sw.js", { scope: base }).catch(() => {});
    // A notification tap while the app is open navigates this window.
  }
  try { status = await api("status"); } catch { status = { enrolled: true }; }
  await route();
}

main();
