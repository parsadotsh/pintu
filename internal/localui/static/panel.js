// Pintu's tray panel: the everyday control centre. It opens by itself
// (without taking the keyboard) when Claude asks for something, shows the
// request with its code, and closes itself once the request is decided.

import { $, h, icon, client, ago, until, short, words, spinner, keys, mark, ring, patch, viaTitle, idlePick, replaceCheck, pollEvery } from "/assets/ui.js";

const api = client("/api/");
let state = null;
let W = words("darwin");
let hadPending = false;
let closing = null;
const busyIds = new Set();  // requests (or apps, when unlocking) waiting for Touch ID
let idle = 0;               // the idle window chosen when unlocking (seconds)
let idleFor = null;         // what it was chosen for (a request, or "door")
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

const appName = (x) => (x && x.app && x.app.name) || "Claude";
// The choice starts at the first preset for each new thing to unlock (a
// request, or the door once it's locked again): it never carries over.
function idleChoice(s, what) {
  const p = s.limits.presets || [];
  if (what !== idleFor || !p.includes(idle)) { idleFor = what; idle = p[0]; }
  return idle;
}
const picker = (s, what) => idlePick(s.limits.presets, idleChoice(s, what), (v) => { idle = v; render(); });

function requestCard(r) {
  const s = state;
  const local = s.touch_id.available;
  const busy = busyIds.has(r.id);
  const err = notes.get(r.id);
  const client = r.kind === "connect" ? r.client_name || "Claude" : appName(r);
  const verb = r.kind === "connect" ? "Approve" : "Unlock";
  const approve = local
    ? h("button", { class: "btn primary grow", type: "button", disabled: busy },
      busy ? [spinner(), `Confirm with ${W.local}…`] : [icon(W.localIcon), `${verb} with ${W.local}`])
    : r.link ? h("button", { class: "btn primary grow", type: "button" }, "Unlock in browser", icon("external")) : null;
  const deny = h("button", { class: "btn", type: "button", disabled: busy }, "Deny");
  if (approve) {
    approve.onclick = async () => {
      if (!local) { api("desktop/open", { url: r.link }).catch(() => {}); return; }
      busyIds.add(r.id); notes.delete(r.id); render();
      try {
        await api(`requests/${encodeURIComponent(r.id)}/approve`, r.kind === "unlock" ? { idle_seconds: idle } : {});
        idleFor = null;
        notes.set(r.id, r.kind === "connect" ? "Connected" : "Unlocked");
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
  const title = r.kind === "connect" ? `${client} wants to connect` : r.reason || `${client} wants to unlock ${W.computer}`;
  return h("div", { class: "mod req" },
    h("div", { class: "eyebrow" }, h("span", { class: "dot accent" }), r.kind === "connect" ? "Connection request" : "Unlock request",
      h("span", { class: "when", "data-ago": r.created_at }, ago(r.created_at))),
    h("div", { class: "reason" }, title),
    h("div", { class: "meta" },
      r.kind === "connect" ? (r.redirect_host ? `Returns to ${r.redirect_host} · ` : "") : ["Code ", h("span", { class: "code-quiet" }, r.code), " · "],
      "Expires ", h("span", { "data-until": r.expires_at }, until(r.expires_at))),
    // Connecting is where comparing codes protects: anyone with the address can
    // ask. For an unlock the code is there to look up, not to check every time.
    r.kind === "connect" ? [h("div", { class: "well" }, keys(r.code, "sm")), h("p", { class: "hint" }, "Check that the sign-in page shows the same code.")] : null,
    r.kind === "unlock" && local ? picker(s, r.id) : null,
    r.kind === "connect" ? replaceCheck(r, (on) => api(`requests/${encodeURIComponent(r.id)}/replace`, { replace: on })) : null,
    h("div", { class: "actions" }, deny, approve),
    err && !["Unlocked", "Connected", "Denied"].includes(err) ? h("p", { class: "note err" }, err) : null,
    !local && r.kind === "connect" ? h("p", { class: "note" }, `Approve it with your passkey on the page ${client} opened.`) : null,
    r.kind === "unlock" ? h("p", { class: "fine" }, icon("info"),
      h("span", {}, (s.tool_servers || []).length
        ? `If you unlock, any chat in ${client} can use commands, files, and ${serversPhrase(s.tool_servers)} on ${W.computer} until Pintu locks.`
        : `If you unlock, any chat in ${client} can run commands and read or write files on ${W.computer} until Pintu locks.`)) : null);
}

function unlockedRow(x) {
  const left = Math.max(0, (new Date(x.idle_expires_at) - Date.now()) / 1000);
  const lock = h("button", { class: "btn small", type: "button" }, "Lock now");
  lock.onclick = async (e) => {
    e.stopPropagation();
    lock.disabled = true;
    try { await api("sessions/" + encodeURIComponent(x.id) + "/revoke", {}); } catch { /* already locked */ }
    refresh();
  };
  const lab = short(left).replace("< 1 min", "<1m").replace(" min", "m").replace(/ hours?/, "h");
  return h("div", { class: "row clickable", role: "button", tabindex: "0", onclick: () => show("sess:" + x.id),
    onkeydown: (e) => { if (e.key === "Enter") show("sess:" + x.id); } },
  ring(left / (x.idle_seconds || state.limits.idle_seconds), { size: 26, stroke: 2.4, label: lab }),
  h("span", { class: "label" }, appName(x),
    h("span", { class: "sub" }, `Locks ${until(x.idle_expires_at)} if idle · ${viaTitle[x.approved_via] || x.approved_via}`)),
  lock);
}

// Locked: unlock right here, for one of the connected apps.
function lockedCard(s) {
  const apps = s.apps || [];
  const local = s.touch_id.available;
  const err = notes.get("unlock");
  const btn = (a) => {
    const busy = busyIds.has("app:" + a.id);
    const b = h("button", { class: "btn grow" + (apps.length === 1 ? " primary" : ""), type: "button", disabled: busy || !local },
      busy ? [spinner(), `Confirm with ${W.local}…`] : [icon(local ? W.localIcon : "doorOpen"), `Unlock for ${a.name}`]);
    b.onclick = async () => {
      busyIds.add("app:" + a.id); notes.delete("unlock"); render();
      try { await api("unlock", { app: a.id, idle_seconds: idle, from: "tray" }); idleFor = null; } catch (e) { notes.set("unlock", e.message); }
      busyIds.delete("app:" + a.id);
      refresh();
    };
    return b;
  };
  return h("div", { class: "mod locked" },
    h("div", { class: "lk-head" }, h("span", { class: "lk-ic" }, icon("doorClosed")),
      h("span", {}, h("b", {}, "Locked"), h("span", {}, `Nothing can reach ${W.computer} until you unlock.`))),
    apps.length && local ? [picker(s, "door"), h("div", { class: "actions col" }, apps.map(btn))] : null,
    err ? h("p", { class: "note err" }, err) : null,
    apps.length ? h("p", { class: "hint" }, `Or wait for ${apps.length === 1 ? apps[0].name : "an app"} to ask.`) : null);
}

function render() {
  const s = state;
  W = words(s.os);
  const n = s.network;
  const reqs = [...(s.connect_requests || []).map((r) => ({ ...r, kind: "connect" })),
    ...(s.pending || []).map((r) => ({ ...r, kind: "unlock", link: s.request_base ? s.request_base + r.id : "" }))];
  const sess = s.sessions || [];
  let tone = "accent", text = "Setting up";
  if (n.phase === "ready") { tone = "ok"; text = n.local ? "Local mode" : "Online"; }
  else if (n.phase === "error") { tone = "err"; text = "Offline"; }

  patch($("head"), tone + text, () => [mark(), h("b", {}, "Pintu"),
    h("span", { class: "status" }, h("span", { class: "dot " + tone }), text),
    h("button", { class: "btn quiet pp-close", type: "button", "aria-label": "Close", onclick: () => api("desktop/hide-panel", {}) }, icon("x"))]);

  let key, body;
  if (reqs.length) {
    key = JSON.stringify(["reqs", reqs.map((r) => r.id), [...busyIds], [...notes], s.touch_id.available, s.tool_servers, idle]);
    body = () => reqs.map(requestCard);
  } else if (hadPending) {
    const outcome = [...notes.values()].pop();
    const no = outcome === "Denied";
    key = "done" + outcome;
    body = () => h("div", { class: "pp-done" + (no ? " no" : "") },
      h("span", { class: "seal" + (no ? " no" : "") }, icon(no ? "x" : "check")),
      ["Unlocked", "Connected", "Denied"].includes(outcome) ? outcome : "Done");
  } else if (!s.setup_done) {
    key = "setup";
    body = () => h("div", { class: "mod pad" }, h("p", {}, "Pintu isn't set up yet."),
      h("div", { class: "actions" }, h("button", { class: "btn primary small", type: "button", onclick: () => show() }, "Finish setting up")));
  } else {
    const minute = Math.floor(Date.now() / 20000);
    key = JSON.stringify(["idle", sess.map((x) => [x.id, x.idle_expires_at]), minute, (s.apps || []).map((a) => a.id), [...busyIds], [...notes], idle, s.touch_id.available]);
    body = () => sess.length
      ? [h("div", { class: "mod-h" }, h("span", {}, "Unlocked"), h("span", {}, "Idle time left")), h("div", { class: "mod sessions" }, sess.map(unlockedRow))]
      : lockedCard(s);
  }
  patch($("body"), key, body);

  const items = [];
  if (reqs.length && sess.length) {
    items.push(h("button", { type: "button", onclick: () => show(sess.length === 1 ? "sess:" + sess[0].id : "dashboard") },
      sess.length === 1 ? `Unlocked for ${appName(sess[0])}` : `Unlocked for ${sess.length} apps`, h("span", { class: "kbd" }, icon("chevronRight"))));
  }
  if (!reqs.length && sess.length > 1) {
    items.push(h("button", { type: "button", onclick: async () => { try { await api("sessions/revoke-all", {}); } finally { refresh(); } } }, "Lock all"));
  }
  if (items.length) items.push(h("div", { class: "sep" }));
  const up = s.update && s.update.version && s.setup_done ? s.update.version : "";
  if (up) items.push(h("button", { type: "button", onclick: () => show("settings") }, `Pintu ${up} is available…`));
  items.push(h("button", { type: "button", onclick: () => show() }, "Open Pintu"));
  items.push(h("button", { type: "button", onclick: () => api("desktop/quit", {}) }, "Quit"));
  patch($("menu"), JSON.stringify([reqs.length > 0, sess.length, up]), () => items);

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

window.pintuRefresh = refresh;
// The Wails runtime lets the app refresh this panel when a request arrives.
import("/wails/runtime.js").catch(() => {});
refresh();
setInterval(refresh, pollEvery(1500));
