// Sesame: the connect page (OAuth consent). Thin, like the request page:
// it shows the connection request and runs a passkey ceremony; the server
// decides. Opened on a phone from the QR code ("elsewhere"), it approves
// but leaves returning to Claude to the browser that started it.

import { $, icon, client, say, busy, isMobile } from "/assets/ui.js";
import { usePasskey, passkeyError, passkeysSupported } from "/assets/webauthn.js";

const id = location.pathname.split("/").filter(Boolean).pop();
const elsewhere = new URLSearchParams(location.search).has("elsewhere");
const api = client("/oauth/consent/" + encodeURIComponent(id) + "/");
let poll = null;
let acting = false;

function show(view) {
  for (const v of ["loading", "consent", "done"]) $("view-" + v).hidden = v !== view;
}
let waysOpen = false;

function done(kind, title, text) {
  clearInterval(poll);
  show("done");
  $("done-seal").className = "seal" + (kind === "ok" ? "" : " no");
  $("done-seal").replaceChildren(icon(kind === "ok" ? "check" : kind === "bad" ? "x" : "info"));
  $("done-title").textContent = title;
  $("done-text").textContent = text;
}

// The browser that started the connection follows the redirect back to
// Claude; a phone that approved from the QR code doesn't.
function finish(redirect, approved) {
  if (elsewhere) {
    return approved
      ? done("ok", "Approved", "Go back to your computer: Claude is finishing the connection there.")
      : done("no", "Connection denied", "You can close this page.");
  }
  done(approved ? "ok" : "no", approved ? "Connected" : "Not connected",
    approved ? "Returning to Claude…" : "You refused the connection. Returning to Claude…");
  setTimeout(() => location.replace(redirect), 700);
}

async function refresh() {
  if (acting) return;
  let info;
  try {
    info = await api("info");
  } catch (e) {
    if (e.status === 404) return done("no", "Connection request expired", "Go back to Claude and add Sesame again.");
    return;
  }
  if (info.status !== "pending") {
    if (info.redirect && !elsewhere) return finish(info.redirect, info.status === "approved");
    if (info.status === "approved") return done("ok", "Approved", elsewhere ? "Go back to your computer: Claude is finishing the connection there." : "Returning to Claude…");
    if (info.status === "denied") return done("no", "Connection denied", "You can close this page.");
    return done("no", "Connection request expired", "Go back to Claude and add Sesame again.");
  }
  show("consent");
  if (info.computer) $("computer").textContent = info.computer;
  $("code").textContent = info.code;

  const canPasskey = info.passkeys && passkeysSupported();
  $("allow").hidden = !canPasskey;
  $("deny").className = canPasskey ? "btn quiet" : "btn quiet small";
  $("code-hint").textContent = elsewhere
    ? "Make sure your computer shows the same code."
    : "Make sure Sesame on your computer shows the same code.";

  $("o-touch-icon").replaceChildren(icon("touch"));
  $("o-touch").hidden = !info.touch_id || elsewhere;
  $("o-phone").hidden = !info.passkeys || !info.qr || elsewhere || isMobile;
  if (!$("o-phone").hidden) $("o-qr").src = info.qr;
  const others = !$("o-touch").hidden || !$("o-phone").hidden;
  const open = others && (!canPasskey || waysOpen);
  $("ways").hidden = !open;
  $("other-link").hidden = !others || open;
  $("no-method").hidden = canPasskey || others;
  // Without a passkey here, the other ways come first and Deny goes last.
  if (canPasskey) $("msg").before($("actions")); else $("ways").after($("actions"));
}

$("allow").addEventListener("click", () => {
  acting = true;
  say($("msg"), "");
  busy($("allow"), async () => {
    try {
      const begin = await api("passkey/begin", {});
      const assertion = await usePasskey(begin.options);
      const res = await api("passkey/finish?ceremony=" + encodeURIComponent(begin.ceremony), assertion);
      finish(res.redirect, true);
    } catch (e) {
      if (e.status === 409) { acting = false; return refresh(); }
      say($("msg"), passkeyError(e), "err");
    } finally {
      acting = false;
    }
  }, "Waiting for passkey…");
});

$("deny").addEventListener("click", () => {
  acting = true;
  busy($("deny"), async () => {
    try {
      const res = await api("deny", {});
      finish(res.redirect, false);
    } catch (e) {
      if (e.status === 409) { acting = false; return refresh(); }
      say($("msg"), e.message, "err");
    } finally {
      acting = false;
    }
  });
});

$("show-other").addEventListener("click", () => {
  waysOpen = true;
  refresh();
});

refresh();
poll = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 2000);
