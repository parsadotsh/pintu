// Pintu: small helpers shared by every page. Untrusted text (reasons,
// commands, file paths, device names) is only ever inserted as text.

export const $ = (id) => document.getElementById(id);

// h builds an element: h("div", {class: "row", onclick: f}, child, "text", …).
export function h(tag, attrs = {}, ...children) {
  const svg = tag === "svg" || tag === "path" || tag === "circle" || tag === "rect" || tag === "polyline";
  const el = svg ? document.createElementNS("http://www.w3.org/2000/svg", tag) : document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === false || v == null) continue;
    if (k === "class") el.setAttribute("class", v);
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

// Icons: Lucide's 24px stroke shapes (ISC licence, see LICENSE-lucide.txt).
// Static strings, parsed once and cloned; sized and weighted by CSS.
const shapes = {
  check: '<path d="M20 6 9 17l-5-5"/>',
  x: '<path d="M18 6 6 18"/><path d="m6 6 12 12"/>',
  fingerprint: '<path d="M12 10a2 2 0 0 0-2 2c0 1.02-.1 2.51-.26 4"/><path d="M14 13.12c0 2.38 0 6.38-1 8.88"/><path d="M17.29 21.02c.12-.6.43-2.3.5-3.02"/><path d="M2 12a10 10 0 0 1 18-6"/><path d="M2 16h.01"/><path d="M21.8 16c.2-2 .131-5.354 0-6"/><path d="M5 19.5C5.5 18 6 15 6 12a6 6 0 0 1 .34-2"/><path d="M8.65 22c.21-.66.45-1.32.57-2"/><path d="M9 6.8a6 6 0 0 1 9 5.2v2"/>',
  copy: '<rect width="14" height="14" x="8" y="8" rx="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/>',
  external: '<path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>',
  terminal: '<path d="m4 17 6-6-6-6"/><path d="M12 19h8"/>',
  fileText: '<path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M10 9H8"/><path d="M16 13H8"/><path d="M16 17H8"/>',
  filePen: '<path d="M12.5 22H18a2 2 0 0 0 2-2V7l-5-5H6a2 2 0 0 0-2 2v9.5"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M13.378 15.626a1 1 0 1 0-3.004-3.004l-5.01 5.012a2 2 0 0 0-.506.854l-.837 2.87a.5.5 0 0 0 .62.62l2.87-.837a2 2 0 0 0 .854-.506z"/>',
  phone: '<rect width="14" height="20" x="5" y="2" rx="2.5"/><path d="M11 18h2"/>',
  key: '<path d="M2.586 17.414A2 2 0 0 0 2 18.828V21a1 1 0 0 0 1 1h3a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h1a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h.172a2 2 0 0 0 1.414-.586l.814-.814a6.5 6.5 0 1 0-4-4z"/><circle cx="16.5" cy="7.5" r=".5" fill="currentColor"/>',
  shield: '<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/><path d="m9 12 2 2 4-4"/>',
  chevronRight: '<path d="m9 18 6-6-6-6"/>',
  chevronDown: '<path d="m6 9 6 6 6-6"/>',
  clock: '<circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/>',
  globe: '<circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/>',
  laptop: '<path d="M20 16V7a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v9m16 0H4m16 0 1.28 2.55a1 1 0 0 1-.9 1.45H3.62a1 1 0 0 1-.9-1.45L4 16"/>',
  sliders: '<path d="M20 7h-9"/><path d="M14 17H5"/><circle cx="17" cy="17" r="3"/><circle cx="7" cy="7" r="3"/>',
  power: '<path d="M12 2v10"/><path d="M18.4 6.6a9 9 0 1 1-12.77.04"/>',
  plus: '<path d="M5 12h14"/><path d="M12 5v14"/>',
  arrowRight: '<path d="M5 12h14"/><path d="m12 5 7 7-7 7"/>',
  arrowLeft: '<path d="M19 12H5"/><path d="m12 19-7-7 7-7"/>',
  qr: '<rect width="5" height="5" x="3" y="3" rx="1"/><rect width="5" height="5" x="16" y="3" rx="1"/><rect width="5" height="5" x="3" y="16" rx="1"/><path d="M21 16h-3a2 2 0 0 0-2 2v3"/><path d="M21 21v.01"/><path d="M12 7v3a2 2 0 0 1-2 2H7"/><path d="M3 12h.01"/><path d="M12 3h.01"/><path d="M12 16v.01"/><path d="M16 12h1"/><path d="M21 12v.01"/><path d="M12 21v-1"/>',
  list: '<path d="M3 12h.01"/><path d="M3 18h.01"/><path d="M3 6h.01"/><path d="M8 12h13"/><path d="M8 18h13"/><path d="M8 6h13"/>',
  bell: '<path d="M10.268 21a2 2 0 0 0 3.464 0"/><path d="M3.262 15.326A1 1 0 0 0 4 17h16a1 1 0 0 0 .74-1.673C19.41 13.956 18 12.499 18 8A6 6 0 0 0 6 8c0 4.499-1.411 5.956-2.738 7.326"/>',
  lock: '<rect width="18" height="11" x="3" y="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>',
  folder: '<path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>',
  hardDrive: '<line x1="22" x2="2" y1="12" y2="12"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/><line x1="6" x2="6.01" y1="16" y2="16"/><line x1="10" x2="10.01" y1="16" y2="16"/>',
  doorClosed: '<path d="M10 12h.01"/><path d="M18 20V6a2 2 0 0 0-2-2H8a2 2 0 0 0-2 2v14"/><path d="M2 20h20"/>',
  doorOpen: '<path d="M11 20H2"/><path d="M11 4.562v16.157a1 1 0 0 0 1.242.97L19 20V5.562a2 2 0 0 0-1.515-1.94l-4-1A2 2 0 0 0 11 4.561z"/><path d="M11 4H8a2 2 0 0 0-2 2v14"/><path d="M14 12h.01"/><path d="M22 20h-3"/>',
  link: '<path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/>',
  trash: '<path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/>',
  info: '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/>',
  alert: '<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/><path d="M12 9v4"/><path d="M12 17h.01"/>',
  message: '<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>',
  circleCheck: '<circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/>',
  stop: '<circle cx="12" cy="12" r="10"/><rect x="9" y="9" width="6" height="6" rx="1"/>',
  eye: '<path d="M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0"/><circle cx="12" cy="12" r="3"/>',
  timer: '<path d="M10 2h4"/><path d="m12 14 3-3"/><circle cx="12" cy="14" r="8"/>',
  search: '<circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/>',
  ban: '<circle cx="12" cy="12" r="10"/><path d="m4.9 4.9 14.2 14.2"/>',
  play: '<circle cx="12" cy="12" r="10"/><path d="m10 8 6 4-6 4z"/>',
  cloud: '<path d="M17.5 19H9a7 7 0 1 1 6.71-9h1.79a4.5 4.5 0 1 1 0 9Z"/>',
  plug: '<path d="M12 22v-5"/><path d="M9 8V2"/><path d="M15 8V2"/><path d="M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z"/>',
  download: '<path d="M12 15V3"/><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><path d="m7 10 5 5 5-5"/>',
  rotate: '<path d="M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/>',
  pencil: '<path d="M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z"/><path d="m15 5 4 4"/>',
  scroll: '<path d="M15 12h-5"/><path d="M15 8h-5"/><path d="M19 17V5a2 2 0 0 0-2-2H4"/><path d="M8 21h12a2 2 0 0 0 2-2v-1a1 1 0 0 0-1-1H11a1 1 0 0 0-1 1v1a2 2 0 1 1-4 0V5a2 2 0 1 0-4 0v2a1 1 0 0 0 1 1h3"/>',
  logOut: '<path d="m16 17 5-5-5-5"/><path d="M21 12H9"/><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/>',
};
const aliases = { touch: "fingerprint", arrow: "arrowRight" };
const parsed = {};
export function icon(name) {
  name = aliases[name] || name;
  if (!parsed[name]) {
    const doc = new DOMParser().parseFromString(
      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${shapes[name] || ""}</svg>`,
      "image/svg+xml");
    parsed[name] = doc.documentElement;
  }
  const el = document.importNode(parsed[name], true);
  el.setAttribute("class", "ic ic-" + name);
  return el;
}

// The Pintu mark: a graphite tile with a gold door (the same numbers as
// internal/icon).
let markN = 0;
export function mark() {
  const id = "pintu-mark-" + (++markN);
  const doc = new DOMParser().parseFromString(
    `<svg xmlns="http://www.w3.org/2000/svg" class="mark" viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><defs><linearGradient id="${id}" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#3B3B41"/><stop offset="1" stop-color="#17171A"/></linearGradient></defs><rect x=".5" y=".5" width="23" height="23" rx="6.2" fill="url(#${id})" stroke="rgba(255,255,255,.08)"/><path fill-rule="evenodd" d="M9.6 5.2h4.8a1.8 1.8 0 0 1 1.8 1.8v11.8H7.8V7a1.8 1.8 0 0 1 1.8-1.8zM15 12.4a.95 .95 0 1 0-1.9 0a.95 .95 0 1 0 1.9 0z" fill="#E4B65A"/></svg>`,
    "image/svg+xml");
  return document.importNode(doc.documentElement, true);
}

// A verification code as keycaps: "K7Q-4MZ" → K 7 Q – 4 M Z.
export function keys(code, size = "") {
  const caps = (s) => [...s].map((c) => h("span", { class: "key" }, c));
  const [a, b] = String(code || "").split("-");
  return h("div", { class: "keys" + (size ? " " + size : ""), role: "img", "aria-label": "Verification code " + code },
    caps(a || ""), b !== undefined ? [h("span", { class: "gap" }), caps(b)] : null);
}

// "Replace existing Claude connection", on a connection request from an
// app that is connected already (re-adding the connector in Claude leaves
// the earlier connection behind). Checked by default; set(on) saves the
// choice. Nothing when there's no earlier connection.
export function replaceCheck(r, set) {
  if (!r.existing) return null;
  const c = r.client_label || "Claude";
  const box = h("input", { type: "checkbox", checked: r.replace !== false });
  box.onchange = () => set(box.checked).catch(() => { box.checked = !box.checked; });
  return h("label", { class: "replace" }, box,
    h("span", {}, h("b", {}, r.existing === 1 ? `Replace existing ${c} connection` : `Replace ${r.existing} existing ${c} connections`),
      h("span", { class: "sub" }, `Uncheck if you're connecting a second ${c} account.`)));
}

// How often a page checks for changes (ms). Tests set window.__pintuPoll to
// check faster: the same code, without waiting out real time.
export const pollEvery = (ms) => window.__pintuPoll || ms;

// An idle-time ring: how much of the idle window is left (0..1).
export function ring(fraction, { size = 18, stroke = 2.2, label = "" } = {}) {
  const c = size / 2, r = (size - stroke) / 2, len = 2 * Math.PI * r;
  const f = Math.max(0, Math.min(1, fraction));
  const svgNS = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(svgNS, "svg");
  svg.setAttribute("viewBox", `0 0 ${size} ${size}`);
  svg.setAttribute("width", size); svg.setAttribute("height", size);
  const track = document.createElementNS(svgNS, "circle");
  const arc = document.createElementNS(svgNS, "circle");
  for (const el of [track, arc]) {
    el.setAttribute("cx", c); el.setAttribute("cy", c); el.setAttribute("r", r);
    el.setAttribute("fill", "none"); el.setAttribute("stroke-width", stroke);
  }
  track.setAttribute("stroke", "var(--ring-track)");
  arc.setAttribute("stroke", "currentColor");
  arc.setAttribute("stroke-linecap", "round");
  arc.setAttribute("stroke-dasharray", `${(len * f).toFixed(2)} ${len.toFixed(2)}`);
  arc.setAttribute("transform", `rotate(-90 ${c} ${c})`);
  svg.append(track, arc);
  const el = h("span", { class: "ring" + (f <= 1 / 6 ? " warn" : ""), "aria-hidden": "true" }, svg, label ? h("i", {}, label) : null);
  el.style.width = el.style.height = size + "px";
  return el;
}

export const spinner = () => h("span", { class: "spin", "aria-hidden": "true" });

// Durations, the way people say them: "less than a minute", "14 minutes",
// "3 hours", "30 days".
export function duration(seconds) {
  const plural = (n, unit) => n === 1 ? `1 ${unit}` : `${n} ${unit}s`;
  if (seconds < 59.5) return "less than a minute";
  const m = Math.round(seconds / 60);
  if (m < 120 && m % 60 !== 0) return plural(m, "minute");
  if (m < 2880) return plural(Math.round(m / 60), "hour");
  return plural(Math.round(m / 1440), "day");
}
// Short durations for tight spots: "< 1 min", "14 min", "2 hours", "3 days".
export function short(seconds) {
  if (seconds < 59.5) return "< 1 min";
  const m = Math.round(seconds / 60);
  if (m < 60) return m + " min";
  const hrs = Math.round(m / 60);
  if (m < 2880) return hrs === 1 ? "1 hour" : hrs + " hours";
  return Math.round(m / 1440) + " days";
}
const secondsFrom = (iso) => (Date.now() - new Date(iso).getTime()) / 1000;
export function ago(iso) {
  if (!iso) return "never";
  const s = secondsFrom(iso);
  if (s < 45) return "just now";
  if (s < 7 * 86400) return duration(s) + " ago";
  return "on " + new Date(iso).toLocaleDateString([], { month: "short", day: "numeric" });
}
export function until(iso) {
  const s = -secondsFrom(iso);
  if (s <= 0) return "now";
  return "in " + duration(s);
}
export function clock(iso) {
  return new Date(iso).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
}

// A JSON API at base. Errors carry the server's message.
export function client(base, { headers } = {}) {
  return async function api(path, body) {
    const opts = { cache: "no-store", credentials: "same-origin", headers: { ...(headers ? headers() : {}) } };
    if (body !== undefined) {
      opts.method = "POST";
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    let res;
    try {
      res = await fetch(base + path, opts);
    } catch {
      const err = new Error("Can't reach Pintu. Check your connection and try again.");
      err.status = 0;
      throw err;
    }
    let data = null;
    try { data = await res.json(); } catch { /* empty body */ }
    if (!res.ok) {
      const err = new Error((data && data.error) || `Something went wrong (${res.status}).`);
      err.status = res.status;
      throw err;
    }
    return data;
  };
}

// Sets a note element's text and tone ("", "ok" or "err").
export function say(el, text, tone = "") {
  el.textContent = text || "";
  el.className = "note" + (tone ? " " + tone : "");
}

// A button that copies text and briefly confirms.
// Both labels are laid over each other, so the button keeps its width
// (and nothing around it reflows) when it says "Copied".
export function copyButton(getText, label = "Copy") {
  const idle = h("span", { class: "swap-item" }, icon("copy"), label);
  const done = h("span", { class: "swap-item", "aria-hidden": "true" }, icon("check"), "Copied");
  const btn = h("button", { class: "btn small copy-btn", type: "button" }, h("span", { class: "swap" }, idle, done));
  const show = (copied) => {
    idle.setAttribute("aria-hidden", copied ? "true" : "false");
    done.setAttribute("aria-hidden", copied ? "false" : "true");
    btn.classList.toggle("copied", copied);
  };
  btn.addEventListener("click", async () => {
    try {
      const text = typeof getText === "function" ? getText() : getText;
      if (copier) await copier(text); else await navigator.clipboard.writeText(text);
      show(true);
    } catch {
      toast(/Mac/.test(navigator.platform) ? "Couldn't copy. Select the text and press ⌘C." : "Couldn't copy. Select the text and press Ctrl+C.", "err");
    }
    clearTimeout(btn._t);
    btn._t = setTimeout(() => show(false), 1600);
  });
  return btn;
}

// Puts a button into a busy state while f runs.
export async function busy(btn, f, label) {
  const old = [...btn.childNodes];
  btn.disabled = true;
  btn.replaceChildren(spinner(), label || old.map((n) => n.textContent).join(""));
  try { return await f(); } finally {
    btn.disabled = false;
    btn.replaceChildren(...old);
  }
}

// Keeps a section's DOM unless its data changed, so polling doesn't reset
// open details, focus or text selection.
export function patch(el, key, build) {
  if (el._key === key) return;
  el._key = key;
  el.replaceChildren(...[].concat(build()).flat(Infinity).filter((c) => c != null && c !== false));
}

export const isIOS = /iPhone|iPad|iPod/.test(navigator.userAgent) ||
  (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
export const isMobile = isIOS || /Android/.test(navigator.userAgent);

// ---------- activity log ----------

const kinds = {
  run_command: "Ran", read_file: "Read", write_file: "Wrote",
  session_requested: "Requested", session_approved: "Approved", session_denied: "Denied",
  session_started: "Unlocked", session_ended: "Locked",
  auth_failed: "Sign-in failed", lockout: "Locked", setup: "Setup", connection: "Connection",
};

function dayLabel(d) {
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const that = new Date(d); that.setHours(0, 0, 0, 0);
  const diff = Math.round((today - that) / 86400000);
  if (diff === 0) return "Today";
  if (diff === 1) return "Yesterday";
  return d.toLocaleDateString([], { weekday: "long", month: "short", day: "numeric" });
}

// activityRows renders audit entries, grouped by day. lastDay carries the
// current day across pages ("Show older"). chats names the chats (id →
// title): a tool call shows which chat made it.
export function activityRows(items, state = { lastDay: "" }, chats = {}) {
  const out = [];
  // An approval followed by its unlock reads as one event.
  const unlocked = new Set(items.filter((e) => e.event === "session_started" && e.request_id).map((e) => e.request_id));
  for (const e of items) {
    if (e.event === "session_approved" && unlocked.has(e.request_id)) continue;
    const t = new Date(e.time);
    const day = dayLabel(t);
    if (day !== state.lastDay) {
      out.push(h("div", { class: "row day" }, day));
      state.lastDay = day;
    }
    const bad = e.outcome === "denied" || e.outcome === "error";
    const kind = kinds[e.tool] || kinds[e.event] || e.event;
    let what;
    if (e.tool && e.outcome === "denied" && e.detail && e.detail.refused) {
      // Tried while Pintu was locked: it never ran.
      what = [h("span", { class: "kind" }, "Refused", " "), h("span", { class: "cmd" }, e.detail.refused)];
    } else if (e.tool === "run_command") {
      what = [h("span", { class: "kind" }, kind, " "), h("span", { class: "cmd" }, (e.detail && e.detail.command) || e.summary)];
    } else if (e.tool === "read_file" || e.tool === "write_file") {
      what = [h("span", { class: "kind" }, kind, " "), h("span", { class: "cmd" }, (e.detail && e.detail.path) || e.summary)];
    } else {
      what = [h("span", { class: "event" }, e.summary)];
    }
    const meta = [];
    if (e.detail && e.detail.exit_code !== undefined && e.detail.exit_code !== 0) meta.push("exit code " + e.detail.exit_code);
    if (e.detail && e.detail.timed_out) meta.push("timed out");
    if (e.detail && e.detail.error) meta.push(e.detail.error);
    if (e.duration_ms >= 1000) meta.push((e.duration_ms / 1000).toFixed(1) + " s");
    const chat = e.tool && e.detail && e.detail.chat ? chats[e.detail.chat] : undefined;
    if (chat !== undefined) meta.unshift(chat || "Untitled chat");
    out.push(h("div", { class: "row" + (bad ? " bad" : "") },
      h("div", { class: "when" }, clock(e.time)),
      h("div", { class: "what" }, what, meta.length ? h("div", { class: "meta" }, meta.join(" · ")) : null)));
  }
  return out;
}

export const via = { passkey: "a passkey", totp: "an authenticator code", local: "Touch ID" };
// Short method names, as in "Approved with passkey" or "Touch ID · 60 min left".
export const viaShort = { passkey: "passkey", totp: "authenticator code", local: "Touch ID" };
export const viaTitle = { passkey: "Passkey", totp: "Authenticator", local: "Touch ID" };

// ask shows a confirmation dialog and resolves to true if confirmed.
// The idle picker shown wherever Pintu is unlocked: "Lock after idle:
// 15 min · 1 hour". presets and value are in seconds.
export function idlePick(presets, value, onPick, { hint = "" } = {}) {
  const name = (s) => s % 3600 ? Math.round(s / 60) + " min" : s === 3600 ? "1 hour" : s / 3600 + " hours";
  return h("div", { class: "idle-pick" }, h("span", {}, "Lock after idle:"),
    h("div", { class: "seg", role: "radiogroup", "aria-label": "Lock after idle" }, (presets || []).map((s) =>
      h("button", { type: "button", role: "radio", class: s === value ? "on" : "", "aria-checked": s === value ? "true" : "false", onclick: () => onPick(s) }, name(s)))),
    hint ? h("span", { class: "hint" }, hint) : null);
}

export function ask({ title, body, ok = "OK", cancel = "Cancel", danger = false }) {
  return new Promise((resolve) => {
    const okBtn = h("button", { class: "btn primary" + (danger ? " danger" : ""), type: "button", value: "ok" }, ok);
    const cancelBtn = h("button", { class: "btn", type: "button", value: "" }, cancel);
    const dlg = h("dialog", { class: "ask", "aria-labelledby": "ask-title" },
      h("h2", { id: "ask-title" }, title), body ? [].concat(body).filter(Boolean).map((t) => h("p", {}, t)) : null,
      h("div", { class: "actions" }, cancelBtn, okBtn));
    const close = (v) => { dlg.close(); dlg.remove(); resolve(v); };
    okBtn.onclick = () => close(true);
    cancelBtn.onclick = () => close(false);
    dlg.addEventListener("cancel", (e) => { e.preventDefault(); close(false); });
    document.body.append(dlg);
    dlg.showModal();
    cancelBtn.focus();
  });
}

// dismissToast hides a toast early (moving to another view).
export function dismissToast() {
  const el = document.getElementById("toast");
  if (el) { clearTimeout(el._t); el.className = "toast"; }
}

// toast shows a short confirmation at the bottom of the window.
export function toast(text, tone = "") {
  let el = document.getElementById("toast");
  if (!el) {
    el = h("div", { id: "toast", class: "toast", role: "status", "aria-live": "polite" });
    document.body.append(el);
  }
  el.replaceChildren(tone === "err" ? icon("alert") : icon("check"), h("span", {}, text));
  el.className = "toast show" + (tone ? " " + tone : "");
  clearTimeout(el._t);
  el._t = setTimeout(() => { el.className = "toast"; }, 3200);
}

// Words that differ by operating system.
export function words(os) {
  switch (os) {
    case "darwin":
      return { computer: "this Mac", Computer: "This Mac", my: "my Mac", tray: "menu bar", local: "Touch ID", keychain: "keychain items", settingsKey: "⌘," };
    case "windows":
      return { computer: "this PC", Computer: "This PC", my: "my PC", tray: "system tray", local: "Windows Hello", keychain: "saved credentials", settingsKey: "Ctrl+," };
    default:
      return { computer: "this computer", Computer: "This computer", my: "my computer", tray: "system tray", local: "", keychain: "saved credentials", settingsKey: "Ctrl+," };
  }
}

// In the desktop app, copying goes through the app (the web view's
// clipboard API isn't always allowed).
let copier = null;
export function setCopier(f) { copier = f; }
