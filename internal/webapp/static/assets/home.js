// Pintu: the short-lived link to the phone page (/h/<token>), from Claude
// (phone_link) or Pintu's window. On a phone it asks for the passkey, then
// opens the phone page, which shows how to add it to the Home Screen. On a
// computer it shows the same link as a QR code for the phone. The server
// decides; the page's address never appears in a chat.

import { $, icon, client, say, busy, isMobile, until } from "/assets/ui.js";
import { usePasskey, passkeyError, passkeysSupported } from "/assets/webauthn.js";

const tok = location.pathname.split("/").filter(Boolean).pop();
const api = client("/h/" + encodeURIComponent(tok) + "/");
const elsewhere = "Ask Claude for a new link, or open Pintu on your computer: Settings → Ways to unlock → Pintu on your phone.";

function show(view) {
  for (const v of ["loading", "phone", "computer", "done"]) $("view-" + v).hidden = v !== view;
}

function done(title, text, kind = "no") {
  show("done");
  $("d-seal").className = "seal " + kind;
  $("d-seal").replaceChildren(icon(kind === "bad" ? "x" : "info"));
  $("d-title").textContent = title;
  $("d-text").textContent = text;
  document.title = title + " · Pintu";
}

// The passkey, then the phone page: signed in on this device, with the
// Home Screen steps on top.
async function open(btn, msg) {
  await busy(btn, async () => {
    say(msg, "");
    try {
      const begin = await api("passkey/begin", {});
      const assertion = await usePasskey(begin.options);
      const res = await api("passkey/finish?ceremony=" + encodeURIComponent(begin.ceremony), assertion);
      try { localStorage.setItem("pintu_ui", res.ui_token); } catch { /* private mode: it asks again */ }
      location.replace(res.url + "#home");
    } catch (e) {
      if (e.status === 404) return expired();
      say(msg, passkeyError(e), "err");
      if (isMobile && e.name === "NotAllowedError") {
        $("phone-fine").hidden = false;
        $("phone-fine").replaceChildren(icon("info"), "No Pintu passkey on this phone? Add it in Pintu on your computer: Settings → Ways to unlock → Connect a phone.");
      }
    }
  }, "Waiting for passkey…");
}

function expired() {
  done("Link expired", "This link worked for 15 minutes. " + elsewhere);
}

async function main() {
  let info;
  try {
    info = await api("info");
  } catch (e) {
    if (e.status === 404) return expired();
    return done("Can't reach Pintu", e.message, "bad");
  }
  if (info.computer) {
    $("host").hidden = false;
    $("host").replaceChildren(icon("laptop"), info.computer);
  }
  if (!info.passkeys) {
    return done("No passkey yet", "Add your phone in Pintu on your computer first: Settings → Ways to unlock → Connect a phone. It opens Pintu on the phone, ready for the Home Screen.");
  }
  const computer = info.computer || "your computer";
  if (isMobile) {
    show("phone");
    $("phone-body").textContent = `Confirm with your passkey. Then add Pintu to your Home Screen, and unlock ${computer} from there anytime, without waiting for a link.`;
    if (!passkeysSupported()) {
      $("open-btn").disabled = true;
      say($("open-msg"), "This browser can't use passkeys. Open the link in Safari or Chrome.", "err");
      return;
    }
    $("open-btn").onclick = () => open($("open-btn"), $("open-msg"));
    return;
  }
  show("computer");
  $("qr").src = info.qr;
  $("c-computer").textContent = computer;
  $("c-expires").textContent = "This code expires " + until(info.expires_at) + "." + (info.tailnet_only ? " Your phone needs Tailscale connected." : "");
  $("open-here").hidden = !passkeysSupported();
  $("open-here").onclick = () => open($("open-here"), $("here-msg"));
}

main();
