// Pintu: the page for one unlock request (/r/<id>), the link Claude shows
// in the chat. It shows the request and runs a passkey ceremony; the server
// decides.

import { $, h, icon, client, say, ago, until, duration, busy, words, via, isMobile, keys, idlePick, pollEvery } from "/assets/ui.js";
import { usePasskey, passkeyError, passkeysSupported } from "/assets/webauthn.js";

const id = location.pathname.split("/").filter(Boolean).pop();
const api = client("/r/" + encodeURIComponent(id) + "/");
let info = null;
let poll = null;
let acting = false;
let approvedHere = false; // unlocked from this page: keep saying so
let idle = 0; // the idle window chosen when unlocking (seconds)

function serversPhrase(names) {
  if (names.length <= 2) return names.join(" and ");
  if (names.length === 3) return `${names[0]}, ${names[1]} and ${names[2]}`;
  return `${names[0]}, ${names[1]} and ${names.length - 2} more`;
}

function show(view) {
  for (const v of ["loading", "pending", "done"]) $("view-" + v).hidden = v !== view;
}
let waysOpen = false;

function done(kind, title, text) {
  clearInterval(poll);
  show("done");
  const seal = $("d-seal");
  seal.className = "seal" + (kind === "ok" ? "" : kind === "bad" ? " bad" : " no");
  seal.replaceChildren(icon(kind === "ok" ? "check" : kind === "bad" ? "x" : "info"));
  $("d-title").textContent = title;
  $("d-text").textContent = text;
  document.title = title + " · Pintu";
}

function render() {
  const r = info;
  words(r.os);
  const c = r.client || "Claude";
  if (r.state === "approved" || r.state === "claimed") {
    return done("ok", "Already unlocked", `Request ${r.code} was already approved with ${via[r.approved_via] || "another method"}. Go back to ${c} to continue.`);
  }
  if (r.state === "denied") return done("no", "Already denied", `Request ${r.code} was denied. Pintu stayed locked.`);
  if (r.state === "expired") return done("no", "Request expired", `This unlock link has expired. Ask ${c} to send a new request.`);

  show("pending");
  $("p-computer").textContent = r.computer || "your computer";
  $("p-client").textContent = c;
  $("p-code-hint").textContent = `Make sure ${c} shows the same code.`;
  if (!(r.presets || []).includes(idle)) idle = (r.presets || []).includes(r.idle_seconds) ? r.idle_seconds : (r.presets || [0])[0];
  if (r.computer) { $("host").hidden = false; $("host").replaceChildren(icon("laptop"), r.computer); }
  if ($("p-code").dataset.code !== r.code) { $("p-code").dataset.code = r.code; $("p-code").replaceChildren(keys(r.code)); }
  $("p-when").textContent = ago(r.created_at);
  $("p-fine").replaceChildren(icon("info"), h("span", {}, h("b", {}, "If you unlock, "),
    ((r.tool_servers || []).length ? `any chat in ${c} can run commands, read or write files, and use ${serversPhrase(r.tool_servers)} with your permissions.` : `any chat in ${c} can run commands and read or write files with your permissions.`) +
    ` Locks after ${duration(idle)} idle, or ${duration(Math.max(r.max_seconds, idle))} at most. You can lock anytime.`));
  $("p-idle").replaceChildren(idlePick(r.presets, idle, (v) => { idle = v; render(); }));
  if (!$("p-approve").childNodes.length) $("p-approve").replaceChildren(icon("key"), "Unlock with passkey");
  if (info.os === "darwin") $("o-touch-title").textContent = "At your Mac";
  $("o-touch-text").replaceChildren("Unlock ", h("b", { class: "code-inline" }, r.code), info.os === "darwin" ? " with Touch ID from the Pintu icon in the menu bar." : " with your password in Pintu's window.");
  const reason = $("p-reason");
  reason.textContent = r.reason ? "“" + r.reason + "”" : "";
  reason.hidden = !r.reason;
  $("p-expires").textContent = until(r.expires_at);

  const canPasskey = r.passkeys && passkeysSupported();
  $("p-approve").hidden = !canPasskey;
  $("p-idle").hidden = !canPasskey;

  // Other ways: Touch ID on the Mac, and (from a computer) the phone, via a
  // QR code of this same page.
  $("o-touch-icon").replaceChildren(icon("touch"));
  $("o-touch").hidden = !r.touch_id;
  $("o-phone").hidden = !r.passkeys || !r.qr || isMobile;
  if (!$("o-phone").hidden) $("o-qr").src = r.qr;
  const others = !$("o-touch").hidden || !$("o-phone").hidden;
  // With no passkey here, the other ways are the way: show them at once.
  const open = others && (!canPasskey || waysOpen);
  $("ways").hidden = !open;
  $("other-link").hidden = !others || open;
  $("p-deny").className = canPasskey ? "btn large" : "btn";
  if (!canPasskey && !others) say($("p-note"), "No way to unlock is set up yet. Finish setting up Pintu on your computer.", "err");
  // Without a passkey here, the other ways come first and Deny goes last.
  if (canPasskey) $("p-note").before($("p-actions")); else $("ways").after($("p-actions"));
}

