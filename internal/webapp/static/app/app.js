// Pintu: the phone page (bookmark or Home Screen). Creates passkeys, and
// once opened with one, shows requests, whether the computer is locked (and
// unlocks or locks it), and activity. Every decision is made by the server.
// Opened with #home (from a /h/ link, the request page's offer, or right
// after adding a passkey), it shows how to add it to the Home Screen.

import { $, h, icon, client, say, busy, ago, until, clock, activityRows, words, viaShort, isMobile, isIOS, ask, keys, idlePick, duration, pollEvery } from "/assets/ui.js";
import { createPasskey, usePasskey, passkeyError, passkeysSupported } from "/assets/webauthn.js";

const base = location.pathname.replace(/[^/]*$/, "");
// The sign-in on this device (30 days without use): it only shows things
// and locks; unlocking always asks for the passkey.
let uiToken = (() => { try { return localStorage.getItem("pintu_ui") || sessionStorage.getItem("pintu_ui") || ""; } catch { return ""; } })();
// Opened from the Home Screen (an installed web app). Pintu is told, so
// Claude's unlock message can mention it.
const standalone = matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;
const api = client(base + "api/", { headers: () => (uiToken ? { Authorization: "Bearer " + uiToken, ...(standalone ? { "X-Pintu-Home": "1" } : {}) } : {}) });
let refreshTimer = null;
let auditBefore = 0;
let auditDay = { lastDay: "" };
let idle = 0;       // the idle window chosen when unlocking (seconds)
let idleFor = null; // what it was chosen for (a request, or "door"); a new one starts at the first preset
let overview = null;
let guide = false;  // showing how to add the page to the Home Screen
let installPrompt = null; // Android Chrome's own "Install app" prompt
const here = () => base + (guide ? "#home" : "");

function setToken(t) {
  uiToken = t;
  try {
    if (t) localStorage.setItem("pintu_ui", t); else localStorage.removeItem("pintu_ui");
    sessionStorage.removeItem("pintu_ui");
  } catch { /* private mode */ }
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
  const res = await api("auth/finish?ceremony=" + encodeURIComponent(begin.ceremony) + "&idle=" + idle, assertion);
  if (res.ui_token) setToken(res.ui_token);
  return res;
}

// ---------- enrolment ----------

