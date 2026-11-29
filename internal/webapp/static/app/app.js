// Sesame: the phone page (bookmark or Home Screen). Creates passkeys, and
// once unlocked with one, shows requests, sessions and activity. Every
// decision is made by the server.

import { $, h, icon, client, say, busy, ago, until, clock, activityRows, viaShort, isMobile, ask, keys } from "/assets/ui.js";
import { createPasskey, usePasskey, passkeyError, passkeysSupported } from "/assets/webauthn.js";

const base = location.pathname.replace(/[^/]*$/, "");
let uiToken = sessionStorage.getItem("sesame_ui") || "";
const api = client(base + "api/", { headers: () => (uiToken ? { Authorization: "Bearer " + uiToken } : {}) });
let refreshTimer = null;
let auditBefore = 0;
let auditDay = { lastDay: "" };

function setToken(t) {
  uiToken = t;
  try { if (t) sessionStorage.setItem("sesame_ui", t); else sessionStorage.removeItem("sesame_ui"); } catch { /* private mode */ }
  $("lock").hidden = !t;
}

function show(view) {
  for (const s of document.querySelectorAll("main > section")) s.hidden = s.id !== "view-" + view;
  if (view !== "dashboard") stopRefresh();
}

// Unregister the service worker earlier versions installed (Web Push).
if ("serviceWorker" in navigator) {
  navigator.serviceWorker.getRegistrations().then((rs) => rs.forEach((r) => r.unregister())).catch(() => {});
}

async function assertPasskey(action, target = "") {
  const begin = await api("auth/begin", { action, target });
  const assertion = await usePasskey(begin.options);
  const res = await api("auth/finish?ceremony=" + encodeURIComponent(begin.ceremony), assertion);
  if (res.ui_token) setToken(res.ui_token);
  return res;
}

// ---------- enrolment ----------

function enroll(token) {
  show("enroll");
  if (!isMobile) {
    const mac = /Mac/.test(navigator.platform);
    $("enroll-title").textContent = mac ? "Create a passkey on this Mac" : "Create a passkey on this computer";
    $("enroll-body").textContent = (mac ? "You'll approve Claude's sessions with Touch ID." : "You'll approve Claude's sessions with this computer's passkey.") +
      " If your passkeys sync (iCloud Keychain or a password manager), your phone can approve too.";
  }
  if (!passkeysSupported()) {
    $("enroll-btn").disabled = true;
    say($("enroll-msg"), "This browser can't create passkeys. Try Safari or Chrome.", "err");
    return;
  }
  $("enroll-btn").onclick = () => busy($("enroll-btn"), async () => {
    say($("enroll-msg"), "");
    try {
      const begin = await api("enroll/begin", { token });
      const cred = await createPasskey(begin.options);
      const res = await api("enroll/finish?ceremony=" + encodeURIComponent(begin.ceremony), cred);
      setToken(res.ui_token);
      history.replaceState(null, "", base);
      created();
    } catch (e) {
      say($("enroll-msg"), passkeyError(e), "err");
    }
  }, "Waiting for passkey…");
}

function created() {
  show("created");
  $("created-seal").replaceChildren(icon("check"));
  $("created-tip-icon").replaceChildren(icon("info"));
  if (!isMobile) {
    $("created-body").textContent = "This computer can now approve Claude's sessions. You can close this tab and go back to Sesame.";
    $("created-tip").hidden = true;
    $("created-actions").hidden = true;
    $("lock").hidden = true;
    return;
  }
  $("created-open").onclick = () => dashboard();
}

// ---------- locked ----------

function locked(enrolled) {
  setToken("");
  show("locked");
  if (!enrolled) {
    $("locked-title").textContent = "Not set up yet";
    $("locked-body").textContent = "Open Sesame on your computer and add a passkey from there.";
    $("locked-actions").hidden = true;
    return;
  }
  $("unlock-btn").onclick = () => busy($("unlock-btn"), async () => {
    say($("unlock-msg"), "");
    try {
      await assertPasskey("unlock");
      await dashboard();
    } catch (e) {
      say($("unlock-msg"), passkeyError(e), "err");
    }
  }, "Waiting for passkey…");
}

// ---------- dashboard ----------

async function dashboard() {
  history.replaceState(null, "", base);
  show("dashboard");
  auditBefore = 0;
  auditDay = { lastDay: "" };
  $("audit-list").replaceChildren();
  await Promise.all([refresh(), loadAudit()]);
  stopRefresh();
  refreshTimer = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 4000);
}
function stopRefresh() { clearInterval(refreshTimer); refreshTimer = null; }

