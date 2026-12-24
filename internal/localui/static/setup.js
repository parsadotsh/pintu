// Pintu's window (and, with --headless, its loopback page). First run is a
// setup assistant with a step rail; after that, a source list (requests,
// sessions, settings) with the selected item on the right. Untrusted text
// (reasons, commands, paths, device names) is only ever inserted as text.

import {
  $, h, icon, spinner, client, say, busy, patch, copyButton, ago, until, clock, duration, short,
  viaShort, viaTitle, ask, toast, dismissToast, words, setCopier, keys, mark, ring, idlePick, replaceCheck, pollEvery,
} from "/assets/ui.js";

const api = client("/api/");
let state = null;
let hist = [];            // unlocks of the last day, from /api/history
let chatList = [];        // chats of the last day, newest first, from /api/history
let W = words("darwin");  // OS-specific nouns
let desktop = null;       // { os, autostart } in the desktop app
let mode = null;          // "setup" | "app" | "erased"
const ui = {
  step: null,             // setup: a finished step the user went back to
  sel: "all",             // app: "all" | "req:<id>" | "sess:<id>" | "settings"
  passkeyHow: "phone",    // setup: "mac" | "phone"
  enroll: null,           // { link, qr, expires_at, how, where }
  homeLink: null,         // { link, qr, expires_at }: "Pintu on your phone"
  loginClicked: false,
  funnelClicked: false,
  manual: false,          // "Set it up yourself" open
  totp: null,             // { qr, secret } while setting up an authenticator
  keyShown: "",
  advanced: false,
  filter: "all",
  query: "",
  settingsQuery: "",
  skipped: false,
  tryDismissed: false,
  seen: new Set(),        // request ids already shown
  certSince: 0,
  retryAt: 0, retryFrom: 0,
};
try {
  ui.skipped = localStorage.getItem("pintu_skip_passkey") === "1";
  ui.tryDismissed = localStorage.getItem("pintu_try_dismissed") === "1";
  ui.localSkipped = localStorage.getItem("pintu_skip_local") === "1";
  ui.permsSkipped = localStorage.getItem("pintu_skip_perms") === "1";
} catch { /* private mode */ }
const remember = (k, v) => { try { localStorage.setItem(k, v); } catch { /* ignore */ } };

// ---------- small pieces ----------

function openLink(url) {
  if (desktop) return api("desktop/open", { url }).catch((e) => toast(e.message, "err"));
  window.open(url, "_blank", "noopener");
}
// In the desktop app, links open in the default browser.
document.addEventListener("click", (e) => {
  const a = e.target.closest && e.target.closest('a[target="_blank"]');
  if (a && desktop) { e.preventDefault(); openLink(a.href); }
}, true);