async function refresh() {
  if (acting || approvedHere) return;
  try {
    info = await api("info");
  } catch (e) {
    if (e.status === 404) return done("no", "Request not found", "This unlock link isn't valid or has expired. Ask Claude to send a new request.");
    return; // transient: keep showing what we have
  }
  render();
}

$("p-approve").addEventListener("click", () => {
  const btn = $("p-approve");
  acting = true;
  say($("p-note"), "");
  busy(btn, async () => {
    try {
      // Timed, so a slow unlock shows where the time goes (sent to Pintu's
      // log; numbers only).
      const t0 = performance.now();
      const begin = await api("passkey/begin", {});
      const t1 = performance.now();
      const assertion = await usePasskey(begin.options);
      const t2 = performance.now();
      info = await api("passkey/finish?ceremony=" + encodeURIComponent(begin.ceremony) + "&idle=" + idle, assertion);
      const t3 = performance.now();
      const nav = performance.getEntriesByType("navigation")[0];
      api("timing", { Load: Math.round(nav ? nav.loadEventEnd || nav.responseEnd : 0), Begin: Math.round(t1 - t0), Passkey: Math.round(t2 - t1), Finish: Math.round(t3 - t2) }).catch(() => {});
      approvedHere = true;
      done("ok", "Unlocked", `Go back to ${info.client || "Claude"} and tell it you've unlocked. Pintu will lock automatically after ${duration(idle || info.idle_seconds)} idle.`);
      offerHome(info.handoff);
    } catch (e) {
      if (e.status === 409 || e.status === 404) { acting = false; return refresh(); }
      say($("p-note"), passkeyError(e), "err");
    } finally {
      acting = false;
    }
  }, "Waiting for passkey…");
});

// "Next time, unlock from your Home Screen": on a phone, once, right after
// unlocking here, while no phone runs Pintu from its Home Screen (the
// server sends a handoff only then). It goes on to the phone page, signed
// in, without a second passkey; "Not now" hides it on this phone for 30 days.
const standalone = matchMedia("(display-mode: standalone)").matches || navigator.standalone === true;
function offerHome(handoff) {
  let later = 0;
  try { later = Number(localStorage.getItem("pintu_home_later")) || 0; } catch { /* private mode */ }
  if (!handoff || !isMobile || standalone || Date.now() - later < 30 * 86400e3) return;
  $("home-offer").hidden = false;
  $("home-offer-text").textContent = `Add Pintu to your Home Screen, and unlock ${info.computer || "your computer"} from there anytime, without waiting for a link.`;
  $("home-add").onclick = () => busy($("home-add"), async () => {
    say($("home-note"), "");
    try {
      const res = await api("home", { handoff });
      try { localStorage.setItem("pintu_ui", res.ui_token); } catch { /* private mode: it asks for the passkey */ }
      location.assign(res.url + "#home");
    } catch (e) {
      say($("home-note"), e.message, "err");
    }
  });
  $("home-later").onclick = () => {
    try { localStorage.setItem("pintu_home_later", String(Date.now())); } catch { /* private mode */ }
    $("home-offer").hidden = true;
  };
}

$("p-deny").addEventListener("click", () => {
  acting = true;
  busy($("p-deny"), async () => {
    try {
      info = await api("deny", {});
      done("no", "Denied", "Pintu stayed locked. You can close this page.");
    } catch (e) {
      if (e.status === 409 || e.status === 404) { acting = false; return refresh(); }
      say($("p-note"), e.message, "err");
    } finally {
      acting = false;
    }
  });
});

$("show-other").addEventListener("click", () => {
  waysOpen = true;
  render();
  $("ways").scrollIntoView({ behavior: "smooth", block: "nearest" });
});

refresh();
poll = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, pollEvery(2000));
document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") refresh(); });
