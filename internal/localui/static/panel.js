// Sesame's tray panel: the everyday control centre. It opens by itself
// (without taking the keyboard) when Claude asks for something, shows the
// request with its code, and closes itself once the request is decided.

import { $, h, icon, client, ago, until, clock, short, words, spinner, keys, mark, ring, patch, viaTitle } from "/assets/ui.js";

const api = client("/api/");
let state = null;
let W = words("darwin");
let hadPending = false;
let closing = null;
const busyIds = new Set();  // requests waiting for Touch ID
const notes = new Map();    // request id → outcome or error, kept across refreshes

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

// "Discord", "Discord and Paseo", "Discord, Paseo and 2 more"
function serversPhrase(names) {
  if (names.length <= 2) return names.join(" and ");
  if (names.length === 3) return `${names[0]}, ${names[1]} and ${names[2]}`;
  return `${names[0]}, ${names[1]} and ${names.length - 2} more`;
}

const show = (view) => api("desktop/show", view ? { text: view } : {}).catch(() => {});

function requestCard(r) {
  const s = state;
  const local = s.touch_id.available;
  const busy = busyIds.has(r.id);
  const err = notes.get(r.id);
  const approve = local
    ? h("button", { class: "btn primary grow", type: "button", disabled: busy },
      busy ? [spinner(), `Confirm with ${W.local}…`] : [icon("fingerprint"), "Approve with " + W.local])
    : r.link ? h("button", { class: "btn primary grow", type: "button" }, "Approve in browser", icon("external")) : null;
  const deny = h("button", { class: "btn", type: "button", disabled: busy }, "Deny");
  if (approve) {
    approve.onclick = async () => {
      if (!local) { api("desktop/open", { url: r.link }).catch(() => {}); return; }
      busyIds.add(r.id); notes.delete(r.id); render();
      try {
        await api(`requests/${encodeURIComponent(r.id)}/approve`, {});
        notes.set(r.id, "Approved");
      } catch (e) {
        notes.set(r.id, e.message);
      }
      busyIds.delete(r.id);
      refresh();
    };
  }
  deny.onclick = async () => {
    busyIds.add(r.id); render();
    try { await api(`requests/${encodeURIComponent(r.id)}/deny`, {}); notes.set(r.id, "Denied"); } catch (e) { notes.set(r.id, e.message); }
    busyIds.delete(r.id);
    refresh();
  };
  const title = r.kind === "connect" ? `${r.client_name || "Claude"} wants to connect` : r.reason || `Claude wants to use ${W.computer}`;
  return h("div", { class: "mod req" },
    h("div", { class: "eyebrow" }, h("span", { class: "dot gold" }), r.kind === "connect" ? "Connection request" : "Session request",
      h("span", { class: "when", "data-ago": r.created_at }, ago(r.created_at))),
    h("div", { class: "reason" }, title),
    h("div", { class: "meta" }, "Expires ", h("span", { "data-until": r.expires_at }, until(r.expires_at))),
    h("div", { class: "well" }, keys(r.code, "sm")),
    h("p", { class: "hint" }, r.kind === "connect" ? "Check that Claude's sign-in page shows the same code." : "Check that Claude shows the same code."),
    h("div", { class: "actions" }, deny, approve),
    err && err !== "Approved" && err !== "Denied" ? h("p", { class: "note err" }, err) : null,
    !local && r.kind === "connect" ? h("p", { class: "note" }, "Approve it with your passkey on the page Claude opened.") : null,
    r.kind === "session" ? h("p", { class: "fine" }, icon("info"),
      h("span", {}, (s.tool_servers || []).length
        ? `If you approve, Claude can use commands, files and ${serversPhrase(s.tool_servers)} with your permissions until the session ends.`
        : "If you approve, Claude can run commands and read or write files with your permissions until the session ends.")) : null);
}