const ext = (href, label, cls = "btn") => h("a", { class: cls, href, target: "_blank", rel: "noopener noreferrer" }, label, icon("external"));
const tile = (name, cls = "") => h("span", { class: "tile" + (cls ? " " + cls : "") }, icon(name));
const okSt = () => h("span", { class: "st ok" }, icon("check"));
const needSt = () => h("span", { class: "st need" });
const waitSt = () => h("span", { class: "st wait" }, spinner());
const intro = (name, ...text) => h("div", { class: "intro" }, tile(name), h("p", {}, ...text));
const sec = (title, aside, ...body) => h("section", { class: "sec" }, title ? h("div", { class: "sec-h" }, h("span", {}, title), aside ? h("span", { class: "aside" }, aside) : null) : null, ...body);
const row = (...kids) => h("div", { class: "row" }, ...kids);
const label = (t, sub) => h("span", { class: "label" }, t, sub ? h("span", { class: "sub" }, sub) : null);
const waitingMsg = (text) => h("span", { class: "msg" }, spinner(), h("span", {}, text));
const msg = (text, ic) => h("span", { class: "msg" }, ic ? icon(ic) : null, h("span", {}, text));
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;
const host = (s) => (s.network.origin || "").replace(/^https?:\/\//, "");
const online = (s) => s.network.phase === "ready";
const connected = (s) => (s.connections || []).length > 0 || !!s.connector.last_seen;
const policySnippet = `"nodeAttrs": [
  { "target": ["autogroup:member"], "attr": ["funnel"] }
]`;

// Labels that change with time ("in 10 min", "2 min ago", idle rings) are
// updated in place every few seconds, so nothing is rebuilt for them.
const secsUntil = (iso) => (new Date(iso).getTime() - Date.now()) / 1000;
const LIVE = {
  ago: (iso) => ago(iso),
  until: (iso) => until(iso),
  short: (iso) => short(Math.max(0, secsUntil(iso))),
  clock: (iso) => clock(iso),
};
function live(kind, iso) {
  return h("span", { "data-live": kind, "data-at": iso }, LIVE[kind](iso));
}
function liveRing(iso, total, opts = {}) {
  const left = Math.max(0, secsUntil(iso));
  const lab = opts.label ? short(left).replace("< 1 min", "<1m").replace(" min", "m").replace(/ hours?/, "h") : "";
  const el = ring(left / total, { ...opts, label: lab });
  el.dataset.ring = iso; el.dataset.total = total; el.dataset.opts = JSON.stringify(opts);
  return el;
}
function tickLive() {
  for (const el of document.querySelectorAll("[data-live]")) {
    const t = LIVE[el.dataset.live](el.dataset.at);
    if (el.textContent !== t) el.textContent = t;
  }
  for (const el of document.querySelectorAll("[data-ring]")) {
    el.replaceWith(liveRing(el.dataset.ring, Number(el.dataset.total), JSON.parse(el.dataset.opts)));
  }
}
setInterval(tickLive, 10000);

function urlbox(text) {
  return h("div", { class: "urlbox" }, h("code", {}, text), copyButton(text));
}

function status(s) {
  const n = s.network;
  if (n.phase === "ready") return { tone: "ok", text: n.local ? "Local mode" : "Online" };
  if (n.phase === "error") return { tone: "err", text: "Offline" };
  if (mode === "app") return { tone: "accent", text: "Connecting" };
  return { tone: "accent", text: "Setting up" };
}

function sideFoot(s) {
  const st = status(s);
  const name = s.network.machine || (s.network.route && s.network.route !== "funnel" ? host(s) : "");
  return h("div", { class: "side-foot" }, h("span", { class: "dot " + st.tone }),
    h("div", { class: "who" }, h("b", {}, st.text), name ? h("code", {}, name) : h("span", {}, "Pintu " + s.version)));
}

// ---------- setup: steps ----------

function setupSteps(s) {
  const touch = s.touch_id.available;
  const keysList = s.passkeys || [];
  const conn = (s.connections || [])[0];
  const list = [
    { id: "online", title: "Go online", done: online(s), sub: s.network.local ? "Local mode" : "Online · " + (s.network.machine || host(s)) },
    { id: "claude", title: "Connect Claude", done: connected(s), sub: conn ? "Connected to Claude" : "Connected" },
    {
      id: "passkey", title: touch ? "Add a passkey" : "Create a passkey", optional: touch,
      done: keysList.length > 0 || (touch && ui.skipped),
      sub: keysList.length ? keysList[keysList.length - 1].device || "Passkey ready" : "Skipped",
    },
  ];
  // Without local approval, the passkey comes first: the connect page
  // needs a way to approve.
  if (!touch) [list[1], list[2]] = [list[2], list[1]];
  // Linux: unlocking here with the password has to be turned on once.
  if (s.os === "linux" && (s.touch_id.can_set_up || touch)) {
    list.splice(1, 0, { id: "local", title: "Unlock on this computer", optional: true, done: touch || ui.localSkipped, sub: touch ? "With your password" : "Skipped" });
  }
  // macOS: the permissions commands need (folders, screenshots), asked up
  // front so a command never waits on a prompt nobody can see.
  const p = s.folders;
  if (p && p.supported) list.push({ id: "permissions", title: "Permissions", optional: true, done: permsDone(p) || ui.permsSkipped, sub: permsSummary(p) });
  return list;
}

// ---------- permissions (macOS): folders and screen recording ----------

const foldersAllowed = (p) => p.full_disk || p.folders.every((f) => f.status === "allowed");
const permsDone = (p) => foldersAllowed(p) && p.screen === "allowed";
function permsSummary(p) {
  const screen = p.screen === "allowed";
  if (p.full_disk) return screen ? "Full Disk Access · Screen" : "Full Disk Access";
  if (permsDone(p)) return "Permissions set";
  const n = p.folders.filter((f) => f.status === "allowed").length + (screen ? 1 : 0);
  return n ? `${n} of ${p.folders.length + 1} allowed` : "Skipped";
}

async function askFolders(ids) {
  try { await api("folders/ask", ids ? { ids } : {}); } catch (e) { toast(e.message, "err"); }
  refresh();
}
async function openPrivacy(page) {
  try { await api("folders/settings", { page }); } catch (e) { toast(e.message, "err"); }
}
async function askScreen() {
  ui.screenAsked = true;
  try { await api("permissions/screen", {}); } catch (e) { toast(e.message, "err"); }
  refresh();
}

function folderRow(f, p) {
  let right;
  if (f.status === "asking") right = waitingMsg("Waiting for macOS…");
  else if (f.status === "allowed") right = h("span", { class: "stxt ok" }, "Allowed");
  else if (f.status === "denied") right = [h("span", { class: "stxt faint" }, "Denied"),
    h("button", { class: "btn small", type: "button", onclick: () => openPrivacy("files") }, "Open Settings")];
  else right = [h("span", { class: "stxt faint" }, "Not asked yet"),
    h("button", { class: "btn small", type: "button", disabled: p.asking, onclick: () => askFolders([f.id]) }, "Allow")];
  return row(tile("folder"), label(f.name), h("span", { class: "perm-act" }, right));
}

function screenRow(p, { settings = false } = {}) {
  const on = p.screen === "allowed";
  const right = on ? h("span", { class: "stxt ok" }, settings ? "Active" : "Allowed")
    : ui.screenAsked ? [waitingMsg("Checking automatically…"), h("button", { class: "btn small", type: "button", onclick: askScreen }, "Open Settings")]
      : h("button", { class: "btn small", type: "button", onclick: askScreen }, settings ? "Open Settings" : "Open Screen Recording");
  return row(tile("eye"), label("Screen recording", settings ? "Lets Claude take screenshots on this Mac."
    : "Lets Claude take screenshots on this Mac. Opens System Settings; if macOS offers to reopen Pintu, either choice works."), h("span", { class: "perm-act" }, right));
}

function fullDiskCard() {
  return h("div", { class: "group icons" }, row(tile("hardDrive", "ok"), label("Full Disk Access is on", "Pintu can reach Desktop, Documents, Downloads, and other protected folders on this Mac."), okSt()));
}

function fullDiskDisclosure() {
  const open = ui.fdaOpen;
  return h("div", { class: "disclose" + (open ? " open" : "") },
    h("button", { class: "disclose-h", type: "button", "aria-expanded": open ? "true" : "false", onclick: () => { ui.fdaOpen = !open; render(); } },
      h("span", { class: "label" }, "Want Full Disk Access instead?", h("span", { class: "sub" }, "Covers every folder on this Mac, including external drives, Mail, and Messages.")),
      icon(open ? "chevronDown" : "chevronRight")),
    open ? h("div", { class: "disclose-b" },
      h("p", {}, "Turn on ", h("b", {}, "Pintu"), " in System Settings → Privacy & Security → Full Disk Access. macOS may ask to reopen Pintu — your setup is saved."),
      h("div", { class: "actions" }, h("button", { class: "btn", type: "button", onclick: () => { ui.fdaOpened = true; openPrivacy("full_disk"); render(); } }, "Open Full Disk Access", icon("external")),
        ui.fdaOpened ? waitingMsg("Checking automatically…") : null)) : null);
}

function stepPermissions(s) {
  const p = s.folders;
  const unasked = p.folders.filter((f) => f.status === "not_asked");
  const any = p.full_disk || p.screen === "allowed" || p.folders.some((f) => f.status === "allowed");
  const allowAll = !p.full_disk && unasked.length ? h("button", { class: "btn primary", type: "button", disabled: p.asking,
    onclick: () => askFolders() }, p.asking ? [spinner(), "Waiting for macOS…"] : "Allow common folders") : null;
  return {
    key: ["perms", p, ui.fdaOpen, ui.fdaOpened, ui.screenAsked],
    pane: [
      intro("shield", "Allow macOS permissions now so commands don't pause or fail while you're away from this Mac."),
      p.full_disk ? sec(null, null, fullDiskCard()) : sec("Common folders", null, h("div", { class: "group icons" }, p.folders.map((f) => folderRow(f, p)))),
      sec(null, null, h("div", { class: "group icons" }, screenRow(p))),
      p.full_disk ? null : fullDiskDisclosure(),
    ],
    bbar: [msg("You can change permissions anytime in Settings."),
      h("button", { class: "btn" + (allowAll ? "" : " primary"), type: "button", onclick: () => { ui.permsSkipped = true; remember("pintu_skip_perms", "1"); render(); } }, any ? "Continue" : "Skip for now"),
      allowAll],
  };
}

// Settings → Permissions (macOS).
function settingsPermissions(s) {
  const p = s.folders;
  const unasked = p.folders.filter((f) => f.status === "not_asked");
  const head = h("div", { class: "sec-h" }, h("span", {}, "Permissions"),
    !p.full_disk && unasked.length ? h("button", { class: "btn small", type: "button", disabled: p.asking, onclick: () => askFolders() }, "Allow all") : null);
  // With Full Disk Access on, it stands in for the folder rows (first).
  const fda = row(tile("hardDrive"), label("Full Disk Access", p.full_disk ? "Covers Desktop, Documents, Downloads, and other protected folders on this Mac."
    : "Optional — covers external drives, Mail, Messages, and other protected folders."),
  h("span", { class: "perm-act" }, p.full_disk ? h("span", { class: "stxt ok" }, "Active") : null,
    h("button", { class: "btn small", type: "button", onclick: () => openPrivacy("full_disk") }, "Open Settings")));
  return h("section", { class: "sec", id: "sec-permissions" }, head,
    h("div", { class: "group icons" }, p.full_disk ? [fda, screenRow(p, { settings: true })] : [p.folders.map((f) => folderRow(f, p)), screenRow(p, { settings: true }), fda]));
}

function currentStep(list) {
  const i = list.findIndex((x) => !x.done);
  return i < 0 ? list.length : i;
}

function viewingStep(list) {
  const cur = currentStep(list);
  const i = ui.step ? list.findIndex((x) => x.id === ui.step) : -1;
  return i >= 0 && i < cur ? i : cur;
}

function goStep(id) { ui.step = id; dismissToast(); render(); $("pane").scrollTop = 0; }

function setupSide(s, list) {
  const cur = currentStep(list), view = viewingStep(list);
  return [
    h("div", { class: "side-top" }),
    h("div", { class: "brand" }, mark(), h("b", {}, "Set up Pintu")),
    h("p", { class: "brand-lead" }, `Let Claude use ${W.computer} — only when you unlock it.`),
    h("nav", { class: "rail", "aria-label": "Setup steps" }, list.map((x, i) => {
      const st = i < cur ? "done" : i === cur ? "cur" : "next";
      const can = i <= cur && i !== view;
      const sub = st === "done" ? x.sub : x.optional ? "Optional" : "";
      return h("button", {
        class: `rstep ${st}${i === view ? " on" : ""}`, type: "button", "data-go": can ? "" : null,
        disabled: !can && i !== view, "aria-current": i === view ? "step" : null,
        onclick: can ? () => goStep(i === cur ? null : x.id) : null,
      }, h("span", { class: "num" }, st === "done" ? icon("check") : String(i + 1)),
      h("span", { class: "t" }, x.title, sub ? h("span", { class: "s" }, sub) : null));
    })),
    sideFoot(s),
  ];
}

// A setup step that finishes elsewhere (Tailscale sign-in in the browser,
// Claude connecting, a passkey made in a browser tab) brings Pintu back to
// the front, so the next step is right there.
let lastStepDone = -1;
function comeBackOnProgress(list) {
  const cur = currentStep(list);
  if (lastStepDone >= 0 && cur > lastStepDone && desktop && !document.hasFocus()) api("desktop/show", {}).catch(() => {});
  lastStepDone = cur;
}

function renderSetup() {
  const s = state;
  const list = setupSteps(s);
  comeBackOnProgress(list);
  const cur = currentStep(list), view = viewingStep(list);
  const step = view < list.length ? list[view] : null;
  const revisit = view < cur;
  patch($("side"), JSON.stringify(["setup", list, cur, view, status(s), s.network.machine]), () => setupSide(s, list));

  let v;
  if (!step) v = stepDone(s, list);
  else if (step.id === "online" && ui.chooser) v = viewChooser(s);
  else if (step.id === "online" && (s.network.route === "cloudflare" || ui.cfSetup)) v = viewCloudflare(s);
  else if (step.id === "online" && s.network.route === "proxy") v = viewProxy(s);
  else if (step.id === "online") v = withOtherWays(s, stepOnline(s));
  else if (step.id === "claude") v = stepClaude(s);
  else if (step.id === "permissions") v = stepPermissions(s);
  else if (step.id === "local") v = stepLocal(s);
  else v = stepPasskey(s, step);

  const meta = step ? h("span", { class: "meta" }, `Step ${view + 1} of ${list.length}`)
    : h("span", { class: "meta" }, icon("circleCheck"), `${list.length} of ${list.length} done`);
  // Back and Continue: only where they go somewhere.
  const back = view > 0 && step ? h("button", { class: "btn", type: "button", onclick: () => goStep(list[view - 1].id) }, "Back") : null;
  // (Not while changing how Pintu goes online: that form's button is the
  // action, and Continue would quietly keep the old route.)
  const next = revisit && !v.pending ? h("button", { class: "btn primary", type: "button", onclick: () => goStep(view + 1 < cur ? list[view + 1].id : null) }, "Continue", icon("arrowRight")) : null;
  // Revisiting a finished step, Continue is the one primary action.
  if (next) for (const b of v.bbar || []) if (b && b.classList) b.classList.remove("primary");
  let bbar = [back, ...(v.bbar || []), next].filter(Boolean);
  // A bar with nothing in it isn't shown.
  if (!bbar.some((n) => !n.classList.contains("msg") || n.textContent.trim())) bbar = [];
  if (bbar.length && !bbar.some((n) => n.classList.contains("msg"))) bbar.splice(back ? 1 : 0, 0, h("span", { class: "msg" }));
  show({ where: [step ? step.id : "done", v.where === undefined ? state.network.phase : v.where], key: v.key, title: v.title || [step.title, step.optional && !step.done ? h("span", { class: "tag" }, "Optional") : null], tb: [meta], pane: v.pane, paneClass: v.paneClass, bbar });
}

// ---------- setup 1: go online ----------

function checkRows(s) {
  const n = s.network, c = n.checks || {};
  const item = (on, name, sub, right) => row(on === "wait" ? waitSt() : on ? okSt() : needSt(), label(name, sub),
    right || h("span", { class: "stxt " + (on ? "ok" : "need") }, on ? "On" : "Needs turning on"));
  const cert = n.phase === "certificate"
    ? item("wait", "HTTPS certificate", `Encrypts the link between Claude and ${W.computer}`, h("span", { class: "elapsed", id: "cert-row" }, ""))
    : item(!!c.https, "HTTPS certificates", `Encrypts the link between Claude and ${W.computer}`);
  const rows = [
    item(true, "Signed in to Tailscale", n.account || ""),
    item(!!c.magic_dns, "MagicDNS", `Gives ${W.computer} a stable name`),
    item(!!c.funnel, "Tailscale Funnel", `Lets Claude reach ${W.computer}`),
    cert,
  ];
  const done = 2 + (c.funnel ? 1 : 0) + (c.https && n.phase !== "certificate" ? 1 : 0) - (c.magic_dns ? 0 : 1);
  return { group: h("div", { class: "group checks" }, rows), count: `${done} of 4 on` };
}

function machineGroup(s) {
  const n = s.network;
  if (!n.machine && !(n.origin && n.phase === "certificate") && n.phase !== "ready") return null;
  return sec(W.Computer, null, h("div", { class: "group" },
    n.machine ? row(label("Machine name", "Generic on purpose: HTTPS addresses are recorded in public certificate logs."), h("code", { class: "val" }, n.machine)) : null,
    n.origin && n.phase === "certificate" || n.phase === "ready" ? row(label("Public address"), h("code", { class: "val" }, host(s))) : null));
}

function manualFix(s) {
  const c = s.network.checks || {};
  const items = [];
  if (!c.magic_dns || !c.https) {
    items.push(h("li", {}, h("span", {}, "Turn on ", h("strong", {}, "MagicDNS"), " and ", h("strong", {}, "HTTPS certificates"), " in Tailscale's DNS settings."),
      h("div", { class: "actions mt-8" }, ext(s.fix.dns_url, "Open DNS settings", "btn small"))));
  }
  if (!c.funnel) {
    items.push(h("li", {}, h("span", {}, "Allow Funnel in your Tailscale access policy, or add this snippet:"),
      h("div", { class: "urlbox block mt-8" }, h("code", {}, policySnippet), copyButton(policySnippet, "Copy snippet")),
      h("div", { class: "actions mt-8" }, ext(s.fix.policy_url, "Open Access controls", "btn small"))));
  }
  return sec("Set it up yourself", null, h("div", { class: "group howto", id: "manual" }, h("ol", { class: "steps" }, items)));
}

function certElapsed() { return ui.certSince ? Math.floor((Date.now() - ui.certSince) / 1000) : 0; }
const certSlow = () => certElapsed() >= 90;
const fmtElapsed = (s) => s < 60 ? `${s} s` : `${Math.floor(s / 60)} min ${String(s % 60).padStart(2, "0")} s`;

function stepOnline(s) {
  const n = s.network;
  switch (n.phase) {
    case "starting":
    case "connecting":
      return { key: n.phase, pane: [h("div", { class: "waiting" }, spinner(), n.phase === "starting" ? "Starting Tailscale…" : "Connecting to Tailscale…")] };
    case "needs_login":
      return {
        key: [n.phase, n.login_url, ui.loginClicked, n.machine],
        pane: [
          intro("globe", `Sign in to Tailscale so Claude can reach ${W.computer} over an encrypted link.`),
          h("p", { class: "foot" }, "Don't have Tailscale? It's free for personal use."),
          machineGroup(s),
        ],
        bbar: [ui.loginClicked ? waitingMsg("Waiting for you to finish signing in…") : h("span", { class: "msg" }),
          Object.assign(ext(n.login_url, "Sign in to Tailscale", "btn primary"), { onclick: () => { ui.loginClicked = true; setTimeout(render, 0); } })],
      };
    case "needs_approval":
      return {
        key: [n.phase, n.machine],
        pane: [intro("globe", `${W.Computer} needs to be approved in your Tailscale admin console before it can go online.`), machineGroup(s)],
        bbar: [waitingMsg("Checking automatically…"), ext(s.fix.machines_url, "Open Tailscale Machines", "btn primary")],
      };
    case "needs_funnel": {
      const { group, count } = checkRows(s);
      const showManual = ui.manual || !n.enable_url;
      return {
        key: [n.phase, n.checks, n.enable_url, n.enable_text, n.account, ui.funnelClicked, showManual, n.machine],
        pane: [
          intro("globe", "Pintu needs a public HTTPS address from Tailscale so Claude can connect."),
          sec("Tailscale", count, group,
            n.enable_url ? h("p", { class: "foot" }, "“Turn on Funnel in Tailscale” opens Tailscale to enable everything in one click. Pintu updates on its own.")
              : n.enable_text ? h("div", { class: "callout warn mt-12" }, icon("info"), h("span", {}, n.enable_text)) : null),
          showManual ? manualFix(s) : h("p", { class: "foot" }, h("button", { class: "link", type: "button", onclick: () => {
            ui.manual = true; render(); const m = $("manual"); if (m) m.scrollIntoView({ behavior: "smooth", block: "center" });
          } }, "Set it up yourself")),
          machineGroup(s),
        ],
        bbar: [
          ui.funnelClicked ? waitingMsg("Waiting for Tailscale… Pintu updates on its own.") : h("span", { class: "msg" }),
          n.enable_url ? Object.assign(ext(n.enable_url, "Turn on Funnel in Tailscale", "btn primary"), { onclick: () => { ui.funnelClicked = true; setTimeout(render, 0); } }) : null,
        ].filter(Boolean),
      };
    }
    case "certificate": {
      const { group, count } = checkRows(s);
      const slow = certSlow();
      return {
        key: [n.phase, slow, n.origin, n.account],
        pane: [
          h("div", { class: "status-card" + (slow ? " slow" : "") },
            h("div", { class: "top" }, slow ? icon("clock") : spinner(), h("b", {}, slow ? "Taking longer than usual" : "Getting the HTTPS certificate"), h("span", { class: "elapsed", id: "cert-elapsed" }, "")),
            h("p", {}, slow ? ["Tailscale is still issuing the certificate for ", h("code", {}, host(s)), ". Pintu keeps trying on its own. You can leave this window open or close it; setup continues in the background."]
              : ["Tailscale is issuing a certificate for ", h("code", {}, host(s)), ". This usually takes under a minute."]),
            h("div", { class: "progress", id: "cert-progress" }, h("i")),
            slow ? h("div", { class: "actions" }, ext("https://status.tailscale.com", "Open Tailscale status", "btn small")) : null),
          sec("Tailscale", count, group, slow ? null : h("p", { class: "foot" }, "You don't need to do anything. Setup moves on by itself when the certificate arrives.")),
          machineGroup(s),
        ],
        bbar: [msg(slow ? "Certificates occasionally take a few minutes when Tailscale is busy." : "Funnel is on. Next, you'll connect Claude.", "info")],
      };
    }
    case "ready": {
      const { group } = checkRows(s);
      return {
        key: [n.phase, n.origin, n.account, n.local],
        pane: n.local ? [intro("globe", "Running in local development mode — reachable from this computer only."), sec(null, null, h("div", { class: "group" }, row(label("Address"), h("code", { class: "val" }, n.origin))))]
          : [intro("globe", "Pintu is online. Claude reaches it at this address:"), sec("Tailscale", "4 of 4 on", group), machineGroup(s)],
      };
    }
    case "error":
      return {
        key: [n.phase, n.detail],
        pane: [h("div", { class: "callout err" }, icon("alert"), h("span", {}, "Couldn't connect to Tailscale. Check your internet connection, or quit and reopen Pintu.",
          n.detail ? h("span", { class: "faint" }, " (" + n.detail + ")") : null))],
      };
    default:
      return { key: n.phase, pane: [h("div", { class: "waiting" }, spinner(), "Starting…")] };
  }
}

// ---------- other ways to go online ----------

// withOtherWays adds the quiet "Other ways to go online…" link to a
// Tailscale step (not in local development mode).
function withOtherWays(s, v) {
  if (s.network.local || s.network.phase === "ready") return v;
  const link = h("button", { class: "btn quiet other-ways", type: "button", onclick: () => { ui.chooser = true; dismissToast(); render(); } }, "Other ways to go online…");
  const bb = (v.bbar || []).filter(Boolean);
  return { ...v, bbar: [link, ...(bb.length ? bb : [h("span", { class: "msg" })])] };
}

const ROUTES = [
  { mode: "funnel", route: "funnel", ic: "globe", title: "Tailscale Funnel", tag: "Recommended",
    desc: () => `Free, no domain needed, and built into Pintu. Traffic stays end-to-end encrypted to ${W.computer}.` },
  { mode: "cloudflare", route: "cloudflare", ic: "cloud", title: "Cloudflare Tunnel",
    desc: () => "Use your own domain on Cloudflare. Cloudflare sees your traffic at its edge, and requests stop after 90 seconds." },
  { mode: "proxy", route: "proxy", ic: "link", title: "Your own URL",
    desc: () => "Bring any tunnel or reverse proxy (Caddy, Pangolin, zrok, frp, self-managed cloudflared, or a VPS). You control encryption and limits." },
];
const routeName = (r) => ({ funnel: "Tailscale Funnel", proxy: "Your own URL", cloudflare: "Cloudflare Tunnel", local: "Local mode" })[r] || r;

// Moving needs a word first once anything depends on the address.
const hasSetup = (s) => s.setup_done || (s.passkeys || []).length > 0 || (s.connections || []).length > 0;

async function chooseRoute(s, mode) {
  const from = s.network.route || "funnel";
  if (mode === from) { ui.chooser = false; ui.cfSetup = false; render(); return; }
  // Cloudflare needs its token first: show the form; connecting moves.
  if (mode === "cloudflare") {
    ui.chooser = false; ui.cfSetup = true; ui.cfFound = undefined;
    if (state.setup_done) select("network"); else render();
    return;
  }
  ui.cfSetup = false;
  if (hasSetup(s)) {
    const keeps = s.touch_id.available ? `${W.Local}, your authenticator app, and all your MCP servers stay as they are.` : "Your authenticator app and all your MCP servers stay as they are.";
    const ok = await ask({
      title: "Move Pintu to a new address?",
      body: ["Changing your address locks all access, disconnects Claude, and removes existing passkeys (passkeys are bound to the address). You'll re-add Pintu in Claude and add your passkeys again.",
        keeps + (from === "funnel" ? " Your Tailscale sign-in is kept, so switching back later is quick." : "")],
      ok: "Continue",
    });
    if (!ok) return;
  }
  try {
    await api("network/route", { mode });
    ui.chooser = false;
    ui.probe = null;
    await refresh();
    if (mode === "proxy" && state.setup_done) select("network");
  } catch (e) { toast(e.message, "err"); }
}

function viewChooser(s) {
  const cur = s.network.route || "funnel";
  return {
    pending: true,
    key: ["chooser", cur],
    title: "Choose how Pintu goes online",
    pane: [
      h("p", { class: "lead-line" }, `Claude needs a stable public HTTPS address to reach ${W.computer}.`),
      h("div", { class: "group icons routes" }, ROUTES.map((r) => h("button", { class: "row rowbtn route-opt" + (r.route === cur ? " on" : ""), type: "button", onclick: () => chooseRoute(s, r.mode) },
        tile(r.ic), h("span", { class: "label" }, h("span", { class: "rt" }, r.title, r.tag ? h("span", { class: "tag ok" }, r.tag) : null), h("span", { class: "sub" }, r.desc())),
        r.route === cur ? h("span", { class: "val faint" }, "In use") : icon("chevronRight")))),
    ],
    bbar: [h("button", { class: "btn", type: "button", onclick: () => { ui.chooser = false; render(); } }, "Back"), h("span", { class: "msg" })],
  };
}

const EXAMPLES = (port) => [
  ["Caddy", `pintu.example.com {\n  reverse_proxy 127.0.0.1:${port}\n}`],
  ["Cloudflare Tunnel", `ingress:\n  - hostname: pintu.example.com\n    service: http://127.0.0.1:${port}\n  - service: http_status:404`],
  ["zrok", `zrok reserve public 127.0.0.1:${port} --unique-name pintu\nzrok share reserved pintu`],
  ["SSH reverse tunnel", `ssh -N -R 127.0.0.1:${port}:127.0.0.1:${port} you@your-vps\n# then proxy https://pintu.example.com to 127.0.0.1:${port} on the VPS`],
];

// probeMessage turns a reachability check into a sentence.
function probeMessage(res, host, target) {
  switch (res.code) {
    case "ok": return "";
    case "bad_url": {
      const d = res.detail || "";
      if (/https:\/\//.test(d)) return "Use an https:// address — Claude only connects over HTTPS.";
      if (/path/.test(d)) return "Use the domain root only (for example https://pintu.example.com), without a path.";
      if (/public address|IP address/.test(d)) return `That address only works on ${W.computer}. Enter a public domain Claude can reach.`;
      return d ? d.charAt(0).toUpperCase() + d.slice(1) + "." : "Enter the address, like https://pintu.example.com.";
    }
    case "tls": return `The HTTPS certificate for ${host} isn't valid. Claude requires a trusted certificate.`;
    case "elsewhere": return /ngrok/.test(res.detail || "")
      ? `${host} returned a warning page instead of Pintu (such as ngrok's free interstitial). Claude and phone approval links need direct access.`
      : `${host} answered, but it didn't reach this copy of Pintu. Check that your proxy points to ${target}.`;
    case "upstream": return `${host} returned HTTP ${res.status}. Check your tunnel or proxy configuration.`;
    case "port_in_use": return `Port ${target.split(":").pop()} is already in use on ${W.computer}. Choose another port.`;
    default: return `Couldn't reach ${host}. Check that your tunnel or proxy is running and forwarding to ${target}.`;
  }
}

function viewProxy(s, { app = false } = {}) {
  const n = s.network;
  const listen = n.listen || "127.0.0.1:8787";
  const target = "http://" + listen;
  const port = listen.split(":").pop();
  const hostOfOrigin = (o) => (o || "").replace(/^https?:\/\//, "");
  const input = h("input", { class: "mono-in url-in", value: ui.proxyURL ?? (n.origin || ""), placeholder: "https://pintu.example.com", spellcheck: "false", autocomplete: "off",
    "aria-label": "Public HTTPS address", oninput: (e) => { ui.proxyURL = e.target.value; } });
  const verify = h("button", { class: "btn primary", type: "button" }, "Verify & go online");
  const go = () => busy(verify, async () => {
    const url = input.value.trim();
    ui.proxyURL = url;
    try {
      ui.probe = { ...(await api("network/verify", { url })), host: hostOfOrigin(url.includes("://") ? url : "https://" + url) };
      if (ui.probe.code === "ok") {
        toast(ui.probe.cloudflare ? `Online at ${ui.probe.host}. Cloudflare is in front, so commands are capped at 90 seconds.` : `Online at ${ui.probe.host}.`);
        ui.proxyURL = undefined;
      }
    } catch (e) { ui.probe = { code: "error", message: e.message }; }
    await refresh();
  }, "Checking…");
  verify.onclick = go;
  input.addEventListener("keydown", (e) => { if (e.key === "Enter") go(); });
  // Once the address works (and isn't being changed), the next step is to
  // be done, not to verify again.
  const check = h("button", { class: "btn", type: "button" }, "Check again");
  check.onclick = () => busy(check, async () => {
    try {
      const r = await api("network/check", {});
      ui.probe = { ...r, host: hostOfOrigin(n.origin) };
      if (r.code === "ok") toast(`Reachable at ${hostOfOrigin(n.origin)}.`);
    } catch (e) { toast(e.message, "err"); }
    await refresh();
  }, "Checking…");
  const done = h("button", { class: "btn primary", type: "button", onclick: () => select("settings") }, "Done");
  const settle = () => {
    const verified = n.phase === "ready" && input.value.trim().replace(/\/$/, "") === n.origin;
    verify.hidden = verified;
    check.hidden = done.hidden = !(verified && app);
  };
  input.addEventListener("input", settle);
  settle();

  // What to say: a fresh check, or the running status.
  let result = null;
  const p = ui.probe;
  if (n.phase === "error" && n.probe === "port_in_use") {
    result = h("div", { class: "callout err" }, icon("alert"), h("span", {}, probeMessage({ code: "port_in_use" }, "", listen)));
  } else if (p && p.code !== "ok") {
    result = h("div", { class: "callout err" }, icon("alert"), h("span", {}, p.message || probeMessage(p, p.host, target)));
  } else if (n.phase === "verifying") {
    result = h("div", { class: "waiting" }, spinner(), `Checking ${hostOfOrigin(n.origin)}…`);
  } else if (n.phase === "ready") {
    result = h("div", { class: "group" }, row(okSt(), label(`Reachable at ${hostOfOrigin(n.origin)}.`,
      n.cloudflare ? "Cloudflare is in front of this address. Because Cloudflare stops requests after 100 seconds, Pintu caps commands at 90 seconds." : null)));
  } else if (n.phase === "unreachable") {
    result = h("div", { class: "callout err" }, icon("alert"), h("span", {}, probeMessage({ code: n.probe, detail: n.detail }, hostOfOrigin(n.origin), target)));
  }

  const portForm = ui.portEdit ? h("div", { class: "inline-form port-form" },
    h("input", { value: port, inputmode: "numeric", maxlength: 5, "aria-label": "Local port", id: "port-in" }),
    h("button", { class: "btn primary", type: "button", onclick: (ev) => busy(ev.currentTarget, async () => {
      try { await api("network/port", { port: Number($("port-in").value) }); ui.portEdit = false; toast(`Local port updated to ${$("port-in").value}.`); } catch (e) { toast(e.message, "err"); }
      await refresh();
    }) }, "Save"),
    h("button", { class: "btn quiet", type: "button", onclick: () => { ui.portEdit = false; render(); } }, "Cancel")) : null;

  return {
    key: ["proxy", n, ui.probe, ui.portEdit, app],
    where: "proxy",
    title: app ? "Your own URL" : "Go online",
    tb: app ? [] : undefined,
    pane: [
      intro("link", `Pintu listens on ${W.computer} only. Point your tunnel or reverse proxy at this local address, then enter the public URL.`),
      h("div", { class: "group numbered" },
        h("div", { class: "row top" }, h("span", { class: "n" }, "1"), h("span", { class: "label" }, "Forward HTTPS traffic to this local address:",
          urlbox(target),
          portForm || h("span", { class: "row-links" }, h("button", { class: "link small", type: "button", onclick: () => { ui.portEdit = true; render(); } }, "Change port")),
          h("details", { class: "more examples" }, h("summary", {}, "Show proxy examples"), h("div", { class: "body" },
            EXAMPLES(port).map(([name, code]) => h("div", { class: "example" }, h("span", { class: "fl" }, name),
              h("div", { class: "urlbox block" }, h("code", {}, code), copyButton(code)))))))),
        h("div", { class: "row top" }, h("span", { class: "n" }, "2"), h("span", { class: "label" }, "Enter your public HTTPS address:",
          h("div", { class: "url-row" }, input),
          h("span", { class: "sub" }, "Must be HTTPS at the root of a domain (no path) — Pintu serves its sign-in and approval routes from the root.")))),
      result ? h("div", { class: "probe-result" }, result) : null,
    ],
    bbar: [app ? h("button", { class: "btn", type: "button", onclick: () => select("settings") }, "Back to Settings")
      : h("button", { class: "btn quiet other-ways", type: "button", onclick: () => { ui.chooser = true; dismissToast(); render(); } }, "Other ways to go online…"),
    h("span", { class: "msg" }), check, verify, done],
  };
}

// ---------- Cloudflare Tunnel ----------

const CF_INSTALL = {
  darwin: ["Pintu uses Cloudflare's cloudflared tool to run the tunnel. Install it with Homebrew, then click Check again.", "brew install cloudflared"],
  windows: ["Pintu uses Cloudflare's cloudflared tool to run the tunnel. Install it with winget, then click Check again.", "winget install Cloudflare.cloudflared"],
  linux: ["Pintu uses Cloudflare's cloudflared tool to run the tunnel. Install it from Cloudflare's packages, then click Check again.", ""],
};
const CF_DOWNLOADS = "https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/";

async function checkCloudflared() {
  try { ui.cfFound = (await api("network/cloudflared", {})).found; } catch { ui.cfFound = false; }
  render();
}

function viewCloudflare(s, { app = false } = {}) {
  const n = s.network;
  const listen = n.listen || "127.0.0.1:8787";
  const target = "http://" + listen;
  const live = n.route === "cloudflare";
  const host = (n.origin || "").replace(/^https?:\/\//, "");
  const back = app ? h("button", { class: "btn", type: "button", onclick: () => { ui.cfSetup = false; ui.cfEdit = false; select("settings"); } }, "Back to Settings")
    : h("button", { class: "btn quiet other-ways", type: "button", onclick: () => { ui.chooser = true; dismissToast(); render(); } }, "Other ways to go online…");
  const base = { where: "cloudflare", title: app ? "Cloudflare Tunnel" : "Go online", tb: app ? [] : undefined };

  // Running: say how the tunnel is doing.
  if (live && !ui.cfEdit) {
    let status;
    switch (n.phase) {
      case "tunnel_starting":
        status = h("div", { class: "waiting" }, spinner(), "Starting cloudflared…"); break;
      case "verifying":
        status = h("div", { class: "waiting" }, spinner(), `Waiting for ${host} to come online…`); break;
      case "ready":
        status = h("div", { class: "group" }, row(okSt(), label(`Reachable at ${host}.`,
          "Cloudflare stops requests after 100 seconds, so Pintu caps commands at 90 seconds."))); break;
      case "tunnel_stopped":
        status = h("div", { class: "callout err" }, icon("alert"), h("span", {}, n.probe === "bad_token"
          ? `Cloudflare didn't accept this tunnel token (${n.detail}). Copy it again from your tunnel's install screen, then use Change token or hostname.`
          : `cloudflared stopped (${n.detail || "no details"}). Check the tunnel log or make sure the token is valid.`)); break;
      case "error":
        status = h("div", { class: "callout err" }, icon("alert"), h("span", {}, n.probe === "port_in_use" ? probeMessage({ code: "port_in_use" }, "", listen) : n.detail || "Something went wrong.")); break;
      default:
        status = h("div", { class: "callout err" }, icon("alert"), h("span", {}, cfProblem(n, host, target), h("span", { class: "muted" }, " Pintu checks again every 30 seconds.")));
    }
    const log = ui.cfLog;
    return {
      ...base,
      key: ["cf-live", n, log, app],
      pane: [
        intro("cloud", "Pintu runs your Cloudflare Tunnel and checks that it reaches this copy of Pintu."),
        sec(null, null, h("div", { class: "group" },
          row(label("Public address"), h("code", { class: "val selectable" }, n.origin)),
          row(label("Cloudflare forwards to"), h("code", { class: "val selectable" }, target)))),
        h("div", { class: "probe-result" }, status),
        h("div", { class: "srv-actions mt-12" },
          h("button", { class: "btn small", type: "button", onclick: async (ev) => busy(ev.currentTarget, async () => {
            if (log) ui.cfLog = null; else ui.cfLog = (await api("network/log", {})).lines;
            render();
          }) }, icon("scroll"), log ? "Hide tunnel log" : "View tunnel log"),
          h("button", { class: "btn small", type: "button", onclick: (ev) => busy(ev.currentTarget, async () => {
            try { await api("network/route", { mode: "cloudflare" }); toast("Tunnel restarted."); } catch (e) { toast(e.message, "err"); }
            await refresh();
          }) }, icon("rotate"), "Restart tunnel"),
          h("button", { class: "btn small", type: "button", onclick: () => { ui.cfEdit = true; ui.cfFound = undefined; render(); } }, icon("pencil"), "Change token or hostname")),
        log ? logBox(log) : null,
      ],
      bbar: [back, h("span", { class: "msg" })],
    };
  }

  // Not installed yet.
  if (ui.cfFound === undefined) {
    checkCloudflared();
    return { ...base, key: ["cf-check"], pane: [h("div", { class: "waiting" }, spinner(), "Looking for cloudflared…")], bbar: [back, h("span", { class: "msg" })] };
  }
  if (!ui.cfFound) {
    const [body, cmd] = CF_INSTALL[s.os] || CF_INSTALL.linux;
    const again = h("button", { class: "btn primary", type: "button", onclick: (ev) => busy(ev.currentTarget, async () => {
      await checkCloudflared();
      if (!ui.cfFound) toast("Still couldn't find cloudflared in your shell PATH.", "err");
    }, "Checking…") }, "Check again");
    return {
      ...base,
      key: ["cf-install", s.os],
      pane: [
        intro("cloud", "Run a Cloudflare Tunnel on your own domain. Pintu starts and supervises cloudflared for you."),
        sec("Install cloudflared first", null, h("div", { class: "group" }, h("div", { class: "row top" }, h("span", { class: "label" }, body,
          cmd ? urlbox(cmd) : null,
          h("span", { class: "row-links" }, ext(CF_DOWNLOADS, "Cloudflare download guide", "link small")))))),
      ],
      bbar: [back, h("span", { class: "msg" }), again],
    };
  }

  // The guide and the form.
  const token = h("textarea", { class: "paste", rows: 2, spellcheck: "false", placeholder: "eyJ… or cloudflared service install eyJ…", "aria-label": "Tunnel token or install command" });
  const hostIn = h("input", { class: "mono-in", value: live ? host : "", placeholder: "pintu.yourdomain.com", spellcheck: "false", autocomplete: "off", "aria-label": "Public hostname" });
  const tokenNote = h("p", { class: "note" });
  token.addEventListener("input", () => {
    const v = token.value.trim();
    const m = v.match(/eyJ[A-Za-z0-9_\-+/=]{40,}/);
    if (m && m[0] !== v) say(tokenNote, "Token extracted from your pasted command.", "ok"); else say(tokenNote, "");
  });
  const result = h("div", { class: "probe-result" });
  const connect = h("button", { class: "btn primary", type: "button" }, "Connect & verify");
  connect.onclick = () => busy(connect, async () => {
    if (hasSetup(s) && n.route !== "cloudflare") {
      const keeps = s.touch_id.available ? `${W.Local}, your authenticator app, and all your MCP servers stay as they are.` : "Your authenticator app and all your MCP servers stay as they are.";
      if (!await ask({ title: "Move Pintu to a new address?", ok: "Continue",
        body: ["Changing your address locks all access, disconnects Claude, and removes existing passkeys (passkeys are bound to the address). You'll re-add Pintu in Claude and add your passkeys again.",
          keeps + (n.route === "funnel" ? " Your Tailscale sign-in is kept, so switching back later is quick." : "")] })) return;
    }
    try {
      await api("network/cloudflare", { token: token.value, host: hostIn.value });
      ui.cfEdit = false; ui.cfSetup = false;
      await refresh();
    } catch (e) {
      result.replaceChildren(h("div", { class: "callout err" }, icon("alert"), h("span", {}, e.message)));
    }
  }, "Connecting…");
  return {
    ...base,
    pending: true,
    key: ["cf-form", live, listen],
    pane: [
      intro("cloud", "Run a Cloudflare Tunnel on your own domain. Pintu starts and supervises cloudflared for you."),
      h("div", { class: "callout mb-16" }, icon("info"), h("span", {}, "Cloudflare decrypts traffic at its edge and stops requests after 100 seconds, so Pintu caps commands at 90 seconds.")),
      h("div", { class: "group numbered" },
        h("div", { class: "row top" }, h("span", { class: "n" }, "1"), h("span", { class: "label" },
          "In Cloudflare Zero Trust, open ", h("strong", {}, "Networks → Connectors"), " (or ", h("strong", {}, "Tunnels"), "), click ", h("strong", {}, "Create a tunnel"), " (Cloudflared), and name it ", h("strong", {}, "Pintu"), ".",
          h("span", { class: "row-links" }, ext("https://one.dash.cloudflare.com/", "Open Cloudflare Zero Trust", "btn small")))),
        h("div", { class: "row top" }, h("span", { class: "n" }, "2"), h("span", { class: "label" },
          "On the install screen, copy the command (or just the tunnel token) and paste it below:",
          h("div", { class: "field mt-8" }, token, tokenNote, h("span", { class: "fh" }, `Stored encrypted on ${W.computer}.`)))),
        h("div", { class: "row top" }, h("span", { class: "n" }, "3"), h("span", { class: "label" },
          "Click ", h("strong", {}, "Next"), " to ", h("strong", {}, "Published application routes"), " (or ", h("strong", {}, "Public Hostname"), "), pick your domain (e.g. ", h("code", {}, "pintu.yourdomain.com"), "), and point it to ", h("strong", {}, "HTTP"), ":",
          urlbox(target),
          h("label", { class: "field mt-12" }, h("span", { class: "fl" }, "Public hostname"), hostIn)))),
      result,
    ],
    bbar: [ui.cfEdit ? h("button", { class: "btn", type: "button", onclick: () => { ui.cfEdit = false; render(); } }, "Cancel") : back, h("span", { class: "msg" }), connect],
  };
}

// Why a running Cloudflare Tunnel doesn't reach Pintu, from the check.
function cfProblem(n, host, target) {
  const code = +((n.detail || "").match(/HTTP (\d+)/) || [])[1];
  switch (n.probe) {
    case "dns": return `${host} doesn't resolve yet. Add it under your tunnel's Published application routes (DNS can take a moment).`;
    case "elsewhere": return `${host} isn't routed to this tunnel. Check the hostname and make sure it's listed under Published application routes.`;
    case "upstream": if (code === 502) return `Cloudflare reached your tunnel, but the tunnel couldn't reach Pintu. Check that the route for ${host} points to ${target}.`;
  }
  return `cloudflared is running, but ${host} didn't reach Pintu yet. Check that the published application route points to ${target}.`;
}

// The tunnel log, newest lines in view (unless the owner scrolled up).
function logBox(lines) {
  const prev = document.querySelector(".log-box");
  const pinned = !prev || prev.scrollTop + prev.clientHeight >= prev.scrollHeight - 8;
  const top = prev ? prev.scrollTop : 0;
  const el = h("pre", { class: "log-box selectable mt-12" }, lines.length ? lines.join("\n") : "No log output yet.");
  requestAnimationFrame(() => { el.scrollTop = pinned ? el.scrollHeight : top; });
  return el;
}

// The certificate wait: count up while Pintu is asking Tailscale; between
// attempts, count down to the next one ("checking again in 8 s"), with the
// bar draining to it.
function tickCertificate() {
  if (!state || state.network.phase !== "certificate") { ui.certSince = 0; ui.slowShown = false; return; }
  if (!ui.certSince) ui.certSince = Date.now();
  const n = state.network;
  const s = certElapsed();
  // Crossing 90 s changes the card ("Taking longer than usual"); ticks can
  // be skipped (sleep, a hidden window), so compare, don't test for 90.
  if (mode === "setup" && (s >= 90) !== !!ui.slowShown) { ui.slowShown = s >= 90; render(); }
  const el = $("cert-elapsed"), rowEl = $("cert-row"), bar = $("cert-progress");
  if (!el) return;
  const now = Date.now();
  const retryAt = n.cert_retry_at ? n.cert_retry_at * 1000 : 0;
  if (retryAt !== ui.retryAt) { ui.retryAt = retryAt; ui.retryFrom = now; }
  el.textContent = fmtElapsed(s);
  if (retryAt > now) {
    const left = Math.ceil((retryAt - now) / 1000);
    rowEl.textContent = `Not ready yet · checking again in ${left} s`;
    bar.className = "progress wait";
    bar.firstChild.style.width = (100 * (retryAt - now) / Math.max(1, retryAt - ui.retryFrom)).toFixed(1) + "%";
  } else {
    rowEl.textContent = (s >= 90 ? "Still trying · " : "Getting it · ") + fmtElapsed(s);
    bar.className = "progress busy";
    bar.firstChild.style.width = "";
  }
}
setInterval(tickCertificate, 1000);

// ---------- setup 2: connect Claude ----------

function stepClaude(s) {
  const reqs = s.connect_requests || [];
  const url = s.connector.url;
  if (reqs.length) {
    const r = reqs[0];
    return {
      key: ["req", r.id, r.code, s.touch_id.available],
      pane: [intro("link", "Claude opened Pintu's sign-in page. Check the code, then approve the connection."), requestCard(r, "connect", s)],
      bbar: desktop && s.os !== "linux" ? [msg(`You can also approve from the Pintu icon in the ${W.tray}.`, "bell")] : [],
    };
  }
  if (connected(s)) {
    const g = (s.connections || [])[0];
    return {
      key: ["connected", g && g.id],
      pane: [intro("link", "Claude is connected. Pintu stays locked until you unlock it."),
        sec(null, null, h("div", { class: "group" }, row(okSt(), label(g ? g.client : "Claude",
          g ? `Approved with ${viaShort[g.approved_via] || g.approved_via} ${ago(g.created_at)}` : "Last connected " + ago(s.connector.last_seen)))))],
    };
  }
  const m = s.connector.mode;
  return {
    key: ["how", url, m],
    pane: [
      intro("link", "Add Pintu as a custom connector in Claude:"),
      h("div", { class: "group numbered" },
        h("div", { class: "row top" }, h("span", { class: "n" }, "1"), label(["In Claude, open ", h("strong", {}, "Customize → Connectors → Add custom connector"), "."],
          "On a Team or Enterprise plan? Go to Settings → Connectors instead.")),
        h("div", { class: "row top" }, h("span", { class: "n" }, "2"), h("span", { class: "label" }, "Name it ", h("strong", {}, "Pintu"), " and paste this URL:", urlbox(url))),
        h("div", { class: "row top" }, h("span", { class: "n" }, "3"), h("span", { class: "label" },
          m === "oauth" ? ["Click ", h("strong", {}, "Add"), ". Claude opens a Pintu page to confirm the connection."]
            : m === "key" ? ["Under ", h("strong", {}, "Request headers"), ", add the key from Settings → MCP clients, then click ", h("strong", {}, "Add"), "."]
              : ["Click ", h("strong", {}, "Add"), ". Nothing else to enter."]))),
      sketch(url),
    ],
    bbar: [msg(m === "oauth" ? "When Claude opens the sign-in page, you'll approve it right here." : ""),
      h("span", { class: "btn waitbtn" }, spinner(), m === "oauth" ? "Waiting for Claude…" : "Waiting for Claude to connect…")],
  };
}

// Claude's dialog, drawn as a picture (nothing in it is clickable).
function sketch(url) {
  return h("figure", { class: "shot", "aria-hidden": "true" },
    h("figcaption", {}, icon("eye"), "In Claude, it looks like this"),
    h("div", { class: "shot-wrap" },
      h("div", { class: "shot-frame" },
        h("div", { class: "shot-chrome" }, h("i"), h("i"), h("i"), h("span", {}, "claude.ai · Customize · Connectors")),
        h("div", { class: "shot-body" },
          h("div", { class: "shot-title" }, "Add custom connector"),
          h("div", { class: "shot-fields" },
            h("div", { class: "shot-f" }, h("span", { class: "lbl" }, "Name"), h("span", { class: "in" }, "Pintu")),
            h("div", { class: "shot-f" }, h("span", { class: "lbl" }, "Remote MCP server URL"), h("span", { class: "in hl" }, url))),
          h("div", { class: "shot-foot" }, h("span"), h("span", { class: "shot-btn" }, "Add")))),
      h("span", { class: "pointer" }, icon("arrowLeft"), "Paste the URL here")));
}

// A request card: Approve and Deny, and the code: as keycaps to compare when
// connecting an app, in small print for an unlock.
function requestCard(r, kind, s) {
  const local = s.touch_id.available;
  const client = kind === "connect" ? r.client_name || "Claude" : appName(r);
  const link = kind === "unlock" && s.request_base ? s.request_base + r.id : "";
  const note = h("p", { class: "note", role: "status" });
  const verb = kind === "connect" ? "Approve" : "Unlock";
  const approve = local
    ? h("button", { class: "btn primary grow", type: "button" }, icon(W.localIcon), `${verb} with ${W.local}`)
    : link ? h("button", { class: "btn primary grow", type: "button" }, `${verb} in browser`, icon("external")) : null;
  const deny = h("button", { class: "btn", type: "button" }, "Deny");
  if (approve) {
    approve.onclick = () => local
      ? decide(r, true, approve, deny, note, kind === "connect" ? (mode === "setup" ? `Connected. Returning to ${client}…` : `Approved. ${client} is now connected.`) : `Unlocked for ${client}. Tell ${client} you've unlocked to continue.`)
      : openLink(link);
  }
  deny.onclick = () => decide(r, false, approve, deny, note, kind === "connect" && mode === "setup" ? "Connection denied." : "Request denied.");
  const title = kind === "connect" ? `${client} wants to connect` : r.reason || `${client} wants to unlock ${W.computer}`;
  const body = kind === "connect"
    ? ["Make sure the sign-in page shows ", h("b", { class: "code-inline" }, r.code),
      r.redirect_host ? ` (returns to ${r.redirect_host}). ` : ". ",
      "Pintu stays locked until you unlock it."]
    : ["Code ", h("span", { class: "code-quiet" }, r.code), " · Expires ", live("until", r.expires_at)];
  return h("div", { class: "req" },
    h("div", { class: "eyebrow" }, h("span", { class: "dot accent" }), kind === "connect" ? "Connection request" : "Waiting for approval",
      h("span", { class: "when" }, kind === "connect" ? ["Expires ", live("until", r.expires_at)] : [`from ${client} · `, live("ago", r.created_at)])),
    h("div", { class: "cols" },
      h("div", { class: "left" }, h("h2", { class: "selectable" }, title), h("p", {}, ...body),
        !approve ? h("p", { class: "faint small mt-8" }, kind === "connect" ? `Approve it with your passkey on the page ${client} opened.` : "Unlock on your phone, or with an authenticator code.") : null,
        kind === "unlock" && approve && local ? idlePick(s.limits.presets, idleChoice(s, r.id), (v) => { ui.idle = v; render(); }) : null,
        kind === "connect" ? replaceCheck(r, (on) => api(`requests/${encodeURIComponent(r.id)}/replace`, { replace: on })) : null,
        h("div", { class: "actions" }, deny, approve), note),
      kind === "connect" ? h("div", { class: "well" }, keys(r.code, "md")) : null));
}

async function decide(r, approve, approveBtn, denyBtn, note, okText) {
  if (approveBtn) approveBtn.disabled = true;
  denyBtn.disabled = true;
  say(note, approve ? `Confirm with ${W.local}…` : "");
  try {
    await api(`requests/${encodeURIComponent(r.id)}/${approve ? "approve" : "deny"}`, approve ? { idle_seconds: ui.idle || 0 } : {});
    ui.idleFor = null;
    say(note, "");
    toast(okText);
  } catch (e) {
    say(note, e.message, "err");
    if (approveBtn) approveBtn.disabled = false;
    denyBtn.disabled = false;
  }
  setTimeout(refresh, 300);
}

// ---------- setup (Linux): unlocking with the password ----------

const localWhat = "Unlock Pintu in its window by typing your password, or with a fingerprint if you use one.";

function localButton(note, cls) {
  const b = h("button", { class: cls, type: "button" }, "Turn on");
  b.onclick = () => busy(b, async () => {
    say(note, "Your desktop is asking for an administrator's password…");
    try { await api("local/setup", {}); say(note, ""); } catch (e) { say(note, e.message, "err"); }
    await refresh();
  });
  return b;
}

function stepLocal(s) {
  const on = s.touch_id.available;
  const note = h("p", { class: "note", role: "status" });
  return {
    key: ["local", on, s.touch_id.can_set_up],
    pane: [
      intro("lock", on ? "You can unlock Pintu here with your password." : "Unlock Pintu here with your password, whenever Claude asks."),
      h("div", { class: "group icons" }, row(tile("lock"), label("Your password", on ? "Your desktop asks for it, or for a fingerprint if you use one. Pintu never sees it." : "Your desktop asks for it, not Pintu, so Pintu never sees it. If you use a fingerprint, that works too."), on ? okSt() : null)),
      on ? null : h("p", { class: "foot" }, "Turning this on adds one small file to your system, so your desktop asks for an administrator's password once."),
      note,
    ],
    bbar: on ? [] : [msg("You can turn this on anytime in Settings."),
      h("button", { class: "btn", type: "button", onclick: () => { ui.localSkipped = true; remember("pintu_skip_local", "1"); render(); } }, "Skip for now"),
      localButton(note, "btn primary")],
  };
}

// ---------- setup 3: passkey ----------

function stepPasskey(s, step) {
  const touch = s.touch_id.available;
  const keysList = s.passkeys || [];
  if (keysList.length) {
    return {
      key: ["has", keysList.map((k) => k.id)],
      pane: [intro("key", "Your passkey is ready. Unlock Pintu from the link Claude shows in the chat, on your phone or in a browser."),
        sec(null, null, h("div", { class: "group" }, keysList.map((k) => row(okSt(), label(k.device || "Passkey", "Added " + ago(k.created_at))))))],
    };
  }
  const e = ui.enroll && ui.enroll.where === "setup" ? ui.enroll : null;
  const how = ui.passkeyHow;
  const opt = (id, ic, t, d) => h("button", { class: "opt" + (how === id ? " on" : ""), type: "button", "aria-pressed": how === id ? "true" : "false",
    onclick: () => pickPasskey(id) }, tile(ic), h("span", {}, h("span", { class: "t" }, t), h("span", { class: "d" }, d)));
  let detail;
  if (how === "phone" && e) {
    detail = h("div", { class: "qr" },
      h("div", { class: "qrtile" }, h("img", { src: e.qr, alt: "QR code that adds your phone", width: 132, height: 132 })),
      h("ol", { class: "qsteps" },
        h("li", {}, h("span", { class: "n" }, "1"), h("span", {}, "Scan this code with your phone's camera and open the link.")),
        h("li", {}, h("span", { class: "n" }, "2"), h("span", {}, "Tap ", h("b", {}, "Create passkey"), s.os === "darwin" ? " and confirm with Face ID or Touch ID." : " and confirm with your face, fingerprint, or screen lock.")),
        h("li", { class: "meta" }, spinner(), h("span", {}, "Waiting for your phone · expires ", live("until", e.expires_at))),
        h("li", {}, copyButton(e.link, "Copy link"))));
  } else if (how === "mac" && e && ui.macOpened) {
    detail = h("div", { class: "mac-wait" },
      h("p", {}, "Finish creating your passkey in the browser tab that just opened."),
      h("div", { class: "waiting mt-12" }, spinner(), "Waiting for your passkey…"),
      h("div", { class: "actions" }, h("a", { class: "btn small", href: e.link, target: "_blank", rel: "noopener noreferrer" }, "Open tab again", icon("external"))));
  } else if (how === "mac") {
    detail = h("div", { class: "mac-wait" },
      h("p", {}, s.os === "darwin" ? "Your browser asks for Touch ID and saves the passkey. With iCloud Keychain or a password manager, it syncs to your phone too." : "Your browser creates the passkey and saves it."),
      h("div", { class: "actions" }, h("button", { class: "btn primary", type: "button", onclick: (ev) => {
        ui.macOpened = true;
        if (e) { openLink(e.link); render(); } else busy(ev.currentTarget, () => startEnroll("mac", "setup"));
      } }, "Create a passkey", icon("external"))));
  } else {
    detail = h("div", { class: "waiting" }, spinner(), "Getting a code…");
  }
  return {
    key: ["choose", how, e && e.link, ui.macOpened],
    pane: [
      intro("key", touch
        ? `${W.Local} works whenever you're at ${W.computer}. Add a passkey if you also want to unlock Pintu from your phone or browser.`
        : "Create a passkey so you can unlock Pintu with Face ID, Touch ID, or your device lock."),
      h("div", { class: "group choice" },
        h("div", { class: "opts" },
          opt("mac", "laptop", `Create a passkey on ${W.computer}`, s.os === "darwin" ? "Uses Touch ID and syncs to your iPhone via iCloud Keychain or your password manager." : "Uses your browser. If your passkeys sync, your phone can approve too."),
          opt("phone", "phone", "Use my phone instead", "Scan a QR code — works on any phone, no syncing needed.")),
        h("div", { class: "detail" }, detail)),
      s.approval_page === "tailnet" ? h("p", { class: "foot" }, "Approval pages are limited to your Tailscale network. Your phone needs Tailscale connected to approve.") : null,
    ],
    bbar: touch ? [msg("You can add a passkey anytime in Settings."), h("button", { class: "btn", type: "button", onclick: () => {
      ui.skipped = true; remember("pintu_skip_passkey", "1"); render();
    } }, "Skip for now")] : [],
  };
}

function pickPasskey(how) {
  ui.passkeyHow = how;
  if (how === "phone" && !(ui.enroll && ui.enroll.where === "setup")) startEnroll("phone", "setup");
  if (ui.enroll && ui.enroll.where === "setup") ui.enroll.how = how;
  render();
}

let enrolling = false;
async function startEnroll(how, where, note) {
  if (enrolling) return;
  enrolling = true;
  try {
    const r = await api("phone/link", {});
    ui.enroll = { ...r, how, where, count: (state.passkeys || []).length };
    if (how === "mac") openLink(r.link);
    render();
  } catch (e) {
    if (note && note._set) note._set(e.message, "err"); else toast(e.message, "err");
  } finally {
    enrolling = false;
  }
}

// ---------- setup 4: done ----------

function stepDone(s, list) {
  const g = (s.connections || [])[0];
  const k = (s.passkeys || []);
  const prompt = `Use Pintu to check what's on ${W.my}.`;
  return {
    key: ["done", host(s), g && g.id, k.map((x) => x.id), desktop && desktop.autostart, s.totp.enrolled, s.screenshots],
    title: "Setup complete",
    paneClass: "flush ready-pane",
    pane: [h("div", { class: "ready-grid" },
      h("div", { class: "ready-main" },
        h("div", { class: "appicon" }, mark(), h("span", { class: "st ok" }, icon("check"))),
        h("h2", {}, "Pintu is ready"),
        h("p", { class: "muted mt-4" }, `Open a Claude chat and try unlocking ${W.computer}:`),
        h("div", { class: "group prompt mt-12" }, h("q", { class: "selectable" }, prompt), copyButton(prompt, "Copy prompt")),
        h("p", { class: "foot" }, (s.passkeys || []).length ? "Claude will send a link and a short code. Unlock, then tell Claude you're ready." : `Claude will show a short code. ${s.os === "linux" ? "Unlock in Pintu" : `Unlock from the ${W.tray}`}, then tell Claude you're ready.`),
        desktop ? h("div", { class: "group icons mt-20" }, autostartRow(), screenshotsRow(s)) : null),
      h("aside", { class: "ready-side" },
        h("div", { class: "sec-h" }, h("span", {}, "Summary")),
        h("div", { class: "group sum" },
          row(okSt(), label("Online", h("code", {}, host(s)))),
          row(okSt(), label("Connected to Claude", g ? "Approved with " + (viaShort[g.approved_via] || g.approved_via) : "")),
          row(okSt(), k.length ? label("Passkey ready", k[k.length - 1].device) : label(`${W.Local} on ${W.computer}`, "Add a passkey anytime in Settings"))),
        s.totp.enrolled ? null : h("p", { class: "tip" }, icon("info"), h("span", {}, "Use voice chats? Add an ", h("b", {}, "authenticator app"), " in Settings to unlock by speaking a 6-digit code."))))],
    bbar: [msg(!desktop ? "" : s.os === "linux" ? "Pintu keeps running in the background, and tells you when Claude asks." : `Pintu stays in the ${W.tray}. Requests open automatically.`),
      h("button", { class: "btn primary", type: "button", onclick: () => { mode = "app"; ui.sel = "all"; render(); } }, "Open Dashboard", icon("arrowRight"))],
  };
}

// "Open Pintu at login": on by default.
function autostartRow() {
  const input = h("input", { type: "checkbox", role: "switch", checked: !!desktop.autostart, id: "autostart", "aria-label": "Open Pintu at login" });
  input.onchange = async () => {
    try { await api("desktop/autostart", { on: input.checked }); } catch (e) { toast(e.message, "err"); input.checked = !input.checked; }
    refresh();
  };
  return h("label", { class: "row", for: "autostart" }, tile("power"),
    label("Open Pintu at login", `Claude can only reach ${W.computer} while Pintu is running.`),
    h("span", { class: "switch" }, input, h("span", { class: "knob", "aria-hidden": "true" })));
}

// Linux: the desktop asks once whether Pintu may take screenshots. Better now
// than when Claude wants one and nobody is there.
function screenshotsRow(s) {
  if (!s.screenshots) return null;
  const b = h("button", { class: "btn small", type: "button" }, "Allow");
  b.onclick = () => busy(b, async () => {
    try { await api("permissions/screen", {}); } catch (e) { toast(e.message, "err"); }
    await refresh();
  });
  return row(tile("eye"), label("Screenshots", s.screenshots === "yes" ? "Claude can see your screen while Pintu is unlocked." : "Lets Claude see your screen while Pintu is unlocked. Your desktop asks you once."),
    s.screenshots === "yes" ? h("span", { class: "on-txt" }, h("span", { class: "dot ok" }), "Allowed") : b);
}

// ---------- app: source list ----------

const waitingList = (s) => [
  ...(s.connect_requests || []).map((r) => ({ ...r, kind: "connect" })),
  ...(s.pending || []).map((r) => ({ ...r, kind: "unlock" })),
];
const startOfToday = () => { const d = new Date(); d.setHours(0, 0, 0, 0); return d.getTime(); };

// Unlocks (internally, sessions): the current ones, and today's that locked.
function activeList(s) {
  const byId = new Map(hist.map((x) => [x.id, x]));
  return (s.sessions || []).map((x) => ({ ...byId.get(x.id), ...x, app: x.app ? x.app.name : (byId.get(x.id) || {}).app, active: true }));
}
const actions = (x) => (x.commands || 0) + (x.reads || 0) + (x.writes || 0) + (x.tools || 0);
const chatActions = actions;
const chatTitle = (id) => { const c = chatList.find((x) => x.id === id); return c ? c.title || "Untitled chat" : ""; };
const appName = (x) => (x && (typeof x.app === "string" ? x.app : x.app && x.app.name)) || "Claude";
// An unlock's title: what Claude said it wanted, or how it was unlocked.
const windowTitle = (x) => (x.reason === "Unlocked from the menu bar" || x.reason === "Unlocked from the system tray") ? `Unlocked from ${W.tray}`
  : x.reason || `Unlocked for ${appName(x)}`;
// The idle window chosen when unlocking (seconds). It starts at the first
// preset for each new thing to unlock (a request, or the door once it's
// locked again): it never carries over.
function idleChoice(s, what) {
  const p = s.limits.presets || [];
  if (what !== ui.idleFor || !p.includes(ui.idle)) { ui.idleFor = what; ui.idle = p[0]; }
  return ui.idle;
}
const idleHint = (s) => `Extends while active · ${duration(Math.max(s.limits.max_seconds, ui.idle || 0))} max`;
// Short enough for the sidebar.
const viaSide = { passkey: "Passkey", totp: "Code", get local() { return viaTitle.local; } };

function select(sel) {
  if (sel !== ui.sel) { for (const k of Object.keys(notes)) delete notes[k]; dismissToast(); }
  if (sel === "tools" && ui.sel !== "tools") loadDiscover();
  ui.sel = sel;
  if (sel.startsWith("sess:")) loadSession(sel.slice(5));
  if (sel.startsWith("chat:")) loadChat(sel.slice(5));
  render();
  $("pane").scrollTop = 0;
}

function appSide(s) {
  const wait = waitingList(s), act = activeList(s);
  const navi = (sel, ind, t, sub, { cls = "", subCls = "" } = {}) => h("button", {
    class: "navi" + (ui.sel === sel ? " on" : "") + (cls ? " " + cls : ""), type: "button", onclick: () => select(sel), "aria-current": ui.sel === sel ? "page" : null,
  }, ind, h("span", { class: "two" }, h("span", { class: "t" }, t), sub ? h("span", { class: "s" + (subCls ? " " + subCls : "") }, sub) : null));
  return [
    h("div", { class: "side-top" }),
    h("div", { class: "brand" }, mark(), h("b", {}, "Pintu")),
    h("button", { class: "navi" + (ui.sel === "all" ? " on" : ""), type: "button", onclick: () => select("all") }, icon("list"), h("span", { class: "t" }, "All activity")),
    wait.length ? [h("div", { class: "side-h" }, h("span", {}, "Waiting"), h("span", { class: "badge" }, String(wait.length))),
      wait.map((r) => navi("req:" + r.id, h("span", { class: "pend" }),
        r.kind === "connect" ? `${r.client_name || "Claude"} wants to connect` : r.reason || `${appName(r)} wants to unlock ${W.computer}`,
        ["Expires in ", live("short", r.expires_at)], { subCls: "accent" }))] : null,
    // The lock: per app.
    act.length
      ? [h("div", { class: "side-h" }, h("span", {}, "Unlocked"), h("span", { class: "n" }, String(act.length))),
        act.map((x) => navi("sess:" + x.id, liveRing(x.idle_expires_at, x.idle_seconds), appName(x),
          [live("short", x.idle_expires_at), ` left · ${viaSide[x.approved_via] || x.approved_via}`]))]
      : [h("div", { class: "side-h" }, h("span", {}, "Locked")), h("p", { class: "side-empty locked" }, icon("doorClosed"), `Nothing can use ${W.computer}`)],
    // The log: per chat.
    chatList.length ? [h("div", { class: "side-h" }, h("span", {}, "Chats")),
      chatList.slice(0, 12).map((c) => navi("chat:" + c.id, h("span", { class: "chat-ic" }, icon("message")), c.title || "Untitled chat",
        [(s.apps || []).length > 1 ? `${c.app} · ` : "", live("ago", c.last_used), ` · ${plural(chatActions(c), "action", "actions")}`]))] : null,
    h("div", { class: "side-spacer" }),
    updateNavi(s),
    toolsNavi(),
    h("button", { class: "navi settings-row" + (ui.sel === "settings" ? " on" : ""), type: "button", onclick: () => select("settings") },
      icon("sliders"), h("span", { class: "t" }, "Settings"), h("span", { class: "kbd" }, W.settingsKey)),
    sideFoot(s),
  ];
}

function renderApp() {
  const s = state;
  // Keep the selection meaningful as things change underneath it.
  const wait = waitingList(s);
  for (const r of wait) {
    if (!ui.seen.has(r.id)) {
      ui.seen.add(r.id);
      // A new request: show it, unless the owner is in the middle of
      // something (a dialog, or another request).
      if (!ui.sel.startsWith("req:") && !document.querySelector("dialog[open]")) ui.sel = "req:" + r.id;
    }
  }
  if (ui.sel.startsWith("req:") && !wait.some((r) => "req:" + r.id === ui.sel)) {
    const id = ui.sel.slice(4);
    const started = hist.find((x) => x.request_id === id) || (s.sessions || []).find((x) => x.request_id === id);
    ui.sel = started ? "sess:" + started.id : "all";
    if (started) loadSession(started.id);
  }
  patch($("side"), JSON.stringify(["app", ui.sel, wait.map((r) => [r.id, r.reason]), (s.sessions || []).map((x) => [x.id, x.idle_expires_at, x.reason]),
    hist.map((x) => [x.id, x.ended, actions(x)]), chatList.map((c) => [c.id, c.title, c.last_used, actions(c)]), (s.apps || []).length,
    status(s), s.network.machine, W.settingsKey, toolsBadge(), updateNews(s)]), () => appSide(s));

  let v;
  if (ui.sel === "settings") v = viewSettings(s);
  else if (ui.sel === "network") v = s.network.route === "cloudflare" || ui.cfSetup ? viewCloudflare(s, { app: true })
    : s.network.route === "proxy" ? viewProxy(s, { app: true }) : viewSettings(s);
  else if (ui.sel === "tools") v = viewTools(s);
  else if (ui.sel.startsWith("req:")) v = viewRequest(s, wait.find((r) => "req:" + r.id === ui.sel));
  else if (ui.sel.startsWith("sess:")) v = viewSession(s, ui.sel.slice(5));
  else if (ui.sel.startsWith("chat:")) v = viewChat(s, ui.sel.slice(5));
  else v = viewAll(s);
  show(v);
}

// ---------- app: views ----------

// Activity rows: the shared table for All activity and a session.
const ACT = {
  run_command: ["terminal", "Ran"], read_file: ["fileText", "Read"], write_file: ["filePen", "Wrote"],
  screenshot: ["eye", "Saw"],
  mcp_servers: ["plug", "Viewed"], add_mcp_server: ["plug", "Added"], remove_mcp_server: ["plug", "Removed"],
  session_requested: ["message", "Requested"], session_approved: ["shield", "Approved", "accent"], session_denied: ["ban", "Denied", "bad"],
  session_started: ["doorOpen", "Unlocked", "accent"], session_ended: ["doorClosed", "Locked"], auth_failed: ["alert", "Auth failed", "bad"],
  lockout: ["lock", "Paused", "bad"], setup: ["sliders", "Setup"], connection: ["link", "Connected"],
};
// Claude managing Pintu's MCP servers.
const MANAGE = ["mcp_servers", "add_mcp_server", "remove_mcp_server"];
function actOf(e) {
  const k = e.tool || e.event;
  if (e.tool && !ACT[e.tool] && e.detail && e.detail.server) {
    return { ic: "plug", verb: e.detail.server, tone: e.outcome === "error" || e.outcome === "denied" ? "bad" : "" };
  }
  let [ic, verb, tone] = ACT[k] || ["info", e.event];
  if (k === "connection") {
    const t = e.summary || "";
    if (e.outcome === "denied" || /denied|refused/i.test(t)) { verb = "Denied"; tone = "bad"; }
    else if (/disconnect|revok/i.test(t)) { ic = "logOut"; verb = "Disconnected"; }
    else if (/registered/i.test(t)) verb = "Registered";
    else if (/approved/i.test(t)) { ic = "shield"; verb = "Approved"; tone = "accent"; }
    else if (/request/i.test(t)) { ic = "message"; verb = "Requested"; }
  }
  if ((e.tool) && e.outcome === "error") tone = "bad";
  if (e.outcome === "error" && e.tool === "add_mcp_server") verb = "Not added";
  if (e.outcome === "error" && e.tool === "remove_mcp_server") verb = "Not removed";
  // A call while Pintu was locked never ran.
  if (e.tool && e.outcome === "denied") return { ic: "lock", verb: "Refused", tone: "bad" };
  return { ic, verb, tone };
}
function details(e) {
  const d = e.detail || {};
  const extra = [];
  if (d.exit_code !== undefined) extra.push("exit " + d.exit_code);
  if (d.timed_out) extra.push("timed out");
  if (d.error) extra.push(d.error);
  if (e.duration_ms >= 1000) extra.push((e.duration_ms / 1000).toFixed(e.duration_ms >= 10000 ? 0 : 1) + " s");
  const x = extra.length ? h("span", { class: "x" }, extra.join(" · ")) : null;
  if (e.tool && !ACT[e.tool] && d.server) {
    const more = [d.args, d.error].filter(Boolean).join(" · ");
    return [h("span", { class: "tool-title" }, d.title || d.tool), more ? h("span", { class: "x mono" }, more) : null, x];
  }
  if (e.tool && e.outcome === "denied" && d.refused) return [h("code", {}, d.refused), h("span", { class: "x" }, "Pintu was locked")];
  if (e.tool === "run_command") return [h("code", {}, d.command || e.summary), x];
  if (MANAGE.includes(e.tool)) {
    const name = d.mcp_server || (e.tool === "mcp_servers" ? "MCP servers" : "MCP server");
    return [h("span", { class: "tool-title" }, name), d.runs ? h("span", { class: "x mono" }, d.runs) : null, d.error ? h("span", { class: "x" }, d.error) : null];
  }
  if (e.tool === "read_file" || e.tool === "write_file") return [h("code", {}, d.path || e.summary), x];
  if (e.event === "session_approved" || e.event === "session_started") {
    const how = d.approved_via ? h("span", { class: "x" }, "with " + (viaShort[d.approved_via] || d.approved_via)) : null;
    if (d.code) return [h("code", {}, d.code), how];
    if (d.app) return [`For ${d.app}`, how];
  }
  if (e.event === "session_requested" && d.reason) return ["“" + d.reason + "”", d.code ? h("span", { class: "x" }, d.code) : null];
  return [e.summary];
}
// The Chat column: the chat that made the call, as a link to it.
function chatCell(e) {
  const id = e.detail && e.detail.chat;
  const t = id ? chatTitle(id) : "";
  if (!t) return "—";
  return h("button", { class: "link-cell", type: "button", onclick: () => select("chat:" + id) }, t);
}
const chatName = (e) => (e.detail && e.detail.chat && chatTitle(e.detail.chat)) || "";
function dayName(d) {
  const diff = Math.round((startOfToday() - new Date(d).setHours(0, 0, 0, 0)) / 86400000);
  if (diff === 0) return "Today";
  if (diff === 1) return "Yesterday";
  return new Date(d).toLocaleDateString([], { weekday: "long", month: "short", day: "numeric" });
}
// An approval followed by its unlock reads as one event: "Unlocked … with
// passkey". (Approved alone still shows until the app comes back for it.)
function folded(items) {
  const unlocked = new Set(items.filter((e) => e.event === "session_started" && e.request_id).map((e) => e.request_id));
  return items.filter((e) => !(e.event === "session_approved" && unlocked.has(e.request_id)));
}

function table(items, { withSession = true } = {}) {
  items = folded(items);
  const out = [h("div", { class: "thead" }, h("span", { class: "c-time" }, "Time"), h("span", { class: "c-act" }, "Action"),
    h("span", { class: "c-det" }, "Details"), withSession ? h("span", { class: "c-ses" }, "Chat") : null)];
  const counts = new Map();
  for (const e of items) { const d = dayName(e.time); counts.set(d, (counts.get(d) || 0) + 1); }
  let day = "";
  for (const e of items) {
    const d = dayName(e.time);
    if (d !== day) { day = d; out.push(h("div", { class: "day" }, d, h("span", {}, plural(counts.get(d), "event", "events")))); }
    const a = actOf(e);
    out.push(h("div", { class: "tr" },
      h("span", { class: "c-time" }, clock(e.time)),
      h("span", { class: "c-act" + (a.tone ? " " + a.tone : "") }, icon(a.ic), a.verb),
      h("span", { class: "c-det" }, details(e)),
      withSession ? h("span", { class: "c-ses" }, chatCell(e)) : null));
  }
  return out;
}

const KINDS = {
  all: () => true,
  commands: (e) => e.tool === "run_command",
  files: (e) => e.tool === "read_file" || e.tool === "write_file",
  tools: (e) => e.event === "tool_call" && (!!(e.detail && e.detail.server) || MANAGE.includes(e.tool)),
  approvals: (e) => ["session_requested", "session_approved", "session_denied", "session_started", "session_ended", "connection"].includes(e.event) && !e.tool,
};
const act = { items: [], more: false, top: -1, loading: false };

async function loadActivity(older) {
  if (act.loading) return;
  act.loading = true;
  try {
    const before = older && act.items.length ? act.items[act.items.length - 1].seq : 0;
    const r = await api("audit" + (before ? "?before=" + before : ""));
    const got = r.items || [];
    if (older) { act.items.push(...got); act.more = got.length >= 50; }
    else {
      const seen = new Set(got.map((e) => e.seq));
      const rest = act.items.filter((e) => !seen.has(e.seq) && e.seq < (got.length ? got[got.length - 1].seq : Infinity));
      act.items = got.concat(rest);
      if (!rest.length) act.more = got.length >= 50;
    }
  } catch { /* shown as empty; retried on the next change */ }
  act.loading = false;
  render();
}

function viewAll(s) {
  const f = KINDS[ui.filter];
  const q = ui.query.trim().toLowerCase();
  const items = act.items.filter((e) => f(e) && (!q || JSON.stringify([e.summary, e.detail, chatName(e)]).toLowerCase().includes(q)));
  const seg = h("div", { class: "seg", role: "tablist" }, [["all", "All"], ["commands", "Commands"], ["files", "Files"], ...(hist.some((x) => x.tools) || (tl.data && tl.data.servers.length) ? [["tools", "Tools"]] : []), ["approvals", "Access"]].map(([k, t]) =>
    h("button", { type: "button", role: "tab", class: ui.filter === k ? "on" : "", "aria-selected": ui.filter === k ? "true" : "false", onclick: () => { ui.filter = k; render(); } }, t)));
  const showTry = !ui.tryDismissed && !hist.length && !(s.sessions || []).length;
  const prompt = `Use Pintu to check what's on ${W.my}.`;
  const locked = !(s.sessions || []).length && (s.apps || []).length;
  return {
    key: ["all", ui.filter, ui.query, act.items.length, act.items[0] && act.items[0].seq, act.more, showTry, hist.map((x) => [x.id, x.reason]), chatList.map((c) => [c.id, c.title]),
      locked, (s.apps || []).map((a) => a.id), ui.idle, s.touch_id.available],
    tbKey: ["all", ui.filter],
    title: "All activity",
    tb: [seg, searchBox("Filter", ui.query, (v) => { ui.query = v; render(); }, "all-search")],
    paneClass: "flush",
    pane: [
      locked ? lockedBar(s) : null,
      showTry ? h("div", { class: "try" }, h("div", { class: "group prompt" },
        h("span", { class: "label" }, h("span", { class: "sub" }, "Try your first unlock. Open Claude and say:"), h("q", { class: "selectable" }, prompt)),
        copyButton(prompt), h("button", { class: "btn quiet small", type: "button", onclick: () => { ui.tryDismissed = true; remember("pintu_try_dismissed", "1"); render(); } }, "Dismiss"))) : null,
      items.length ? h("div", { class: "log-tbl" }, table(items)) : h("p", { class: "log-empty" },
        act.items.length ? "No matching activity." : "No activity yet. Once you unlock Pintu for Claude, every command, file access, and tool call appears here."),
      act.more && !q && ui.filter === "all" ? h("div", { class: "more-row" }, h("button", { class: "btn small", type: "button", onclick: (ev) => busy(ev.currentTarget, () => loadActivity(true)) }, "Show older")) : null,
    ],
  };
}

// "Pintu is locked": unlock right here, with Touch ID, for one of the
// connected apps.
function lockedBar(s) {
  const apps = s.apps || [];
  const note = h("p", { class: "note", role: "status" });
  const btn = (a) => h("button", { class: "btn" + (apps.length === 1 ? " primary" : ""), type: "button", disabled: !s.touch_id.available,
    onclick: (ev) => busy(ev.currentTarget, () => unlockApp(a, "app", note)) }, icon(s.touch_id.available ? W.localIcon : "doorOpen"), `Unlock for ${a.name}`);
  return h("div", { class: "locked-bar" },
    h("span", { class: "lb-ic" }, icon("doorClosed")),
    h("div", { class: "lb-text" }, h("b", {}, "Pintu is locked"), h("span", {}, s.touch_id.available ? `Claude can't access ${W.computer} until you unlock.`
      : `Claude can't access ${W.computer} until you unlock, from your phone or with an authenticator code.`),
      s.touch_id.available ? idlePick(s.limits.presets, idleChoice(s, "door"), (v) => { ui.idle = v; render(); }, { hint: idleHint(s) }) : null, note),
    s.touch_id.available ? h("div", { class: "lb-act" },
      apps.length > 1 ? h("span", { class: "faint small" }, "Choose an app to unlock:") : null,
      apps.map(btn)) : null);
}

async function unlockApp(a, from, note) {
  if (note) say(note, `Confirm with ${W.local}…`);
  try {
    await api("unlock", { app: a.id, idle_seconds: ui.idle || 0, from });
    ui.idleFor = null;
    if (note) say(note, "");
    toast(`Unlocked for ${a.name}. Locks after ${duration(ui.idle || state.limits.idle_seconds)} idle.`);
  } catch (e) {
    if (note) say(note, e.message, "err"); else toast(e.message, "err");
  }
  await refresh();
}

function searchBox(placeholder, value, onInput, id) {
  const input = h("input", { type: "search", placeholder, value, id, "aria-label": placeholder, spellcheck: "false", autocomplete: "off" });
  input.addEventListener("input", () => onInput(input.value));
  return h("label", { class: "search" }, icon("search"), input);
}

function viewRequest(s, r) {
  if (!r) return viewAll(s);
  const max = s.limits.max_seconds;
  const client = r.kind === "connect" ? r.client_name || "Claude" : appName(r);
  const today = hist.filter((x) => new Date(x.started).getTime() >= startOfToday()).slice(0, 5);
  return {
    key: ["req", r.id, s.touch_id.available, today.map((x) => [x.id, x.active]), s.tool_servers, ui.idle],
    title: r.kind === "connect" ? "Connection request" : "Unlock request",
    tb: [h("span", { class: "meta" }, icon("clock"), h("span", {}, "Expires ", live("until", r.expires_at)))],
    pane: [
      requestCard(r, r.kind, s),
      r.kind === "unlock" ? sec("If you unlock", null, h("div", { class: "group icons" },
        row(tile("terminal"), label((s.tool_servers || []).length
          ? `Any chat in ${client} can run commands, read or write files, and use ${serversPhrase(s.tool_servers)} on ${W.computer} with your permissions.`
          : `Any chat in ${client} can run commands and read or write files on ${W.computer} with your permissions.`)),
        row(tile("timer"), label(`Locks automatically after ${duration(idleChoice(s, r.id))} idle, or ${duration(Math.max(max, idleChoice(s, r.id)))} at most.`)),
        row(tile("lock"), label(desktop && s.os !== "linux" ? `You can lock anytime, here or from the ${W.tray}.` : "You can lock anytime here.")))) : null,
      r.kind === "unlock" && today.length ? sec("Earlier today", null, h("div", { class: "group" }, today.map((x) =>
        row(label(windowTitle(x), `Unlocked with ${viaShort[x.approved_via] || "—"} · ${clock(x.started)}`), h("span", { class: "val faint" }, x.active ? "Unlocked" : "Locked"))))) : null,
    ],
  };
}

const sessAct = new Map(); // session id → { items, at }
async function loadSession(id) {
  try {
    const r = await api("audit?session=" + encodeURIComponent(id));
    sessAct.set(id, { items: r.items || [] });
  } catch { /* keep what we have */ }
  if (ui.sel === "sess:" + id) render();
}

function viewSession(s, id) {
  const now = (s.sessions || []).find((x) => x.id === id);
  const x = now ? { ...hist.find((y) => y.id === id), ...now, app: now.app ? now.app.name : undefined, active: true } : hist.find((y) => y.id === id);
  if (!x) return viewAll(s);
  const items = (sessAct.get(id) || { items: null }).items;
  const idle = x.idle_seconds || s.limits.idle_seconds, max = s.limits.max_seconds;
  const started = x.created_at || x.started;
  const ends = x.ends_at;
  const lock = x.active ? h("button", { class: "btn small", type: "button", onclick: (ev) => busy(ev.currentTarget, async () => {
    try { await api("sessions/" + encodeURIComponent(id) + "/revoke", {}); toast(`Locked for ${appName(x)}.`); } catch { /* already locked */ }
    await refresh();
  }) }, icon("lock"), "Lock now") : null;
  const counter = (ic, n, one, many) => h("div", { class: "counter" }, tile(ic), h("div", {}, h("b", {}, String(n)), h("span", {}, n === 1 ? one : many)));
  const lastUsed = x.last_used_at || x.last_used;
  const code = x.request_code || x.code;
  return {
    key: ["sess", id, x.active, x.ended, x.idle_expires_at, x.commands, x.reads, x.writes, x.tools, items && items.length, items && items[0] && items[0].seq, chatList.map((c) => [c.id, c.title])],
    title: [h("span", { class: "selectable" }, appName(x)), h("span", { class: "tag" + (x.active ? " ok" : "") }, x.active ? "Unlocked" : "Locked")],
    tb: [h("span", { class: "meta" }, x.active ? `Locks at ${clock(x.idle_expires_at)} if idle` : x.ended ? "Locked " + clock(x.ended) : ""), lock],
    paneClass: "flush",
    pane: [
      h("div", { class: "sess-top" },
        h("div", { class: "sess-head" },
          x.active ? liveRing(x.idle_expires_at, idle, { size: 40, stroke: 3, label: true }) : h("span", { class: "ended-mark" }, icon("doorClosed")),
          h("div", { class: "what" },
            h("b", {}, `Unlocked for ${appName(x)} with ${viaShort[x.approved_via] || x.approved_via || "—"} at ${clock(started)}`, code ? [" · ", h("code", {}, code)] : null),
            h("span", {}, x.active
              ? [`Any chat in ${appName(x)} has access. Locks after ${duration(idle)} idle, or ${duration(max)} at most${ends ? " (" + clock(ends) + ")" : ""}. Last active `, live("ago", lastUsed), "."]
              : `Ran from ${clock(started)} to ${clock(x.ended)}.`))),
        h("div", { class: "group counters" },
          counter("terminal", x.commands || 0, "command", "commands"),
          counter("fileText", x.reads || 0, "file read", "files read"),
          counter("filePen", x.writes || 0, "file written", "files written"),
          x.tools ? counter("plug", x.tools, "tool call", "tool calls") : null)),
      items === null ? h("div", { class: "log-empty" }, h("span", { class: "waiting center-row" }, spinner(), "Loading…"))
        : items.length ? h("div", { class: "log-tbl" }, table(items))
          : h("p", { class: "log-empty" }, x.active ? "Door is open. Commands, file access, and tool calls appear here live." : "Nothing happened while unlocked."),
    ],
  };
}

const chatAct = new Map(); // chat id → { items }
async function loadChat(id) {
  try {
    const r = await api("audit?chat=" + encodeURIComponent(id));
    chatAct.set(id, { items: r.items || [] });
  } catch { /* keep what we have */ }
  if (ui.sel === "chat:" + id) render();
}

// One chat: what it said it was doing, and everything it did, across the
// unlocks it spanned. The lock isn't the chat's: the button names the app.
function viewChat(s, id) {
  const c = chatList.find((x) => x.id === id);
  if (!c) return viewAll(s);
  const items = (chatAct.get(id) || { items: null }).items;
  const unlock = (s.sessions || []).find((x) => x.app && x.app.name === c.app);
  const lock = unlock ? h("button", { class: "btn small", type: "button", onclick: (ev) => busy(ev.currentTarget, async () => {
    try { await api("sessions/" + encodeURIComponent(unlock.id) + "/revoke", {}); toast(`Locked for ${c.app}.`); } catch { /* already locked */ }
    await refresh();
  }) }, icon("lock"), `Lock ${c.app}`) : null;
  const counter = (ic, n, one, many) => h("div", { class: "counter" }, tile(ic), h("div", {}, h("b", {}, String(n)), h("span", {}, n === 1 ? one : many)));
  const same = Math.abs(new Date(c.last_used) - new Date(c.started)) < 2000;
  return {
    key: ["chat", id, c.title, c.last_used, actions(c), !!unlock, unlock && unlock.idle_expires_at, items && items.length, items && items[0] && items[0].seq],
    title: [h("span", { class: "selectable" }, c.title || "Untitled chat")],
    tb: [h("span", { class: "meta" }, unlock ? h("span", {}, `${c.app} unlocked · `, live("short", unlock.idle_expires_at), " left") : `${c.app} is locked`), lock],
    paneClass: "flush",
    pane: [
      h("div", { class: "sess-top" },
        h("div", { class: "chat-head" }, h("span", { class: "chat-ic lg" }, icon("message")),
          h("span", {}, same ? [`${c.app} · Started `, live("ago", c.started)] : [`${c.app} · Started ${clock(c.started)} · Last active `, live("ago", c.last_used)])),
        h("div", { class: "group counters" },
          counter("terminal", c.commands || 0, "command", "commands"),
          counter("fileText", c.reads || 0, "file read", "files read"),
          counter("filePen", c.writes || 0, "file written", "files written"),
          c.tools ? counter("plug", c.tools, "tool call", "tool calls") : null)),
      items === null ? h("div", { class: "log-empty" }, h("span", { class: "waiting center-row" }, spinner(), "Loading…"))
        : items.length ? h("div", { class: "log-tbl" }, table(items, { withSession: false }))
          : h("p", { class: "log-empty" }, unlock ? `Waiting for ${c.app} to run something in this chat.` : "No activity in this chat."),
    ],
  };
}

// ---------- app: settings ----------

const notes = {}; // section → { text, tone }, kept across re-renders
function noteFor(id) {
  const el = h("p", { class: "note", role: "status" });
  const n = notes[id];
  if (n) say(el, n.text, n.tone);
  el._set = (text, tone = "") => { notes[id] = { text, tone }; say(el, text, tone); };
  return el;
}

function viewSettings(s) {
  const q = ui.settingsQuery.trim().toLowerCase();
  const sections = [settingsMCP(s), settingsMethods(s), s.folders && s.folders.supported ? settingsPermissions(s) : null, settingsAutolock(s), settingsNetwork(s), desktop ? settingsGeneral() : null, settingsUpdates(s), settingsErase()].filter(Boolean);
  let shown = sections;
  if (q) {
    shown = sections.map((el) => {
      const rows = [...el.querySelectorAll(".row, .modes label")];
      const head = el.querySelector(".sec-h").textContent.toLowerCase().includes(q);
      let any = head;
      if (!head) for (const r of rows) { const hit = r.textContent.toLowerCase().includes(q); r.hidden = !hit; any = any || hit; }
      return any ? el : null;
    }).filter(Boolean);
  }
  return {
    key: ["settings", q, s.connector, s.connections, s.passkeys, s.totp, s.touch_id, s.network, s.limits, (s.sessions || []).length, s.folders, ui.screenAsked, s.update,
      desktop, ui.keyShown, ui.advanced, ui.totp, ui.enroll && ui.enroll.where === "settings" && ui.enroll.link, ui.homeLink && ui.homeLink.link, notes],
    tbKey: "settings",
    title: "Settings",
    tb: [searchBox("Search settings", ui.settingsQuery, (v) => { ui.settingsQuery = v; render(); }, "settings-search")],
    paneClass: "settings",
    pane: [...(shown.length ? shown : [h("p", { class: "log-empty" }, `No settings match “${ui.settingsQuery.trim()}”.`)]),
      h("p", { class: "foot center mt-20 selectable" }, `Pintu ${s.version} · ${s.mode} mode · ${s.data_dir}`)],
  };
}

function settingsMCP(s) {
  const c = s.connector;
  const conns = s.connections || [];
  const note = noteFor("mcp");
  const modes = [
    ["oauth", "Sign in with Pintu", "Each app signs in once and you confirm it. Each connected app gets its own lock.", "Recommended"],
    ["key", "Static key header", "For MCP clients that use custom request headers instead of OAuth. Can't distinguish apps — shares one lock."],
    ["url", "URL only", "No sign-in step — the secret URL is the only credential. Keep it private. Can't distinguish apps — shares one lock."],
  ];
  const modeName = (modes.find((m) => m[0] === c.mode) || [, c.mode])[1];
  const advanced = ui.advanced ? h("div", { class: "row adv" }, h("div", { class: "label" },
    h("div", { class: "modes group-inner" }, modes.map(([m, t, d, tag]) => {
      const input = h("input", { type: "radio", name: "mode", value: m, checked: c.mode === m });
      input.onchange = async () => {
        try {
          await api("connector/mode", { mode: m });
          note._set({ oauth: "Switched to OAuth. Reconnect your MCP clients to sign in.", key: "Switched to static key header.", url: "Switched to URL-only mode. Keep the connector URL private." }[m], "ok");
        } catch (e) { note._set(e.message, "err"); }
        refresh();
      };
      return h("label", {}, input, h("span", {}, h("span", { class: "t" }, t, tag ? [" ", h("span", { class: "tag" }, tag)] : null), h("span", { class: "d" }, d)));
    })),
    c.mode === "key" ? h("div", { class: "mt-12" }, h("p", { class: "small muted" }, "Add an Authorization header with this value:"),
      h("div", { class: "keyline mt-8" }, h("div", { class: "urlbox" }, h("code", {}, ui.keyShown ? "Bearer " + ui.keyShown : "Bearer ••••••••••••••••••••"),
        ui.keyShown ? copyButton("Bearer " + ui.keyShown) : null),
      h("button", { class: "btn small", type: "button", onclick: async () => {
        if (ui.keyShown) { ui.keyShown = ""; return render(); }
        try { ui.keyShown = (await api("connector/key", {})).key; render(); } catch (e) { note._set(e.message, "err"); }
      } }, ui.keyShown ? "Hide" : "Show"))) : null,
    h("p", { class: "foot" }, "Whichever you choose, Pintu stays locked until you unlock it."),
    h("div", { class: "rotate mt-12" }, h("span", { class: "label" }, "Replace URL and key", h("span", { class: "sub" }, "Use this if your URL or key may have leaked. Pintu locks immediately, connected apps are signed out, and you'll need to re-add Pintu in your MCP clients.")),
      h("button", { class: "btn small danger", type: "button", onclick: async () => {
        if (!await ask({ title: "Replace URL and key?", body: "Pintu will lock immediately and you'll need to re-add Pintu in your connected MCP clients.", ok: "Replace", danger: true })) return;
        try { await api("connector/rotate", {}); ui.keyShown = ""; note._set("URL and key replaced. Update the connector URL in your MCP clients.", "ok"); } catch (e) { note._set(e.message, "err"); }
        refresh();
      } }, "Replace URL and key…")))) : null;
  return h("section", { class: "sec" }, h("div", { class: "sec-h" }, h("span", {}, "MCP clients")),
    h("div", { class: "group icons" },
      h("div", { class: "row top" }, tile("link"), h("span", { class: "label" }, "Connector URL",
        c.url ? urlbox(c.url) : h("span", { class: "sub" }, "Shown once Pintu is online."),
        h("span", { class: "sub mt-4" }, "Add this URL as a remote MCP server in Claude, Gemini, or another MCP client. In Claude: Customize → Connectors → Add custom connector, named Pintu."))),
      conns.length ? conns.map((g) => row(tile("message"), label(g.client,
        `Connected with ${viaShort[g.approved_via] || g.approved_via} ${ago(g.created_at)} · last used ${ago(g.last_used_at)} · expires ${until(g.expires_at)} if unused`),
      h("button", { class: "btn small danger", type: "button", onclick: async () => {
        if (!await ask({ title: `Disconnect ${g.client}?`, body: `${g.client} will need to sign in again before asking to unlock ${W.computer}.`, ok: "Disconnect", danger: true })) return;
        try { await api("connections/" + encodeURIComponent(g.id) + "/revoke", {}); } catch (e) { note._set(e.message, "err"); }
        refresh();
      } }, "Disconnect")))
        : row(tile("message"), label("Connected apps", c.mode === "oauth" ? "Nothing connected yet." : c.last_seen ? "Last connected " + ago(c.last_seen) + "." : "Nothing has connected yet.")),
      h("button", { class: "row rowbtn", type: "button", "aria-expanded": ui.advanced ? "true" : "false", onclick: () => { ui.advanced = !ui.advanced; render(); } },
        tile("sliders"), label("Advanced sign-in options"), h("span", { class: "val faint" }, modeName), icon(ui.advanced ? "chevronDown" : "chevronRight")),
      advanced),
    note);
}

function settingsMethods(s) {
  const tid = s.touch_id, ks = s.passkeys || [], t = s.totp;
  const note = noteFor("methods");
  const isPhone = (d) => /iphone|ipad|android|pixel|galaxy|phone/i.test(d || "");
  const on = (yes, a, b) => yes ? h("span", { class: "on-txt" }, h("span", { class: "dot ok" }), a) : h("span", { class: "off-txt" }, b);
  const addMac = h("button", { class: "btn small", type: "button" }, icon("plus"), "Add on " + W.computer);
  const addPhone = h("button", { class: "btn small", type: "button" }, icon("qr"), "Connect a phone");
  addMac.onclick = () => busy(addMac, () => startEnroll("mac", "settings", note));
  addPhone.onclick = () => busy(addPhone, () => { ui.homeLink = null; return startEnroll("phone", "settings", note); });
  const e = ui.enroll && ui.enroll.where === "settings" ? ui.enroll : null;
  // Pintu on a phone that has a passkey already (synced, say): the page
  // for its Home Screen. A short-lived link that asks for the passkey.
  const hl = ui.homeLink;
  const homeBtn = h("button", { class: "btn small", type: "button" }, icon("qr"), "Show QR code");
  homeBtn.onclick = () => busy(homeBtn, async () => {
    try { ui.homeLink = await api("phone/home-link", {}); ui.enroll = null; render(); } catch (err) { note._set(err.message, "err"); }
  });
  const homeRow = ks.length ? row(tile("phone"), label("Pintu on your phone", "Add Pintu to your phone's Home Screen, and unlock from there with your passkey anytime, without waiting for a link."),
    hl ? null : homeBtn) : null;
  const homePanel = hl ? h("div", { class: "row inset" }, h("div", { class: "qr" },
    h("div", { class: "qrtile" }, h("img", { src: hl.qr, alt: "QR code that opens Pintu on your phone", width: 120, height: 120 })),
    h("div", { class: "how" }, h("p", {}, "Scan with your phone's camera and confirm with your passkey. The page shows how to add it to your Home Screen."),
      h("p", { class: "faint small mt-4" }, "No passkey on that phone? Use ", h("b", {}, "Connect a phone"), " instead. This code expires ", live("until", hl.expires_at), "."),
      h("div", { class: "actions" }, copyButton(hl.link, "Copy link"), h("button", { class: "btn quiet small", type: "button", onclick: () => { ui.homeLink = null; render(); } }, "Done"))))) : null;
  const enrollPanel = e && e.how === "phone" ? h("div", { class: "row inset" }, h("div", { class: "qr" },
    h("div", { class: "qrtile" }, h("img", { src: e.qr, alt: "QR code that adds your phone", width: 120, height: 120 })),
    h("div", { class: "how" }, h("p", {}, "Scan with your phone's camera, then tap ", h("b", {}, "Create passkey"), "."),
      h("p", { class: "faint small mt-4" }, "Works once. Expires ", live("until", e.expires_at), "."),
      h("div", { class: "actions" }, copyButton(e.link, "Copy link"), h("button", { class: "btn quiet small", type: "button", onclick: () => { ui.enroll = null; render(); } }, "Done"))))) : null;

  let totpPanel = null;
  if (ui.totp) {
    const input = h("input", { inputmode: "numeric", autocomplete: "one-time-code", maxlength: 7, placeholder: "123456", "aria-label": "6-digit code" });
    const confirmBtn = h("button", { class: "btn primary", type: "submit" }, "Confirm");
    const form = h("form", { class: "inline-form" }, input, confirmBtn, h("button", { class: "btn quiet", type: "button", onclick: () => { ui.totp = null; render(); } }, "Cancel"));
    form.onsubmit = (ev) => {
      ev.preventDefault();
      busy(confirmBtn, async () => {
        try { await api("totp/confirm", { code: input.value }); ui.totp = null; note._set("Authenticator app is active. You can now give Claude a 6-digit code to unlock Pintu.", "ok"); refresh(); } catch (err) { note._set(err.message, "err"); }
      });
    };
    totpPanel = h("div", { class: "row inset" }, h("div", { class: "qr" },
      h("div", { class: "qrtile" }, h("img", { src: ui.totp.qr, alt: "QR code for your authenticator app", width: 120, height: 120 })),
      h("div", { class: "how" },
        h("p", { class: "small" }, "Scan with 1Password, Apple Passwords, or any authenticator app — or enter this key:"),
        h("div", { class: "urlbox mt-8" }, h("code", { class: "words" }, ui.totp.secret), copyButton(ui.totp.secret.replace(/\s/g, ""), "Copy key")),
        h("p", { class: "small mt-12" }, "Then enter the code it shows:"), form)));
    setTimeout(() => { if (document.activeElement === document.body) input.focus(); }, 0);
  }
  const totpBtn = h("button", { class: "btn small", type: "button" }, t.enrolled ? "Replace" : "Set up");
  totpBtn.onclick = () => busy(totpBtn, async () => { try { ui.totp = await api("totp/begin", {}); render(); } catch (err) { note._set(err.message, "err"); } });
  const totpRemove = t.enrolled ? h("button", { class: "btn small danger", type: "button", onclick: async () => {
    if (!await ask({ title: "Remove the authenticator app?", body: "Its codes will stop working right away.", ok: "Remove", danger: true })) return;
    try { await api("totp/remove", {}); note._set("Authenticator app removed.", "ok"); } catch (err) { note._set(err.message, "err"); }
    refresh();
  } }, "Remove") : null;

  return h("section", { class: "sec" }, h("div", { class: "sec-h" }, h("span", {}, "Ways to unlock"), h("span", { class: "aside" }, "Whichever you use first unlocks Pintu.")),
    h("div", { class: "group icons" },
      row(tile(W.localIcon), label(`${W.Local} on ${W.computer}`,
        tid.can_set_up ? localWhat
          : !tid.available ? tid.detail ? tid.detail[0].toUpperCase() + tid.detail.slice(1) + "." : "Not available on this computer."
            : s.os === "darwin" ? `Approve from the Pintu icon in the ${W.tray} or this window. Nothing to set up.` : "Approve in this window. Your desktop asks for it, or for a fingerprint if you use one."),
      tid.can_set_up ? localButton(note, "btn small") : on(tid.available, "Active", "Unavailable")),
      ks.map((k) => row(tile(isPhone(k.device) ? "phone" : "laptop"), label(k.device || "Passkey", `Passkey · added ${ago(k.created_at)} · last used ${ago(k.last_used_at)}`),
        h("button", { class: "btn small", type: "button", onclick: async () => {
          if (!await ask({ title: `Remove “${k.device || "this passkey"}”?`, body: "That device won't be able to unlock Pintu anymore.", ok: "Remove", danger: true })) return;
          try { await api("passkeys/" + encodeURIComponent(k.id) + "/delete", {}); note._set("Passkey removed.", "ok"); } catch (err) { note._set(err.message, "err"); }
          refresh();
        } }, "Remove"))),
      ks.length ? null : row(tile("key"), label("Passkeys", "No passkeys added yet. Approve from the link Claude shows in the chat, on your phone or in a browser.")),
      h("div", { class: "row btnrow" }, addMac, addPhone),
      homeRow, homePanel,
      e && e.how === "mac" ? h("div", { class: "row inset" }, h("div", { class: "waiting" }, spinner(), "Finish creating your passkey in the browser tab that just opened."),
        h("button", { class: "btn quiet small", type: "button", onclick: () => { ui.enroll = null; render(); } }, "Done")) : null,
      enrollPanel,
      row(tile("clock"), label("Authenticator app", `Give Claude a 6-digit code to unlock immediately (“unlock ${W.my}, 603501”). Handy in voice chats.`),
        ui.totp ? null : on(t.enrolled, "Active", "Not set up"), ui.totp ? null : h("span", { class: "side" }, totpBtn, totpRemove)),
      totpPanel),
    s.approval_page === "tailnet" ? h("p", { class: "foot" }, "Approval pages are limited to your Tailscale network. Your phone needs Tailscale connected to approve.") : null,
    note);
}

function settingsAutolock(s) {
  const act = s.sessions || [];
  const apps = new Set(act.map((x) => x.app && x.app.name));
  return h("section", { class: "sec" }, h("div", { class: "sec-h" }, h("span", {}, "Auto-lock")),
    h("div", { class: "group icons" },
      row(tile("timer"), label("Lock after idle", `Two choices shown when unlocking — always defaults to the first. Every tool call resets the timer. Maximum ${duration(s.limits.max_seconds)}.`),
        idlePresetInputs(s)),
      row(tile("lock"), label("Lock Pintu", !act.length ? "Locked." : apps.size === 1 ? `Unlocked for ${[...apps][0] || "Claude"} right now.` : `Unlocked for ${apps.size} apps right now.`),
        h("button", { class: "btn small", type: "button", disabled: !act.length, onclick: lockAll }, "Lock all"))));
}

// The two "lock after idle" choices, in minutes; saved when either changes.
function idlePresetInputs(s) {
  const max = s.limits.max_idle_minutes || 999;
  const [a, b] = (s.limits.presets || [300, 900]).map((x) => Math.round(x / 60));
  const field = (lbl, v) => h("label", { class: "numf" }, h("span", { class: "lbl" }, lbl),
    h("input", { type: "number", inputmode: "numeric", min: 1, max, step: 1, value: v, "aria-label": `${lbl} lock-after-idle choice, in minutes` }),
    h("span", { class: "unit" }, "min"));
  const first = field("Default", a), second = field("Second", b);
  const inputs = [first, second].map((f) => f.querySelector("input"));
  const save = async () => {
    const mins = inputs.map((i) => Number(i.value));
    if (mins.some((m) => !Number.isInteger(m) || m < 1 || m > max)) { toast(`Enter a number between 1 and ${max} minutes.`, "err"); return; }
    if (mins[0] === a && mins[1] === b) return;
    try { await api("settings/idle", { minutes: mins }); toast("Auto-lock presets saved."); } catch (e) { toast(e.message, "err"); }
    await refresh();
  };
  for (const i of inputs) {
    i.onchange = save;
    i.onkeydown = (e) => { if (e.key === "Enter") i.blur(); };
  }
  return h("div", { class: "idle-presets" }, first, second);
}

async function lockAll() {
  if (!await ask({ title: "Lock all?", body: "Lock Pintu for all apps now? Connected apps will lose access right away.", ok: "Lock all" })) return;
  try { await api("sessions/revoke-all", {}); toast("Locked."); } finally { refresh(); }
}

function settingsNetwork(s) {
  const n = s.network;
  const statusText = n.phase === "ready" ? (n.local ? "Local mode" : "Online") : status(s).text;
  const proxy = n.route === "proxy" || n.route === "cloudflare";
  const check = h("button", { class: "btn small", type: "button" }, "Check connection");
  check.onclick = () => busy(check, async () => {
    try {
      const r = await api("network/check", {});
      if (r.code === "ok") toast("Reachable.");
      else toast(probeMessage(r, (n.origin || "").replace(/^https:\/\//, ""), "http://" + n.listen), "err");
    } catch (e) { toast(e.message, "err"); }
    await refresh();
  }, "Checking…");
  return h("section", { class: "sec" }, h("div", { class: "sec-h" }, h("span", {}, "Network")),
    h("div", { class: "group" },
      n.local ? null : row(label("Route"), h("span", { class: "val" }, routeName(n.route || "funnel")),
        h("button", { class: "btn small", type: "button", onclick: () => openChooser(s) }, "Change…")),
      row(label("Status"), h("span", { class: "val" }, h("span", { class: "dot " + status(s).tone }), " ", statusText),
        proxy && n.origin ? check : null),
      n.origin ? row(label("Address"), h("code", { class: "val selectable" }, n.origin)) : null,
      proxy ? row(label("Local address"), h("code", { class: "val selectable" }, n.listen),
        n.route === "proxy" ? h("button", { class: "btn small", type: "button", onclick: () => { ui.portEdit = true; select("network"); } }, "Change port…") : null) : null,
      n.route === "cloudflare" ? row(label("Tunnel", n.phase === "ready" ? "Running" : "Needs attention"),
        h("button", { class: "btn small" + (n.phase === "ready" ? "" : " primary"), type: "button", onclick: () => select("network") }, "Open")) : null,
      n.route === "proxy" && (n.phase !== "ready") ? row(label("Set up", "Finish pointing your tunnel at Pintu and verify the address."),
        h("button", { class: "btn small primary", type: "button", onclick: () => select("network") }, "Open")) : null,
      n.machine && !proxy ? row(label("Machine name"), h("code", { class: "val selectable" }, n.machine)) : null,
      n.account && !proxy ? row(label("Tailscale account"), h("span", { class: "val selectable" }, n.account)) : null),
    n.cloudflare ? h("p", { class: "foot" }, "Cloudflare 90 s limit active (commands cap at 90 seconds).") : null,
    n.local || proxy ? null : h("p", { class: "foot" }, "HTTPS addresses appear in public certificate logs, so Pintu uses a generic machine name by default."));
}

// The route chooser as a sheet (from Settings).
function openChooser(s) {
  const cur = s.network.route || "funnel";
  const cancel = h("button", { class: "btn quiet", type: "button" }, "Cancel");
  const { close } = sheet("Choose how Pintu goes online", [
    h("p", { class: "muted" }, `Claude needs a stable public HTTPS address to reach ${W.computer}.`),
    h("div", { class: "group icons routes" }, ROUTES.map((r) => h("button", { class: "row rowbtn route-opt" + (r.route === cur ? " on" : ""), type: "button",
      onclick: () => { close(); chooseRoute(state, r.mode); } },
    tile(r.ic), h("span", { class: "label" }, h("span", { class: "rt" }, r.title, r.tag ? h("span", { class: "tag ok" }, r.tag) : null), h("span", { class: "sub" }, r.desc())),
    r.route === cur ? h("span", { class: "val faint" }, "In use") : icon("chevronRight")))),
  ], [h("span", { class: "grow" }), cancel], { wide: true });
  cancel.onclick = close;
}

function settingsGeneral() {
  return h("section", { class: "sec" }, h("div", { class: "sec-h" }, h("span", {}, "General")),
    h("div", { class: "group icons" }, autostartRow(), desktop.os === "darwin" ? pulseRow() : null, screenshotsRow(state)));
}

// "Pulse while unlocked": the amber pill in the menu bar. On by default.
function pulseRow() {
  const input = h("input", { type: "checkbox", role: "switch", checked: !!desktop.pulse, id: "pulse", "aria-label": "Pulse menu bar icon while unlocked" });
  input.onchange = async () => {
    try { await api("desktop/pulse", { on: input.checked }); } catch (e) { toast(e.message, "err"); input.checked = !input.checked; }
    refresh();
  };
  return h("label", { class: "row", for: "pulse" }, tile("doorOpen"),
    label("Pulse menu bar icon while unlocked", "Gently pulse the amber indicator while unlocked so it's hard to miss."),
    h("span", { class: "switch" }, input, h("span", { class: "knob", "aria-hidden": "true" })));
}

// ---------- updates ----------

// What's worth a line in the sidebar about updates, or "".
function updateNews(s) {
  const u = s.update;
  if (!u) return "";
  if (u.phase === "downloading") return `Downloading ${u.version}… ${u.percent}%`;
  if (u.phase === "installing") return "Restarting Pintu…";
  if (u.last && !u.last.ok) return `Pintu ${u.last.version} wasn't installed`;
  if (u.last && u.last.permissions) return "Allow macOS permissions again";
  return u.version ? `Pintu ${u.version} is available` : "";
}

function updateNavi(s) {
  const news = updateNews(s);
  if (!news) return null;
  const perms = s.update.last && s.update.last.ok && s.update.last.permissions;
  return h("button", { class: "navi update-row", type: "button", onclick: () => {
    select("settings");
    const el = $(perms ? "sec-permissions" : "sec-updates");
    if (el) el.scrollIntoView({ block: "center" });
    if (perms) api("update/seen", {}).then(refresh, () => {});
  } }, icon(perms ? "shield" : "download"), h("span", { class: "t" }, news));
}

async function installUpdate(s) {
  const u = s.update, n = (s.sessions || []).length;
  if (!await ask({ title: `Update to Pintu ${u.version}?`, body: `Pintu downloads it, checks where it came from, and restarts.${n ? " Anything Claude is running right now will stop." : ""}`, ok: "Update" })) return;
  try { await api("update/install", {}); } catch (e) { toast(e.message, "err"); }
  refresh();
}

function settingsUpdates(s) {
  const u = s.update;
  if (!u) return null;
  const busyNow = u.phase === "downloading" || u.phase === "installing";
  const link = (label, href) => ext(href, label, "btn small");
  let sub, act = [];
  if (!u.supported) {
    sub = "This copy doesn't look for updates.";
    act = [link("Get the latest", u.download_url)];
  } else if (busyNow) {
    sub = u.phase === "installing" ? "Checked. Restarting Pintu…" : `Downloading ${u.version}… ${u.percent}%`;
    act = [spinner()];
  } else if (u.version) {
    sub = u.manual ? `Pintu ${u.version} is available. ${u.manual}` : `Pintu ${u.version} is available.`;
    const go = h("button", { class: "btn small primary", type: "button", onclick: () => installUpdate(s) }, "Update…");
    act = [link("What's new", u.notes_url), u.manual ? link("Download", u.download_url) : go];
  } else {
    sub = u.phase === "checking" ? "Checking for updates…" : u.checked_at ? ["Up to date · checked ", live("ago", u.checked_at)] : "Not checked yet.";
    const check = h("button", { class: "btn small", type: "button", disabled: u.phase === "checking" }, "Check now");
    check.onclick = () => busy(check, async () => { try { await api("update/check", {}); } catch (e) { toast(e.message, "err"); } await refresh(); }, "Checking…");
    act = [check];
  }
  const input = h("input", { type: "checkbox", role: "switch", checked: u.auto, id: "auto-update", "aria-label": "Check for updates automatically" });
  input.onchange = async () => {
    try { await api("update/auto", { on: input.checked }); } catch (e) { toast(e.message, "err"); input.checked = !input.checked; }
    refresh();
  };
  const failed = u.last && !u.last.ok;
  return h("section", { class: "sec", id: "sec-updates" }, h("div", { class: "sec-h" }, h("span", {}, "Updates")),
    h("div", { class: "group icons" },
      row(tile("download"), label("Pintu " + s.version.replace(/^v/, ""), sub), h("span", { class: "perm-act" }, act)),
      failed ? row(tile("alert", "danger"), label(`Pintu ${u.last.version} wasn't installed`, `Pintu went back to the version you had. Try again, or download the new one.`),
        h("span", { class: "perm-act" }, h("button", { class: "btn small", type: "button", onclick: () => api("update/seen", {}).then(refresh, () => {}) }, "Dismiss"))) : null,
      u.supported ? h("label", { class: "row", for: "auto-update" }, tile("rotate"),
        label("Check for updates automatically", "Asks GitHub once a day. Nothing is installed until you say so."),
        h("span", { class: "switch" }, input, h("span", { class: "knob", "aria-hidden": "true" }))) : null),
    u.error ? h("p", { class: "note err" }, u.error) : null);
}

// Back from an update that went well: say so once.
function welcomeBack(s) {
  const l = s.update && s.update.last;
  if (!l || !l.ok || l.permissions || ui.welcomed) return;
  ui.welcomed = true;
  toast(`Updated to Pintu ${l.version}.`);
  api("update/seen", {}).catch(() => {});
}

function settingsErase() {
  const note = noteFor("erase");
  const btn = h("button", { class: "btn small danger", type: "button" }, "Erase Pintu…");
  btn.onclick = async () => {
    if (!await ask({ title: "Erase Pintu and start over?", body: `This signs ${W.computer} out of Tailscale, deletes Pintu's data and ${W.keychain}, locks all access, and restarts setup.`, ok: "Erase everything", danger: true })) return;
    busy(btn, async () => {
      try { await api("reset", {}); clearInterval(timer); mode = "erased"; render(); } catch (e) { note._set(e.message, "err"); }
    }, "Erasing…");
  };
  return h("section", { class: "sec" }, h("div", { class: "sec-h" }, h("span", {}, "Erase Pintu")),
    h("div", { class: "group icons" }, row(tile("trash", "danger"), label("Erase Pintu", `Sign ${W.computer} out of Tailscale, delete Pintu's data and ${W.keychain}, and go through setup again.`), btn)), note);
}

function renderErased() {
  const s = state;
  $("side").replaceChildren(h("div", { class: "side-top" }), h("div", { class: "brand" }, mark(), h("b", {}, "Pintu")),
    h("div", { class: "side-foot" }, h("span", { class: "dot accent pulse" }), h("div", { class: "who" }, h("b", {}, "Restarting"))));
  show({
    key: "erased", title: "", paneClass: "center-pane",
    pane: [h("div", { class: "erased" },
      h("div", { class: "seal" }, icon("check")),
      h("h2", { class: "mt-16" }, "Pintu was erased"),
      h("p", { class: "muted mt-8" }, desktop ? "Pintu is restarting and will open setup in a moment." : "Pintu is restarting now, and a new setup page will open in a moment. You can close this tab."),
      h("p", { class: "foot mt-16" }, "To finish cleaning up in Tailscale, remove the old machine and (if nothing else uses Funnel) the funnel lines in your policy."),
      h("div", { class: "actions center-row" }, ext(s.fix.machines_url, "Tailscale machines", "btn small"), ext(s.fix.policy_url, "Access controls", "btn small")))],
  });
}

// ---------- app: tools (the owner's MCP servers) ----------

const tl = { data: null, found: null, open: new Set(), logs: {}, dismissed: "" };
try { tl.dismissed = localStorage.getItem("pintu_discover_dismissed") || ""; } catch { /* ignore */ }

async function loadTools() {
  try { tl.data = await api("tools"); } catch { /* keep the last */ }
}
async function loadDiscover() {
  try { tl.found = (await api("tools/discover")).found || []; } catch { tl.found = []; }
  render();
}
const importable = () => (tl.found || []).filter((f) => !f.already && !f.unsupported);
const discoverSig = () => importable().map((f) => f.source + "/" + f.key).sort().join("|");
const attention = (v) => v.enabled && (v.status === "error" || v.status === "offline");

// "Discord", "Discord and Paseo", "Discord, Paseo and Notes", "Discord, Paseo and 2 more"
function serversPhrase(names) {
  if (names.length <= 1) return names[0] || "";
  if (names.length === 2) return names.join(" and ");
  if (names.length === 3) return `${names[0]}, ${names[1]} and ${names[2]}`;
  return `${names[0]}, ${names[1]} and ${names.length - 2} more`;
}

function toolsBadge() {
  const sv = tl.data ? tl.data.servers : [];
  return [sv.length, sv.some(attention)];
}

function toolsNavi() {
  const sv = tl.data ? tl.data.servers : [];
  const warn = sv.some(attention);
  return h("button", { class: "navi" + (ui.sel === "tools" ? " on" : ""), type: "button", onclick: () => select("tools") },
    icon("plug"), h("span", { class: "t" }, "Tools"),
    warn ? h("span", { class: "dot err", title: "A server needs attention" }) : sv.length ? h("span", { class: "kbd" }, String(sv.length)) : null);
}

const shellQuote = (w) => /^[A-Za-z0-9_@%+=:,./~-]+$/.test(w) ? w : "'" + w.replace(/'/g, "'\\''") + "'";
const commandLine = (v) => [v.command, ...(v.args || [])].filter((x) => x != null && x !== "").map(shellQuote).join(" ");
const hostOf = (u) => { try { return new URL(u).host; } catch { return u; } };

function statusText(v) {
  switch (v.status) {
    case "ready": {
      const on = v.tools.filter((t) => t.enabled).length;
      return on === v.tools.length ? plural(on, "tool", "tools") : `${on} of ${v.tools.length} tools`;
    }
    case "starting": return "Starting…";
    case "offline": return "Offline";
    case "error": return "Stopped";
    case "empty": return "No tools found";
    default: return "Off";
  }
}
const statusTone = { ready: "ok", starting: "accent", offline: "accent", error: "err", empty: "accent", off: "" };

function viewTools(s) {
  const d = tl.data;
  const servers = d ? d.servers : [];
  const imp = importable();
  const showDiscover = imp.length > 0 && discoverSig() !== tl.dismissed;
  const sources = [...new Set(imp.map((f) => f.source))];
  const addBtn = (cls = "btn primary small") => h("button", { class: cls, type: "button", onclick: () => openServerForm(null) }, icon("plus"), "Add server");
  const importBtn = (cls = "btn small") => h("button", { class: cls, type: "button", onclick: () => openImport() }, icon("download"), "Import…");
  return {
    key: ["tools", d, tl.found && discoverSig(), tl.dismissed, [...tl.open], tl.logs],
    tbKey: "tools",
    title: "Tools",
    tb: [importBtn(), addBtn()],
    pane: [
      h("p", { class: "lead-line" }, "Everything Claude can use while Pintu is unlocked."),
      d && d.stale ? h("div", { class: "callout warn mb-16" }, icon("info"), h("span", {},
        h("b", {}, "Claude hasn't picked up your latest tool changes yet. "),
        "Start a new chat in Claude — or if the new tools don't appear, toggle Pintu off and on in Customize → Connectors.")) : null,
      showDiscover ? h("div", { class: "group icons discover" }, row(tile("download"),
        label(`Found ${plural(imp.length, "MCP server", "MCP servers")} on ${W.computer}`, "From " + serversPhrase(sources)),
        h("span", { class: "side" },
          h("button", { class: "btn quiet small", type: "button", onclick: () => { tl.dismissed = discoverSig(); remember("pintu_discover_dismissed", tl.dismissed); render(); } }, "Dismiss"),
          h("button", { class: "btn primary small", type: "button", onclick: () => openImport() }, "Review & import…")))) : null,
      sec("Built-in", null, h("div", { class: "group icons" }, row(tile("laptop"),
        label(W.Computer, "Run shell commands, read files, and write files with your permissions."),
        h("span", { class: "val faint" }, "Always on · 3 tools")))),
      sec("MCP servers", servers.length ? plural(servers.length, "server", "servers") : null,
        !d ? h("div", { class: "group" }, row(h("span", { class: "waiting" }, spinner(), "Loading…")))
          : servers.length ? h("div", { class: "group servers" }, servers.map(serverRow))
            : h("div", { class: "group empty-servers" },
              h("div", { class: "empty-in" }, tile("plug"), h("b", {}, "No MCP servers added yet"),
                h("p", {}, "Connect your local MCP servers (like Discord, Paseo, or Obsidian) so Claude can use their tools by name behind the same Pintu approval.")))),
    ],
  };
}

function serverRow(v) {
  const open = tl.open.has(v.id);
  const toggle = () => { if (open) tl.open.delete(v.id); else tl.open.add(v.id); render(); };
  const sw = h("input", { type: "checkbox", role: "switch", checked: v.enabled, "aria-label": `Use ${v.name}` });
  sw.onchange = async () => {
    try { await api(`tools/servers/${encodeURIComponent(v.id)}/enable`, { on: sw.checked }); } catch (e) { toast(e.message, "err"); }
    await loadTools(); render();
  };
  const where = v.transport === "http" ? hostOf(v.url) : commandLine(v);
  return [
    h("div", { class: "row srv" + (open ? " open" : "") },
      h("span", { class: "dot " + (statusTone[v.status] || "") + (v.status === "starting" ? " pulse" : "") }),
      h("button", { class: "srv-main", type: "button", onclick: toggle, "aria-expanded": open ? "true" : "false" },
        h("span", { class: "t" }, v.name),
        h("span", { class: "s" }, statusText(v), " · ", h("code", {}, where))),
      h("label", { class: "switch" }, sw, h("span", { class: "knob", "aria-hidden": "true" })),
      h("button", { class: "btn quiet small chev", type: "button", onclick: toggle, "aria-label": open ? "Hide details" : "Show details" }, icon(open ? "chevronDown" : "chevronRight"))),
    open ? serverBody(v) : null,
  ];
}

function serverWarning(v) {
  switch (v.status) {
    case "empty": return "Connected, but this server reported no tools. It may need a sign-in or an API key in its environment variables.";
    case "offline": return v.detail || `Can't reach ${v.url}. Make sure the server is running, then click Retry.`;
    case "error": return /[.!?]$/.test(v.detail || "") ? v.detail : `This server stopped unexpectedly (${v.detail || "no details"}).`;
  }
  return "";
}

function serverBody(v) {
  const id = encodeURIComponent(v.id);
  const warn = v.enabled ? serverWarning(v) : "";
  const retry = v.status === "error" || v.status === "offline";
  const act = (ic, text, f, cls = "btn small") => h("button", { class: cls, type: "button", onclick: (ev) => busy(ev.currentTarget, f) }, icon(ic), text);
  const log = tl.logs[v.id];
  const many = v.tools.length >= 15;
  const list = h("div", { class: "tool-list" }, v.tools.map((t) => toolRow(v, t)));
  return h("div", { class: "row inset srv-body" },
    warn ? h("div", { class: "callout " + (v.status === "error" ? "err" : "warn") }, icon("alert"), h("span", {}, warn)) : null,
    h("div", { class: "srv-actions" },
      act("pencil", "Edit", async () => openServerForm(v)),
      v.enabled ? act("rotate", retry ? "Retry" : "Restart", async () => { await api(`tools/servers/${id}/restart`, {}); await loadTools(); render(); }) : null,
      act("scroll", log ? "Hide log" : "View log", async () => {
        if (log) delete tl.logs[v.id]; else tl.logs[v.id] = (await api(`tools/servers/${id}/log`)).lines;
        render();
      }),
      h("span", { class: "grow" }),
      act("trash", "Remove", async () => {
        if (!await ask({ title: `Remove ${v.name}?`, body: `Claude will stop seeing ${v.name}'s tools, and its saved settings and secrets will be deleted.`, ok: "Remove", danger: true })) return;
        try { await api(`tools/servers/${id}/remove`, {}); toast(`${v.name} removed.`); } catch (e) { toast(e.message, "err"); }
        tl.open.delete(v.id); await loadTools(); render();
      }, "btn small danger")),
    log ? h("pre", { class: "log-box selectable" }, log.length ? log.join("\n") : "No log output yet.") : null,
    v.tools.length ? [
      h("div", { class: "tool-head" },
        h("span", {}, plural(v.tools.length, "tool", "tools")),
        many ? h("input", { class: "tool-filter", type: "search", placeholder: "Filter tools", "aria-label": "Filter tools", oninput: (ev) => {
          const q = ev.target.value.trim().toLowerCase();
          for (const el of list.children) el.hidden = q && !el.textContent.toLowerCase().includes(q);
        } }) : null,
        h("button", { class: "link small", type: "button", onclick: () => setTools(v, "", true) }, "Enable all"),
        h("button", { class: "link small", type: "button", onclick: () => setTools(v, "", false) }, "Disable all")),
      list] : null);
}

async function setTools(v, tool, on) {
  try { await api(`tools/servers/${encodeURIComponent(v.id)}/tool`, { tool, on }); } catch (e) { toast(e.message, "err"); }
  await loadTools(); render();
}

function toolRow(v, t) {
  const sw = h("input", { type: "checkbox", role: "switch", checked: t.enabled, "aria-label": `Let Claude use ${t.title}` });
  sw.onchange = () => setTools(v, t.name, sw.checked);
  return h("div", { class: "tool" + (t.enabled ? "" : " off") },
    h("span", { class: "tl" },
      h("span", { class: "tt" }, h("b", {}, t.title), h("code", {}, t.exposed || t.name),
        t.read_only ? h("span", { class: "tag" }, "Read-only") : t.destructive ? h("span", { class: "tag warn" }, "Modifies data") : null),
      t.description ? h("span", { class: "td" }, t.description) : null,
      t.exposed ? h("span", { class: "td note-clash" }, `Exposed as ${t.exposed} to avoid a name clash with ${t.clash_with}.`) : null),
    h("label", { class: "switch sm" }, sw, h("span", { class: "knob", "aria-hidden": "true" })));
}

// A sheet: a dialog over the window, with a title, a body and actions.
function sheet(title, body, actions, { wide = false } = {}) {
  const dlg = h("dialog", { class: "sheet" + (wide ? " wide" : ""), "aria-label": title },
    h("header", {}, h("h2", {}, title)), h("div", { class: "sheet-body" }, body), h("footer", {}, actions));
  dlg.addEventListener("cancel", (e) => { e.preventDefault(); close(); });
  function close() { dlg.close(); dlg.remove(); }
  document.body.append(dlg);
  dlg.showModal();
  return { dlg, close };
}

function kvRows(kind, entries, revealed) {
  const box = h("div", { class: "kv" });
  const add = (k = "", v = "", saved = false) => {
    const key = h("input", { class: "k", value: k, placeholder: kind === "env" ? "NAME" : "Header", spellcheck: "false", autocomplete: "off", "aria-label": "Name" });
    const val = h("input", { class: "v", value: v, placeholder: saved ? "Saved — leave empty to keep" : "Value", spellcheck: "false", autocomplete: "off", type: saved ? "password" : "text", "aria-label": "Value" });
    val.dataset.saved = saved ? "1" : "";
    const rm = h("button", { class: "btn quiet small", type: "button", "aria-label": "Remove", onclick: () => line.remove() }, icon("x"));
    const line = h("div", { class: "kv-row" }, key, val, rm);
    box.append(line);
  };
  for (const [k, v] of entries) add(k, v, v === null);
  return { box, add, read: () => {
    const out = {};
    for (const line of box.children) {
      const [k, v] = line.querySelectorAll("input");
      if (!k.value.trim()) continue;
      out[k.value.trim()] = v.dataset.saved && !v.value ? null : v.value;
    }
    return out;
  }, fill: (vals) => {
    for (const line of box.children) {
      const [k, v] = line.querySelectorAll("input");
      if (k.value in vals) { v.value = vals[k.value]; v.type = "text"; v.dataset.saved = ""; }
    }
  } };
}

function openServerForm(v) {
  const editing = !!v;
  let transport = v ? v.transport : "stdio";
  const paste = h("textarea", { class: "paste", rows: 2, spellcheck: "false", placeholder: "Paste a JSON snippet, a shell command (e.g. npx -y …), or a local URL" });
  const pasteNote = h("p", { class: "note" });
  const name = h("input", { value: v ? v.name : "", placeholder: "e.g. Discord, Paseo", spellcheck: "false" });
  const cmd = h("input", { class: "mono-in", value: v && v.transport === "stdio" ? commandLine(v) : "", placeholder: "e.g. bun run ~/mcp/server.ts", spellcheck: "false", autocomplete: "off" });
  const url = h("input", { class: "mono-in", value: v && v.transport === "http" ? v.url : "", placeholder: "e.g. http://localhost:3456/mcp", spellcheck: "false", autocomplete: "off" });
  const cwd = h("input", { class: "mono-in", value: v ? v.cwd || "" : "", placeholder: "Default: your home folder", spellcheck: "false" });
  const env = kvRows("env", v ? (v.env_keys || []).map((k) => [k, null]) : []);
  const headers = kvRows("headers", v ? (v.header_keys || []).map((k) => [k, null]) : []);
  const result = h("div", { class: "test-result", role: "status" });
  const field = (lab, input, hint) => h("label", { class: "field" }, h("span", { class: "fl" }, lab), input, hint ? h("span", { class: "fh" }, hint) : null);
  const seg = h("div", { class: "seg", role: "tablist" });
  const stdioPart = h("div", {}, field("Command", cmd));
  const httpPart = h("div", {}, field("URL", url), h("div", { class: "field" }, h("span", { class: "fl" }, "Headers"), headers.box,
    h("button", { class: "link small", type: "button", onclick: () => headers.add() }, "Add header")));
  const envPart = h("div", { class: "field" }, h("span", { class: "fl" }, "Environment variables"), env.box,
    h("span", { class: "kv-actions" },
      h("button", { class: "link small", type: "button", onclick: () => env.add() }, "Add variable"),
      editing && ((v.env_keys || []).length || (v.header_keys || []).length) ? h("button", { class: "link small", type: "button", onclick: async () => {
        try { const sec = await api(`tools/servers/${encodeURIComponent(v.id)}/secrets`, {}); env.fill(sec.env); headers.fill(sec.headers); } catch (e) { toast(e.message, "err"); }
      } }, "Show saved values") : null),
    h("span", { class: "fh" }, "Stored encrypted on " + W.computer + "."));
  const adv = h("details", { class: "more" }, h("summary", {}, "Advanced"), h("div", { class: "body" }, field("Working folder", cwd)));
  const setTransport = (t) => {
    transport = t;
    seg.replaceChildren(...[["stdio", "Command (stdio)"], ["http", "Local URL (HTTP)"]].map(([k, l]) =>
      h("button", { type: "button", class: transport === k ? "on" : "", onclick: () => setTransport(k) }, l)));
    stdioPart.hidden = envPart.hidden = adv.hidden = t !== "stdio";
    httpPart.hidden = t !== "http";
  };
  setTransport(transport);
  const fillFrom = (p) => {
    const sv = p.server;
    if (!name.value.trim() || !editing) name.value = sv.name || name.value;
    setTransport(sv.transport);
    if (sv.transport === "stdio") cmd.value = commandLine(sv); else url.value = sv.url || "";
    env.box.replaceChildren();
    headers.box.replaceChildren();
    for (const [k, val] of Object.entries(sv.env || {})) env.add(k, val);
    for (const [k, val] of Object.entries(sv.headers || {})) headers.add(k, val);
    if (sv.cwd) cwd.value = sv.cwd;
    say(pasteNote, `Filled in from your pasted ${p.kind}.`, "ok");
  };
  let parsed = "";
  const parse = async () => {
    if (!paste.value.trim() || paste.value === parsed) return;
    parsed = paste.value;
    try { fillFrom(await api("tools/parse", { text: paste.value })); } catch (e) { say(pasteNote, e.message, "err"); }
  };
  paste.addEventListener("paste", () => setTimeout(parse, 0));
  paste.addEventListener("blur", parse);

  const save = h("button", { class: "btn primary", type: "button" }, editing ? "Test & save" : "Test & add");
  const anyway = h("button", { class: "btn", type: "button", hidden: true }, "Save anyway");
  const cancel = h("button", { class: "btn quiet", type: "button" }, "Cancel");
  const body = [
    editing ? null : h("div", { class: "field" }, h("span", { class: "fl" }, "Quick paste"), paste, pasteNote),
    field("Name", name, "Shown in Claude before each tool name (e.g. “Discord: Post message”)."),
    h("div", { class: "field" }, h("span", { class: "fl" }, "Connection"), seg),
    stdioPart, httpPart, envPart, adv, result,
  ];
  const { close } = sheet(editing ? `Edit ${v.name}` : "Add MCP server", body, [cancel, h("span", { class: "grow" }), anyway, save], { wide: true });
  cancel.onclick = close;
  const submit = (force) => busy(force ? anyway : save, async () => {
    const server = { name: name.value, transport, command_line: cmd.value, url: url.value, env: env.read(), headers: headers.read(), cwd: cwd.value };
    result.replaceChildren(h("span", { class: "waiting" }, spinner(), "Starting server and checking tools…"));
    result.scrollIntoView({ block: "nearest" });
    try {
      const r = await api(editing ? `tools/servers/${encodeURIComponent(v.id)}/update` : "tools/add", { server, force });
      if (!r.ok) {
        result.replaceChildren(...[h("div", { class: "callout err" }, icon("alert"), h("span", {}, r.error)),
          r.log && r.log.length ? h("pre", { class: "log-box" }, r.log.join("\n")) : null].filter(Boolean));
        anyway.hidden = false;
        result.scrollIntoView({ block: "nearest", behavior: "smooth" });
        return;
      }
      close();
      tl.open.add(r.id);
      toast(editing ? `${r.name} saved.` : `${r.name} added · ${plural(r.tools, "tool", "tools")}.`);
      await loadTools(); select("tools");
    } catch (e) {
      result.replaceChildren(h("div", { class: "callout err" }, icon("alert"), h("span", {}, e.message)));
    }
  }, "Starting…");
  save.onclick = () => submit(false);
  anyway.onclick = () => submit(true);
  setTimeout(() => (editing ? name : paste).focus(), 0);
}

async function openImport() {
  if (!tl.found) await loadDiscover();
  const found = tl.found || [];
  const groups = [...new Set(found.map((f) => f.source))];
  const picks = new Map();
  const count = h("span");
  const go = h("button", { class: "btn primary", type: "button" });
  const update = () => {
    const n = [...picks.values()].filter((c) => c.checked).length;
    go.disabled = n === 0;
    go.textContent = n === 1 ? "Import 1 server" : `Import ${n} servers`;
  };
  const body = found.length ? [
    h("p", { class: "muted" }, `Choose servers already configured on ${W.computer}. Pintu copies their setup and stores any secrets encrypted. Your original configs aren't touched.`),
    groups.map((src) => sec("From " + src, null, h("div", { class: "group" }, found.filter((f) => f.source === src).map((f) => {
      const can = !f.already && !f.unsupported;
      const cb = h("input", { type: "checkbox", checked: can, disabled: !can, onchange: update });
      if (can) picks.set(f, cb);
      const sv = f.server;
      return h("label", { class: "row pick" + (can ? "" : " off") }, cb,
        h("span", { class: "label" }, sv.name, h("code", { class: "sub" }, sv.transport === "http" ? sv.url : commandLine(sv))),
        f.already ? h("span", { class: "tag" }, "Already in Pintu") : f.unsupported ? h("span", { class: "val faint small" }, f.unsupported) : null);
    })))),
  ] : [h("p", { class: "muted" }, "No MCP servers were found in Claude Desktop, Claude Code, or Cursor.")];
  const cancel = h("button", { class: "btn quiet", type: "button" }, found.length ? "Cancel" : "Close");
  const { close } = sheet("Import MCP servers", body, found.length ? [cancel, h("span", { class: "grow" }), count, go] : [h("span", { class: "grow" }), cancel], { wide: true });
  cancel.onclick = close;
  update();
  go.onclick = () => busy(go, async () => {
    const items = [...picks.entries()].filter(([, c]) => c.checked).map(([f]) => ({ source: f.source, key: f.key }));
    try {
      const r = await api("tools/import", { items });
      close();
      toast(r.imported === 1 ? "Imported 1 server." : `Imported ${r.imported} servers.`);
      await loadTools(); await loadDiscover(); select("tools");
    } catch (e) { toast(e.message, "err"); }
  }, "Importing…");
}

// ---------- frame ----------

// show puts a view into the title bar, pane and bottom bar, rebuilding only
// what changed (polling mustn't reset focus, selection or scroll).
function show(v) {
  const where = JSON.stringify([mode, mode === "setup" ? v.where : ui.sel]);
  const key = where + JSON.stringify(v.key);
  const title = [].concat(v.title || []);
  patch($("tbar"), where + JSON.stringify(v.tbKey === undefined ? v.key : v.tbKey), () => [h("h1", {}, ...title), ...(v.tb || []).filter(Boolean)]);
  const pane = $("pane");
  pane.className = "pane" + (v.paneClass ? " " + v.paneClass : "");
  // Same view, new data: keep the scroll position.
  const keep = pane._where === where ? pane.scrollTop : 0;
  patch(pane, key, () => v.pane.filter(Boolean));
  if (pane._where !== where || pane.scrollTop !== keep) pane.scrollTop = keep;
  pane._where = where;
  const bb = (v.bbar || []).filter(Boolean);
  $("bbar").hidden = !bb.length;
  document.body.classList.toggle("has-bbar", bb.length > 0);
  patch($("bbar"), key, () => bb);
  document.title = mode === "app" && waitingList(state).length ? `(${waitingList(state).length}) Pintu` : "Pintu";
}

function render() {
  if (!state) return;
  if (mode === "erased") return renderErased();
  if (mode === "setup") renderSetup(); else renderApp();
  tickCertificate();
  tickLive();
}

// The app opens views by name (the menu bar: ⌘, → Settings; the tray panel:
// a session).
window.pintuShow = (v) => {
  if (mode !== "app") return;
  if (v === "settings") select("settings");
  else if (v === "dashboard") select("all");
  else if (v === "tools") select("tools");
  else if (/^(req|sess):[\w-]+$/.test(v)) select(v);
};
document.addEventListener("keydown", (e) => {
  if ((e.metaKey || e.ctrlKey) && e.key === "," && mode === "app") { e.preventDefault(); select("settings"); }
  if ((e.metaKey || e.ctrlKey) && e.key === "f" && mode === "app") {
    const box = $("all-search") || $("settings-search");
    if (box) { e.preventDefault(); box.focus(); }
  }
});

// ---------- loop ----------

let lastSeq = -1, lastSessions = "";
async function refresh() {
  if (mode === "erased") return;
  try {
    state = await api("state");
    $("offline").hidden = true;
    W = words(state.os);
    if (state.desktop && !desktop) {
      // The Wails runtime lets the app talk to this window.
      import("/wails/runtime.js").catch(() => {});
      document.body.classList.add("desktop", "os-" + state.desktop.os);
      setCopier((text) => api("desktop/copy", { text }));
    }
    desktop = state.desktop;
  } catch {
    if (mode === "erased") return;
    $("offline").hidden = false;
    $("offline").replaceChildren(icon("alert"), h("span", {}, "Pintu isn't running. Open Pintu again to reconnect."));
    return;
  }
  if (mode === null) {
    mode = state.setup_done ? "app" : "setup";
    for (const r of waitingList(state)) if (mode === "app") ui.sel = "req:" + r.id;
  }
  const nKeys = (state.passkeys || []).length;
  if (ui.enroll && (new Date(ui.enroll.expires_at) < Date.now() || nKeys > ui.enroll.count)) {
    if (nKeys > ui.enroll.count && ui.enroll.where === "settings") { notes.methods = { text: "Passkey added.", tone: "ok" }; }
    ui.enroll = null;
  }
  if (ui.homeLink && (new Date(ui.homeLink.expires_at) < Date.now() || !nKeys)) ui.homeLink = null;
  if (mode === "setup" && ui.passkeyHow === "phone" && !ui.enroll && !nKeys) {
    const list = setupSteps(state);
    const v = viewingStep(list);
    if (list[v] && list[v].id === "passkey") startEnroll("phone", "setup");
  }
  if (mode === "app") { welcomeBack(state); await loadTools(); }
  // The tunnel log, while it's open.
  if (ui.cfLog && state.network.route === "cloudflare") {
    try { ui.cfLog = (await api("network/log", {})).lines; } catch { /* keep the last */ }
  }
  // History and activity, when something happened.
  const seq = state.activity_seq || 0;
  const sess = JSON.stringify((state.sessions || []).map((x) => x.id));
  if (seq !== lastSeq || sess !== lastSessions) {
    lastSeq = seq; lastSessions = sess;
    try { const r = await api("history"); hist = r.sessions || []; chatList = r.chats || []; } catch { /* keep the last */ }
    if (mode === "app") {
      loadActivity(false);
      if (ui.sel.startsWith("sess:")) loadSession(ui.sel.slice(5));
      if (ui.sel.startsWith("chat:")) loadChat(ui.sel.slice(5));
    }
  }
  render();
}

refresh();
const timer = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, pollEvery(2000));
document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") refresh(); });
window.pintuRefresh = refresh;
