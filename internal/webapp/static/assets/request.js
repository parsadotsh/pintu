// Sesame: the page for one approval request (/r/<id>), the link Claude
// shows in the chat. It shows the request and runs a passkey ceremony; the
// server decides.

import { $, h, icon, client, say, ago, until, duration, busy, isMobile, keys } from "/assets/ui.js";
import { usePasskey, passkeyError, passkeysSupported } from "/assets/webauthn.js";

const id = location.pathname.split("/").filter(Boolean).pop();
const api = client("/r/" + encodeURIComponent(id) + "/");
const via = { passkey: "a passkey", totp: "an authenticator code", local: "Touch ID" };
let info = null;
let poll = null;
let acting = false;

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
  document.title = title + " · Sesame";
}

function render() {
  const r = info;
  if (r.state === "approved" || r.state === "claimed") {
    return done("ok", "Already approved", `Request ${r.code} was approved with ${via[r.approved_via] || "another method"}. Claude carries on by itself.`);
  }
  if (r.state === "denied") return done("no", "Denied", `Request ${r.code} was denied. Claude can't use it.`);
  if (r.state === "expired") return done("no", "Request expired", "This approval link has expired. Ask Claude to start a new session.");

  show("pending");
  $("p-computer").textContent = r.computer || "your computer";
  if (r.computer) { $("host").hidden = false; $("host").replaceChildren(icon("laptop"), r.computer); }
  if ($("p-code").dataset.code !== r.code) { $("p-code").dataset.code = r.code; $("p-code").replaceChildren(keys(r.code)); }
  $("p-when").textContent = ago(r.created_at);
  $("p-fine").replaceChildren(icon("info"), h("span", {}, h("b", {}, "If you approve, "),
    ((r.tool_servers || []).length ? `Claude can run commands, read or write files, and use ${serversPhrase(r.tool_servers)} with your permissions.` : "Claude can run commands and read or write files with your permissions.") +
    ` Ends after ${duration(r.idle_seconds)} idle, or ${duration(r.max_seconds)} at most. You can end it anytime.`));
  if (!$("p-approve").childNodes.length) $("p-approve").replaceChildren(icon("key"), "Approve with passkey");
  $("o-touch-text").replaceChildren("Approve ", h("b", { class: "code-inline" }, r.code), " with Touch ID from the Sesame icon in the menu bar.");
  const reason = $("p-reason");
  reason.textContent = r.reason ? "“" + r.reason + "”" : "";
  reason.hidden = !r.reason;
  $("p-expires").textContent = until(r.expires_at);

  const canPasskey = r.passkeys && passkeysSupported();
  $("p-approve").hidden = !canPasskey;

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
  if (!canPasskey && !others) say($("p-note"), "No way to approve is set up yet. Finish setting up Sesame on your computer.", "err");
  // Without a passkey here, the other ways come first and Deny goes last.
  if (canPasskey) $("p-note").before($("p-actions")); else $("ways").after($("p-actions"));
}

async function refresh() {
  if (acting) return;
  try {
    info = await api("info");
  } catch (e) {
    if (e.status === 404) return done("no", "Request not found", "This approval link isn't valid or has expired. Ask Claude to start a new session.");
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
      const begin = await api("passkey/begin", {});
      const assertion = await usePasskey(begin.options);
      info = await api("passkey/finish?ceremony=" + encodeURIComponent(begin.ceremony), assertion);
      done("ok", "Approved", "Claude carries on by itself. You can close this page.");
    } catch (e) {
      if (e.status === 409 || e.status === 404) { acting = false; return refresh(); }
      say($("p-note"), passkeyError(e), "err");
    } finally {
      acting = false;
    }
  }, "Waiting for passkey…");
});

$("p-deny").addEventListener("click", () => {
  acting = true;
  busy($("p-deny"), async () => {
    try {
      info = await api("deny", {});
      done("no", "Denied", "Claude can't use this request. You can close this page.");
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
poll = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 2000);
document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") refresh(); });