function sessionRow(x) {
  const idle = state.limits.idle_seconds;
  const left = Math.max(0, (new Date(x.idle_expires_at) - Date.now()) / 1000);
  const end = h("button", { class: "btn small danger", type: "button" }, "End");
  end.onclick = async (e) => {
    e.stopPropagation();
    end.disabled = true;
    try { await api("sessions/" + encodeURIComponent(x.id) + "/revoke", {}); } catch { /* already gone */ }
    refresh();
  };
  const lab = short(left).replace("< 1 min", "<1m").replace(" min", "m").replace(/ hours?/, "h");
  return h("div", { class: "row clickable", role: "button", tabindex: "0", onclick: () => show("sess:" + x.id),
    onkeydown: (e) => { if (e.key === "Enter") show("sess:" + x.id); } },
  ring(left / idle, { size: 26, stroke: 2.4, label: lab }),
  h("span", { class: "label" }, x.reason || "Session " + x.request_code,
    h("span", { class: "sub" }, `${viaTitle[x.approved_via] || x.approved_via} · ends ${clock(x.idle_expires_at)} if idle`)),
  end);
}

function render() {
  const s = state;
  W = words(s.os);
  const n = s.network;
  const reqs = [...(s.connect_requests || []).map((r) => ({ ...r, kind: "connect" })),
    ...(s.pending || []).map((r) => ({ ...r, kind: "session", link: s.request_base ? s.request_base + r.id : "" }))];
  const sess = s.sessions || [];
  let tone = "gold", text = "Setting up";
  if (n.phase === "ready") { tone = "ok"; text = n.local ? "Local mode" : "Online"; }
  else if (n.phase === "error") { tone = "err"; text = "Offline"; }

  patch($("head"), tone + text, () => [mark(), h("b", {}, "Sesame"),
    h("span", { class: "status" }, h("span", { class: "dot " + tone }), text),
    h("button", { class: "btn quiet pp-close", type: "button", "aria-label": "Close", onclick: () => api("desktop/hide-panel", {}) }, icon("x"))]);

  let key, body;
  if (reqs.length) {
    key = JSON.stringify(["reqs", reqs.map((r) => r.id), [...busyIds], [...notes], s.touch_id.available, s.tool_servers]);
    body = () => reqs.map(requestCard);
  } else if (hadPending) {
    const outcome = [...notes.values()].pop();
    const no = outcome === "Denied";
    key = "done" + outcome;
    body = () => h("div", { class: "pp-done" + (no ? " no" : "") },
      h("span", { class: "seal" + (no ? " no" : "") }, icon(no ? "x" : "check")),
      outcome === "Approved" || outcome === "Denied" ? outcome : "Done");
  } else if (!s.setup_done) {
    key = "setup";
    body = () => h("div", { class: "mod pad" }, h("p", {}, "Sesame isn't set up yet."),
      h("div", { class: "actions" }, h("button", { class: "btn primary small", type: "button", onclick: () => show() }, "Finish setting up")));
  } else {
    const minute = Math.floor(Date.now() / 20000);
    key = JSON.stringify(["idle", sess.map((x) => [x.id, x.idle_expires_at]), minute]);
    body = () => sess.length
      ? [h("div", { class: "mod-h" }, h("span", {}, "Active sessions"), h("span", {}, "Idle time left")), h("div", { class: "mod sessions" }, sess.map(sessionRow))]
      : h("div", { class: "mod empty" }, h("b", {}, "No active sessions"), h("span", {}, `When Claude asks to use ${W.computer}, the request shows up here.`));
  }
  patch($("body"), key, body);

  const items = [];
  if (reqs.length && sess.length) {
    items.push(h("button", { type: "button", onclick: () => show(sess.length === 1 ? "sess:" + sess[0].id : "dashboard") },
      sess.length === 1 ? "1 active session" : sess.length + " active sessions", h("span", { class: "kbd" }, icon("chevronRight"))));
  }
  if (!reqs.length && sess.length > 1) {
    items.push(h("button", { type: "button", onclick: async () => { try { await api("sessions/revoke-all", {}); } finally { refresh(); } } }, "End all sessions"));
  }
  if (items.length) items.push(h("div", { class: "sep" }));
  items.push(h("button", { type: "button", onclick: () => show() }, "Open Sesame"));
  items.push(h("button", { type: "button", onclick: () => api("desktop/quit", {}) }, "Quit"));
  patch($("menu"), JSON.stringify([reqs.length > 0, sess.length]), () => items);

  for (const el of document.querySelectorAll("[data-ago]")) el.textContent = ago(el.dataset.ago);
  for (const el of document.querySelectorAll("[data-until]")) el.textContent = until(el.dataset.until);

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

window.sesameRefresh = refresh;
// The Wails runtime lets the app refresh this panel when a request arrives.
import("/wails/runtime.js").catch(() => {});
refresh();
setInterval(refresh, 1500);
