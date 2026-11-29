// Sesame: small helpers shared by every page. Untrusted text (reasons,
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

// Icons: 16×16, stroked with currentColor.
const paths = {
  check: "M3.5 8.5l3 3 6-7",
  copy: "M5.5 5.5V3.75c0-.69.56-1.25 1.25-1.25h5.5c.69 0 1.25.56 1.25 1.25v5.5c0 .69-.56 1.25-1.25 1.25H10.5M3.75 5.5h5.5c.69 0 1.25.56 1.25 1.25v5.5c0 .69-.56 1.25-1.25 1.25h-5.5c-.69 0-1.25-.56-1.25-1.25v-5.5c0-.69.56-1.25 1.25-1.25z",
  external: "M6.5 3.5h-3v9h9v-3M9 3.5h3.5V7M12.5 3.5L7 9",
  info: "M8 14.5a6.5 6.5 0 100-13 6.5 6.5 0 000 13zM8 7.25V11M8 4.75v.5",
  alert: "M8 1.75l6.5 11.5h-13L8 1.75zM8 6.5v3M8 11.5v.5",
  phone: "M5 1.75h6c.55 0 1 .45 1 1v10.5c0 .55-.45 1-1 1H5c-.55 0-1-.45-1-1V2.75c0-.55.45-1 1-1zM7 12.25h2",
  key: "M10 9.5a3.5 3.5 0 10-3.3-2.35L2 11.85V14h2.25v-1.25H5.5V11.5h1.25l1-1A3.5 3.5 0 0010 9.5zM10.5 5.5h.01",
  touch: "M5 13.5c-.8-1.2-1.25-2.6-1.25-4.25a4.25 4.25 0 018.5 0M8 9.25c0 1.9.5 3.4 1.3 4.5M6 9.25a2 2 0 014 0c0 1.2.25 2.2.6 3M3.5 4.5A5.75 5.75 0 0113.75 7",
  arrow: "M3.5 8h9M9 4.5L12.5 8 9 11.5",
  x: "M4 4l8 8M12 4l-8 8",
};
export function icon(name) {
  return h("svg", { viewBox: "0 0 16 16", fill: "none", stroke: "currentColor", "stroke-width": "1.5",
    "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" }, h("path", { d: paths[name] }));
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
      const err = new Error("Can't reach Sesame. Check your connection and try again.");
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
  el.replaceChildren(...[].concat(build()).filter(Boolean));
}

export const isIOS = /iPhone|iPad|iPod/.test(navigator.userAgent) ||
  (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
export const isMobile = isIOS || /Android/.test(navigator.userAgent);

// ---------- activity log ----------

const kinds = {
  run_command: "Ran", read_file: "Read", write_file: "Wrote",
  session_requested: "Requested", session_approved: "Approved", session_denied: "Denied",
  session_started: "Session started", session_ended: "Session ended",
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
// current day across pages ("Show older").
export function activityRows(items, state = { lastDay: "" }) {
  const out = [];
  for (const e of items) {
    const t = new Date(e.time);
    const day = dayLabel(t);
    if (day !== state.lastDay) {
      out.push(h("div", { class: "row day" }, day));
      state.lastDay = day;
    }
    const bad = e.outcome === "denied" || e.outcome === "error";
    const kind = kinds[e.tool] || kinds[e.event] || e.event;
    let what;
    if (e.tool === "run_command") {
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
    out.push(h("div", { class: "row" + (bad ? " bad" : "") },
      h("div", { class: "when" }, clock(e.time)),
      h("div", { class: "what" }, what, meta.length ? h("div", { class: "meta" }, meta.join(" · ")) : null)));
  }
  return out;
}

export const via = { passkey: "a passkey", totp: "an authenticator code", local: "Touch ID" };

// ask shows a confirmation dialog and resolves to true if confirmed.
export function ask({ title, body, ok = "OK", cancel = "Cancel", danger = false }) {
  return new Promise((resolve) => {
    const okBtn = h("button", { class: "btn primary" + (danger ? " danger" : ""), type: "button", value: "ok" }, ok);
    const cancelBtn = h("button", { class: "btn", type: "button", value: "" }, cancel);
    const dlg = h("dialog", { class: "ask", "aria-labelledby": "ask-title" },
      h("h2", { id: "ask-title" }, title), body ? h("p", {}, body) : null,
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
      return { computer: "this Mac", Computer: "This Mac", tray: "menu bar", local: "Touch ID", keychain: "keychain items" };
    case "windows":
      return { computer: "this PC", Computer: "This PC", tray: "system tray", local: "Windows Hello", keychain: "saved credentials" };
    default:
      return { computer: "this computer", Computer: "This computer", tray: "system tray", local: "", keychain: "saved credentials" };
  }
}

// In the desktop app, copying goes through the app (the web view's
// clipboard API isn't always allowed).
let copier = null;
export function setCopier(f) { copier = f; }