let lastTop = null;
async function refresh() {
  let ov;
  try {
    ov = await api("overview");
  } catch (e) {
    if (e.status === 401) locked(true);
    return;
  }
  renderPending(ov.pending || []);
  renderSessions(ov.sessions || []);
  // New activity: reload the log from the top.
  try {
    const top = await api("audit");
    const seq = top.items && top.items[0] ? top.items[0].seq : 0;
    if (lastTop !== null && seq !== lastTop) {
      auditBefore = 0; auditDay = { lastDay: "" }; $("audit-list").replaceChildren();
      appendAudit(top.items || []);
    }
    lastTop = seq;
  } catch { /* ignore */ }
}

function renderPending(list) {
  $("pending-block").hidden = list.length === 0;
  const keep = new Set(list.map((r) => r.id));
  for (const el of [...$("pending-list").children]) if (!keep.has(el.dataset.id)) el.remove();
  for (const r of list) {
    if ($("pending-list").querySelector(`[data-id="${r.id}"]`)) continue;
    const note = h("p", { class: "note", role: "status" });
    const approve = h("button", { class: "btn primary grow", type: "button" }, icon("key"), "Approve");
    const deny = h("button", { class: "btn", type: "button" }, "Deny");
    approve.onclick = () => busy(approve, async () => {
      say(note, "");
      try {
        await assertPasskey("approve", r.id);
        say(note, "Approved. Claude carries on by itself.", "ok");
        approve.hidden = deny.hidden = true;
        setTimeout(refresh, 1500);
      } catch (e) { say(note, passkeyError(e), "err"); }
    }, "Waiting for passkey…");
    deny.onclick = () => busy(deny, async () => {
      try { await api("requests/" + encodeURIComponent(r.id) + "/deny", {}); refresh(); }
      catch (e) { say(note, e.message, "err"); }
    });
    $("pending-list").append(h("div", { class: "panel req-card", "data-id": r.id },
      h("p", { class: "eyebrow" }, h("span", { class: "dot gold" }), "Session request", h("span", { class: "when" }, ago(r.created_at))),
      h("p", { class: "title" }, r.reason || "Claude wants to use your computer"),
      h("div", { class: "well mt-12" }, keys(r.code, "md")),
      h("p", { class: "code-hint" }, "Check that Claude shows the same code. Expires " + until(r.expires_at) + "."),
      h("div", { class: "actions" }, deny, approve), note));
  }
}

function renderSessions(list) {
  $("revoke-all").hidden = list.length < 2;
  if (!list.length) {
    $("session-list").replaceChildren(h("p", { class: "empty" }, "No active sessions."));
    return;
  }
  $("session-list").replaceChildren(...list.map((s) => {
    const btn = h("button", { class: "btn small danger", type: "button" }, "End");
    btn.onclick = () => busy(btn, async () => {
      try { await api("sessions/" + encodeURIComponent(s.id) + "/revoke", {}); } catch { /* already gone */ }
      refresh();
    });
    return h("div", { class: "row" },
      h("div", { class: "main" },
        h("div", { class: "title" }, s.reason || "Session " + s.request_code),
        h("div", { class: "meta" }, `Since ${clock(s.created_at)} · approved with ${viaShort[s.approved_via] || s.approved_via} · last used ${ago(s.last_used_at)}`)),
      h("div", { class: "side" }, btn));
  }));
}

$("revoke-all").onclick = async () => {
  if (!await ask({ title: "End all sessions?", body: "Claude loses access right away.", ok: "End all sessions", danger: true })) return;
  try { await api("sessions/revoke-all", {}); } finally { refresh(); }
};

function appendAudit(items) {
  if (items.length) auditBefore = items[items.length - 1].seq;
  $("audit-more-wrap").hidden = items.length < 50;
  if (!items.length && !$("audit-list").children.length) {
    $("audit-list").append(h("p", { class: "empty" }, "Nothing yet."));
    return;
  }
  $("audit-list").append(...activityRows(items, auditDay));
}

async function loadAudit() {
  try {
    const data = await api("audit" + (auditBefore ? "?before=" + auditBefore : ""));
    appendAudit(data.items || []);
    if (!auditBefore || lastTop === null) lastTop = data.items && data.items[0] ? data.items[0].seq : 0;
  } catch { /* locked; refresh handles it */ }
}
$("audit-more").onclick = () => busy($("audit-more"), loadAudit);

$("lock").onclick = async () => {
  try { await api("lock", {}); } catch { /* ignore */ }
  locked(true);
};

// ---------- start ----------

async function main() {
  setToken(uiToken);
  const hash = new URLSearchParams(location.hash.slice(1));
  if (hash.get("enroll")) return enroll(hash.get("enroll"));
  let status = { enrolled: true };
  try { status = await api("status"); } catch { /* offline: assume set up */ }
  if (uiToken) {
    try { await api("overview"); return dashboard(); } catch { /* fall through */ }
  }
  locked(status.enrolled);
}

main();
