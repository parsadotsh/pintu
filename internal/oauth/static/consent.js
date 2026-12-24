// Pintu: the connect page (OAuth consent). Thin, like the request page:
// it shows the connection request and runs a passkey ceremony; the server
// decides. Opened on a phone from the QR code ("elsewhere"), it approves
// but leaves returning to Claude to the browser that started it.

import { $, h, icon, client, say, busy, until, isMobile, keys, replaceCheck, pollEvery } from "/assets/ui.js";
import { usePasskey, passkeyError, passkeysSupported } from "/assets/webauthn.js";

const id = location.pathname.split("/").filter(Boolean).pop();
const elsewhere = new URLSearchParams(location.search).has("elsewhere");
const api = client("/oauth/consent/" + encodeURIComponent(id) + "/");
let poll = null;
let acting = false;
let clientLabel = "the app";

function show(view) {
  for (const v of ["loading", "consent", "done"]) $("view-" + v).hidden = v !== view;
}

function done(kind, title, text) {
  clearInterval(poll);
  show("done");
  $("done-seal").className = "seal" + (kind === "ok" ? "" : " no");
  $("done-seal").replaceChildren(icon(kind === "ok" ? "check" : kind === "bad" ? "x" : "info"));
  $("done-title").textContent = title;
  $("done-text").textContent = text;
}

// The browser that started the connection follows the redirect back to
// the app; a phone that approved from the QR code doesn't.
function finish(redirect, approved) {
  if (elsewhere) {
    return approved
      ? done("ok", "Approved", `Go back to your computer: ${clientLabel} is finishing the connection there.`)
      : done("no", "Connection denied", "You can close this page.");
  }
  done(approved ? "ok" : "no", approved ? "Connected" : "Not connected",
    approved ? `Returning to ${clientLabel}…` : `You refused the connection. Returning to ${clientLabel}…`);
  setTimeout(() => location.replace(redirect), 700);
}

async function refresh() {
  if (acting) return;
  let info;
  try {
    info = await api("info");
  } catch (e) {
    if (e.status === 404) return done("no", "Connection request expired", "Go back to the app and add Pintu again.");
    return;
  }
  if (info.client_label || info.client_name) {
    clientLabel = info.client_label || info.client_name;
    document.title = `Connect ${clientLabel} · Pintu`;
  }
  if (info.status !== "pending") {
    if (info.redirect && !elsewhere) return finish(info.redirect, info.status === "approved");
    if (info.status === "approved") return done("ok", "Approved", elsewhere ? `Go back to your computer: ${clientLabel} is finishing the connection there.` : `Returning to ${clientLabel}…`);
    if (info.status === "denied") return done("no", "Connection denied", "You can close this page.");
    return done("no", "Connection request expired", "Go back to the app and add Pintu again.");
  }
  show("consent");
  if ($("c-title")) $("c-title").textContent = clientLabel;
  if (info.computer) $("computer").textContent = info.computer;
  if ($("code").dataset.code !== info.code) { $("code").dataset.code = info.code; $("code").replaceChildren(keys(info.code)); }
  $("expires").textContent = "Expires " + until(info.expires_at);
  $("d-app").textContent = info.client_name || clientLabel;
  $("d-return").textContent = info.redirect_host || "";
  $("d-return-row").hidden = !info.redirect_host;
  $("d-computer").textContent = info.computer || "";
  $("d-computer-row").hidden = !info.computer;
  // Re-render only when it changes, so a click isn't undone by the refresh.
  const rk = info.existing + ":" + info.replace;
  if ($("replace").dataset.k !== rk) {
    $("replace").dataset.k = rk;
    $("replace").replaceChildren(replaceCheck(info, (on) => api("replace", { replace: on })) || "");
  }
  if (!$("allow").childNodes.length) $("allow").replaceChildren(icon("key"), "Allow with passkey");
  for (const id of ["c-client", "c-client2"]) if ($(id)) $(id).textContent = info.client_name || clientLabel;
  $("o-touch-text").replaceChildren("Approve ", h("b", { class: "code-inline" }, info.code), info.os === "darwin" ? " with Touch ID in Pintu or from the Pintu icon in the menu bar." : " with your password in Pintu's window.");
  if (info.os === "darwin") $("o-touch-title").textContent = "Approve on your Mac";
  $("o-phone-text").replaceChildren("Scan with your phone to approve ", h("b", { class: "code-inline" }, info.code), " with Face ID or Touch ID.");

  const canPasskey = info.passkeys && passkeysSupported();
  $("allow").hidden = !canPasskey;
  $("code-hint").textContent = elsewhere
    ? "Make sure your computer shows the same code."
    : "Make sure Pintu on your computer shows the same code.";

  $("o-touch-icon").replaceChildren(icon("touch"));
  $("o-touch").hidden = !info.touch_id || elsewhere;
  $("o-phone").hidden = !info.passkeys || !info.qr || elsewhere || isMobile;
  if (!$("o-phone").hidden) $("o-qr").src = info.qr;
  const others = !$("o-touch").hidden || !$("o-phone").hidden;
  $("ways").hidden = !others;
  $("view-consent").classList.toggle("solo", !others);
  $("no-method").hidden = canPasskey || others;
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


refresh();
poll = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, pollEvery(2000));
