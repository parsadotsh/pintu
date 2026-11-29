// Session Gate: OAuth consent page. Thin, like the approval page: it shows
// the request and runs a passkey ceremony; the server decides.

import { usePasskey, passkeyError } from "./webauthn.js";

const $ = (id) => document.getElementById(id);
const id = location.pathname.split("/").filter(Boolean).pop();
const base = "/oauth/consent/" + encodeURIComponent(id);
let poll = null;
let busy = false;

function show(view) {
  for (const s of document.querySelectorAll(".view")) s.hidden = s.id !== "view-" + view;
}

function say(text, kind = "") {
  $("msg").textContent = text || "";
  $("msg").className = "msg " + kind;
}

async function api(path, body) {
  const opts = { cache: "no-store", credentials: "omit" };
  if (body !== undefined) {
    opts.method = "POST";
    opts.headers = { "Content-Type": "application/json" };
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(base + path, opts);
  let data = null;
  try { data = await res.json(); } catch { /* empty */ }
  if (!res.ok) throw new Error((data && data.error) || `Request failed (${res.status}).`);
  return data;
}

function finish(redirect, status) {
  clearInterval(poll);
  show("done");
  const approved = status === "approved";
  $("done-title").textContent = approved ? "Connected" : "Not connected";
  $("done-text").textContent = approved ? "Returning to Claude…" : "You refused the connection. Returning to Claude…";
  setTimeout(() => location.replace(redirect), 600);
}

async function refresh() {
  let info;
  try {
    info = await api("/info");
  } catch (e) {
    clearInterval(poll);
    show("done");
    $("done-title").textContent = "Request expired";
    $("done-text").textContent = e.message;
    return;
  }
  if (info.redirect) return finish(info.redirect, info.status);
  if (busy) return;
  show("consent");
  $("code").textContent = info.code;
  $("touch-code").textContent = info.code;
  $("client").textContent = info.client_name;
  $("redirect-host").textContent = info.redirect_host;
  $("host").textContent = info.host;
  $("allow").hidden = !info.passkeys;
  $("touch-hint").hidden = !info.touch_id;
  $("no-method").hidden = info.passkeys || info.touch_id;
}

$("allow").onclick = async () => {
  busy = true;
  $("allow").disabled = $("deny").disabled = true;
  say("Confirm with your passkey…");
  try {
    const begin = await api("/passkey/begin", {});
    const assertion = await usePasskey(begin.options);
    const r = await fetch(base + "/passkey/finish?ceremony=" + encodeURIComponent(begin.ceremony), {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(assertion),
      cache: "no-store", credentials: "omit",
    });
    const data = await r.json();
    if (!r.ok) throw new Error(data.error || "The passkey could not be verified.");
    finish(data.redirect, "approved");
  } catch (e) {
    say(passkeyError(e), "err");
    $("allow").disabled = $("deny").disabled = false;
    busy = false;
  }
};

$("deny").onclick = async () => {
  busy = true;
  $("allow").disabled = $("deny").disabled = true;
  try {
    const data = await api("/deny", {});
    finish(data.redirect, "denied");
  } catch (e) {
    say(e.message, "err");
    busy = false;
    $("allow").disabled = $("deny").disabled = false;
  }
};

refresh();
poll = setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 2000);