function enroll(token) {
  show("enroll");
  if (!isMobile) {
    const mac = /Mac/.test(navigator.platform);
    $("enroll-title").textContent = mac ? "Create a passkey on this Mac" : "Create a passkey on this computer";
    $("enroll-body").textContent = "Use your device's passkey in this browser to unlock Pintu — and on your phone if your passkeys sync.";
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
      guide = isMobile && !standalone;
      history.replaceState(null, "", here());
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
  // The Home Screen steps say it better than the tip.
  $("created-tip").hidden = guide;
  renderGuide();
  if (!isMobile) {
    $("created-body").textContent = "You're all set. You can close this tab and return to Pintu.";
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
    $("locked-body").textContent = "Open Pintu on your computer, go to Settings → Ways to unlock, and scan the QR code to add this phone.";
    $("locked-actions").hidden = true;
    return;
  }
  $("unlock-btn").onclick = () => busy($("unlock-btn"), async () => {
    say($("unlock-msg"), "");
    try {
      await assertPasskey("sign_in");
      await dashboard();
    } catch (e) {
      say($("unlock-msg"), passkeyError(e), "err");
    }
  }, "Waiting for passkey…");
}

// ---------- dashboard ----------

async function dashboard() {
  history.replaceState(null, "", here());
  show("dashboard");
  auditBefore = 0;
  auditDay = { lastDay: "" };
  $("audit-list").replaceChildren();
  await Promise.all([refresh(), loadAudit()]);
  stopRefresh();
  refreshTimer = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, pollEvery(4000));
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
  overview = ov;
  words(ov.os);
  const p = (ov.limits && ov.limits.presets) || [];
  const what = (ov.pending || []).map((r) => r.id).join() || "door";
  if (what !== idleFor || !p.includes(idle)) { idleFor = what; idle = p[0]; }
  renderPending(ov.pending || []);
  renderDoor(ov);
  if (guide) renderGuide();
  // New activity: reload the log from the top.
  try {
    const top = await api("audit");
    const seq = top.items && top.items[0] ? top.items[0].seq : 0;
    if (lastTop !== null && seq !== lastTop) {
      auditBefore = 0; auditDay = { lastDay: "" }; $("audit-list").replaceChildren();
      appendAudit(top.items || [], top.chats || {});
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
    const c = (r.app && r.app.name) || "Claude";
    const approve = h("button", { class: "btn primary grow", type: "button" }, icon("key"), "Unlock");
    const deny = h("button", { class: "btn", type: "button" }, "Deny");
    approve.onclick = () => busy(approve, async () => {
      say(note, "");
      try {
        await assertPasskey("approve", r.id);
        idleFor = null;
        say(note, `Unlocked. Tell ${c} you've unlocked to continue.`, "ok");
        approve.hidden = deny.hidden = true;
        setTimeout(refresh, 1500);
      } catch (e) { say(note, passkeyError(e), "err"); }
    }, "Waiting for passkey…");
    deny.onclick = () => busy(deny, async () => {
      try { await api("requests/" + encodeURIComponent(r.id) + "/deny", {}); refresh(); }
      catch (e) { say(note, e.message, "err"); }
    });
    $("pending-list").append(h("div", { class: "panel req-card", "data-id": r.id },
      h("p", { class: "eyebrow" }, h("span", { class: "dot accent" }), "Unlock request", h("span", { class: "when" }, ago(r.created_at))),
      h("p", { class: "title" }, r.reason || `${c} wants to unlock your computer`),
      h("div", { class: "well mt-12" }, keys(r.code, "md")),
      h("p", { class: "code-hint" }, `Check that ${c} shows the same code. Expires ${until(r.expires_at)}.`),
      h("div", { class: "mt-12 center-row" }, idlePick(ov().limits.presets, idle, (v) => { idle = v; refresh(); })),
      h("div", { class: "actions" }, deny, approve), note));
  }
}

const ov = () => overview || { limits: { presets: [] } };

// The computer: locked (unlock it for a connected app, with the passkey) or
// unlocked (lock it).
function renderDoor(o) {
  const computer = o.computer || "Your computer";
  $("door-title").textContent = computer;
  const apps = o.apps || [];
  const open = apps.filter((a) => a.unlocked);
  $("revoke-all").hidden = open.length < 2;
  const note = h("p", { class: "note", role: "status" });
  if (!open.length) {
    // An app that's asking unlocks from its request, above (one button
    // and one idle choice, not two).
    const asking = new Set((o.pending || []).map((r) => r.app && r.app.id));
    const free = apps.filter((a) => !asking.has(a.id));
    const askers = apps.filter((a) => asking.has(a.id)).map((a) => a.name);
    $("door").replaceChildren(...[h("div", { class: "row" },
      h("div", { class: "main" }, h("div", { class: "title" }, icon("doorClosed"), "Locked"),
        h("div", { class: "meta" }, askers.length ? `${askers.join(" and ")} asked to unlock it: see above.` : `Nothing can reach ${computer} until you unlock.`))),
    free.length ? h("div", { class: "door-unlock" },
      idlePick(o.limits.presets, idle, (v) => { idle = v; renderDoor(o); }, { hint: `Extends while active · ${duration(Math.max(o.limits.max_seconds, idle))} max` }),
      h("div", { class: "actions stack" }, free.map((a) => {
        const b = h("button", { class: "btn" + (free.length === 1 && !askers.length ? " primary" : "") + " large", type: "button" }, icon("key"), `Unlock for ${a.name}`);
        b.onclick = () => busy(b, async () => {
          say(note, "");
          try { await assertPasskey("unlock_app", a.id); idleFor = null; say(note, `Unlocked for ${a.name}. Locks after ${duration(idle)} idle.`, "ok"); refresh(); }
          catch (e) { say(note, passkeyError(e), "err"); }
        }, "Waiting for passkey…");
        return b;
      })), note) : null].filter(Boolean));
    return;
  }
  $("door").replaceChildren(...open.map((a) => {
    const s = a.unlocked;
    const btn = h("button", { class: "btn small", type: "button" }, icon("lock"), "Lock now");
    btn.onclick = () => busy(btn, async () => {
      try { await api("sessions/" + encodeURIComponent(s.id) + "/revoke", {}); } catch { /* already locked */ }
      refresh();
    });
    return h("div", { class: "row" },
      h("div", { class: "main" },
        h("div", { class: "title" }, icon("doorOpen"), `Unlocked for ${a.name}`),
        h("div", { class: "meta" }, `Locks ${until(s.idle_expires_at)} if idle · unlocked at ${clock(s.created_at)} with ${viaShort[s.approved_via] || s.approved_via}`)),
      h("div", { class: "side" }, btn));
  }));
}

$("revoke-all").onclick = async () => {
  if (!await ask({ title: "Lock all?", body: "Lock Pintu for all apps now? Connected apps will lose access right away.", ok: "Lock all" })) return;
  try { await api("sessions/revoke-all", {}); } finally { refresh(); }
};

function appendAudit(items, chats = {}) {
  if (items.length) auditBefore = items[items.length - 1].seq;
  $("audit-more-wrap").hidden = items.length < 50;
  if (!items.length && !$("audit-list").children.length) {
    $("audit-list").append(h("p", { class: "empty" }, "Nothing yet."));
    return;
  }
  $("audit-list").append(...activityRows(items, auditDay, chats));
}

async function loadAudit() {
  try {
    const data = await api("audit" + (auditBefore ? "?before=" + auditBefore : ""));
    appendAudit(data.items || [], data.chats || {});
    if (!auditBefore || lastTop === null) lastTop = data.items && data.items[0] ? data.items[0].seq : 0;
  } catch { /* locked; refresh handles it */ }
}
$("audit-more").onclick = () => busy($("audit-more"), loadAudit);

$("lock").onclick = async () => {
  try { await api("lock", {}); } catch { /* ignore */ }
  locked(true);
};

// ---------- the Home Screen ----------

// Android Chrome can add the page itself; iPhone needs Safari's Share menu.
addEventListener("beforeinstallprompt", (e) => { e.preventDefault(); installPrompt = e; if (guide) renderGuide(); });
addEventListener("appinstalled", () => { installPrompt = null; hideGuide(); });

function hideGuide() {
  guide = false;
  $("home-guide").hidden = true;
  history.replaceState(null, "", here());
}

function renderGuide() {
  const el = $("home-guide");
  el.hidden = !guide;
  if (!guide) return;
  const computer = (overview && overview.computer) || "your computer";
  // Built again only when something in it changes (refresh calls this).
  const key = [computer, !!installPrompt, $("view-created").hidden].join();
  if (el._key === key) return;
  el._key = key;
  // Under "Passkey saved" right after adding one; otherwise on top.
  if (!$("view-created").hidden) $("view-created").after(el);
  else document.querySelector("main").prepend(el);
  const b = (t) => h("b", {}, t);
  let steps = null, after = null, add = null;
  if (isIOS) {
    steps = [
      ["Tap ", b("Share"), " ", icon("share"), " in Safari (on some iPhones it's under ", b("⋯"), ")."],
      ["Tap ", b("Add to Home Screen"), ". Scroll down if you don't see it."],
      ["Tap ", b("Add"), ". Then open Pintu from your Home Screen and sign in once."],
    ];
    after = "Opened from another app? Open this page in Safari first.";
  } else if (isMobile) {
    if (installPrompt) {
      add = h("button", { class: "btn primary", type: "button" }, icon("download"), "Add to Home Screen");
      add.onclick = async () => {
        installPrompt.prompt();
        const { outcome } = await installPrompt.userChoice.catch(() => ({}));
        installPrompt = null;
        if (outcome === "accepted") hideGuide(); else renderGuide();
      };
    } else {
      steps = [
        ["Tap ", b("⋮"), " in your browser."],
        ["Tap ", b("Add to Home screen"), " or ", b("Install app"), "."],
        ["Tap ", b("Install"), ". Then open Pintu from your Home Screen and sign in once."],
      ];
    }
  }
  el.replaceChildren(
    h("p", { class: "eyebrow" }, h("span", { class: "dot accent" }), isMobile ? "Home Screen" : "Bookmark"),
    h("h2", { class: "mt-8" }, isMobile ? "Add Pintu to your Home Screen" : "Keep Pintu a click away"),
    h("p", { class: "muted mt-8" }, isMobile
      ? `Then open it to unlock ${computer} with your passkey, anytime. No link needed.`
      : `Bookmark this page (${/Mac/.test(navigator.platform) ? "⌘D" : "Ctrl+D"}) to unlock ${computer} from this browser anytime. On your phone, add it to the Home Screen instead.`),
    steps ? h("ol", { class: "steps" }, steps.map((s) => h("li", {}, s))) : null,
    after ? h("p", { class: "faint small mt-12" }, after) : null,
    h("div", { class: "actions" }, add, h("button", { class: "btn quiet small", type: "button", onclick: hideGuide }, add ? "Not now" : "Done")));
}

// ---------- start ----------

async function main() {
  setToken(uiToken);
  const hash = new URLSearchParams(location.hash.slice(1));
  if (hash.get("enroll")) return enroll(hash.get("enroll"));
  // Already on the Home Screen: nothing to show.
  guide = hash.has("home") && !standalone;
  history.replaceState(null, "", here());
  let status = { enrolled: true };
  try { status = await api("status"); } catch { /* offline: assume set up */ }
  if (!status.enrolled) guide = false;
  renderGuide();
  if (uiToken) {
    try { await api("overview"); return dashboard(); } catch { /* fall through */ }
  }
  locked(status.enrolled);
}

main();
