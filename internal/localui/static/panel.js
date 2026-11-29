// Sesame's tray panel: the everyday control centre. It opens by itself
// (without taking the keyboard) when Claude asks for something, shows the
// request with its code, and closes itself once the request is decided.

import { $, h, icon, client, ago, until, clock, words, spinner } from "/assets/ui.js";
const via = { passkey: "passkey", totp: "authenticator", local: "Touch ID" };

const api = client("/api/");
let state = null;
let W = words("darwin");
let hadPending = false;
let closing = null;
const notes = new Map(); // request id → message, kept across refreshes

// Fit the panel window to its content (requestAnimationFrame doesn't run
// while the panel is hidden, so a plain timeout).
let lastHeight = 0;
function fit() {
  setTimeout(() => {
    const height = Math.ceil($("pp").getBoundingClientRect().height);
    if (height === lastHeight) return;
    lastHeight = height;
    api("desktop/panel-size", { height }).catch(() => { lastHeight = 0; });
  }, 0);
}

function requestCard(r) {
  const s = state;
  const local = s.touch_id.available;
  const note = h("p", { class: "note small", role: "status" }, notes.get(r.id) || "");
  const approve = local
    ? h("button", { class: "btn primary", type: "button" }, icon("touch"), "Approve with " + W.local)
    : h("button", { class: "btn primary", type: "button" }, "Approve in browser", icon("external"));
  const deny = h("button", { class: "btn quiet", type: "button" }, "Deny");
  if (!local && (r.kind === "connect" || !r.link)) approve.hidden = true;
  approve.onclick = async () => {
    if (!local) {
      // No Touch ID here: the request page approves with a passkey.
      api("desktop/open", { url: r.link }).catch(() => {});
      return;
    }
    approve.disabled = deny.disabled = true;
    approve.replaceChildren(spinner(), "Confirm with " + W.local + "…");
    try {
      await api(`requests/${encodeURIComponent(r.id)}/approve`, {});
      notes.set(r.id, "Approved");
    } catch (e) {
      notes.set(r.id, e.message);
      approve.disabled = deny.disabled = false;
    }
    refresh();
  };
  deny.onclick = async () => {
    approve.disabled = deny.disabled = true;
    try { await api(`requests/${encodeURIComponent(r.id)}/deny`, {}); notes.set(r.id, "Denied"); } catch (e) { notes.set(r.id, e.message); }
    refresh();
  };
  return h("div", { class: "pp-req" },
    h("div", { class: "pp-req-head" },
      h("span", { class: "eyebrow" }, r.kind === "connect" ? "Connection request" : "Session request"),
      h("span", { class: "faint small" }, ago(r.created_at))),
    h("p", { class: "pp-reason" }, r.kind === "connect" ? (r.client_name || "Claude") + " wants to connect"
      : r.reason ? "“" + r.reason + "”" : "Claude wants to use " + W.computer),
    h("div", { class: "code-tray" }, h("div", { class: "label" }, "Code"), h("div", { class: "code" }, r.code)),
    h("p", { class: "faint small center mt-8" }, "Check that Claude shows the same code."),
    h("div", { class: "actions" }, approve, deny), note);
}

function render() {
  const s = state;
  W = words(s.os);
  const n = s.network;
  const reqs = [...(s.connect_requests || []).map((r) => ({ ...r, kind: "connect" })),
    ...(s.pending || []).map((r) => ({ ...r, kind: "session", link: s.request_base ? s.request_base + r.id : "" }))];
  let tone = "warn", text = "Setting up";
  if (n.phase === "ready") { tone = "ok"; text = "Online"; }
  else if (n.phase === "error") { tone = "err"; text = "Offline"; }
  $("dot").className = "dot " + tone;
  $("status").textContent = text;

  const body = [];
  if (reqs.length) {
    body.push(...reqs.map(requestCard));
  } else if (hadPending) {
    const outcome = [...notes.values()].pop();
    body.push(h("div", { class: "pp-done" + (outcome === "Denied" ? " no" : "") },
      h("span", { class: "seal small" + (outcome === "Denied" ? " no" : "") }, icon(outcome === "Denied" ? "x" : "check")),
      outcome === "Approved" || outcome === "Denied" ? outcome : "Done"));
  } else if (!s.setup_done) {
    body.push(h("div", { class: "pp-empty" }, h("p", {}, "Sesame isn't set up yet."),
      h("button", { class: "btn primary small", type: "button", onclick: () => api("desktop/show", {}) }, "Finish setting up")));
  } else {
    const sess = s.sessions || [];
    body.push(h("p", { class: "eyebrow" }, sess.length ? "Active sessions" : "No active sessions"));
    if (!sess.length) body.push(h("p", { class: "faint small pp-hint" }, "When Claude asks to use " + W.computer + ", the request shows up here."));
    for (const x of sess) {
      const end = h("button", { class: "btn small danger", type: "button" }, "End");
      end.onclick = async () => { end.disabled = true; try { await api("sessions/" + encodeURIComponent(x.id) + "/revoke", {}); } catch { /* gone */ } refresh(); };
      body.push(h("div", { class: "row" }, h("div", { class: "main" },
        h("div", { class: "title" }, x.reason || "Session " + x.request_code),
        h("div", { class: "meta" }, `Since ${clock(x.created_at)} · ${via[x.approved_via] || ""} · ends ${until(x.idle_expires_at)} if idle`)),
        h("div", { class: "side" }, end)));
    }
  }
  $("body").replaceChildren(...body);

  // Decided (here or elsewhere): say so briefly, then get out of the way.
  if (hadPending && !reqs.length && !closing) {
    closing = setTimeout(() => {
      api("desktop/hide-panel", {}).catch(() => {});
      hadPending = false; closing = null; notes.clear();
      render();
    }, 1400);
  }
  if (reqs.length) { hadPending = true; clearTimeout(closing); closing = null; }
  fit();
}

async function refresh() {
  try { state = await api("state"); } catch { return; }
  render();
}

$("open").onclick = () => api("desktop/show", {});
$("close").replaceChildren(icon("x"));
$("close").onclick = () => api("desktop/hide-panel", {});
$("quit").onclick = () => api("desktop/quit", {});
window.sesameRefresh = refresh;
// The Wails runtime lets the app refresh this panel when a request arrives.
import("/wails/runtime.js").catch(() => {});
refresh();
setInterval(refresh, 1500);
