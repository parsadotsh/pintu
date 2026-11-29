// Sesame desktop smoke test: runs the real desktop app (harness build:
// simulated Tailscale and Touch ID) and walks first run, the tray panel and
// settings, saving snapshots of the real windows' WebKit content to
// test/desktop/shots/. The app stays invisible and never takes focus (its
// windows are transparent and click-through); VISIBLE=1 shows them.
//
//   node test/desktop/run.mjs
import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, writeFileSync, mkdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { registerClient, authorizeURL, exchangeCode, MCP, sleep } from "../e2e/lib.mjs";

const root = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const shots = join(root, "test", "desktop", "shots");
rmSync(shots, { recursive: true, force: true });
mkdirSync(shots, { recursive: true });
const bin = join(root, "test", "desktop", ".sesame-desktop-harness");
const ctl = "http://127.0.0.1:8893";
const port = 8831;
let n = 0;
const problems = [];

console.log("Building…");
execFileSync("go", ["build", "-tags", "harness", "-ldflags", "-X main.version=v0.2.0", "-o", bin, "./cmd/session-gate"], { cwd: root, stdio: "inherit" });
const dir = mkdtempSync(join(tmpdir(), "sesame-desktop-"));
writeFileSync(join(dir, "config.json"), JSON.stringify({ mode: "local", hostname: "maple-4821", local_addr: "localhost:" + port }));
const app = spawn(bin, ["--data-dir", dir, "--secrets", "file"], { env: { ...process.env, SESAME_HARNESS_CONTROL: "127.0.0.1:8893", ...(process.env.VISIBLE ? {} : { SESAME_HARNESS_QUIET: "1" }) }, stdio: "ignore" });

const post = (path, body) => fetch(ctl + path, { method: "POST", body: typeof body === "string" ? body : JSON.stringify(body) });
const exec = (window, js) => post("/exec?window=" + window, js);
// Clicks the element once it exists (the page polls every couple of seconds).
const click = (window, selector) => exec(window, `(function f(n){const b=document.querySelector(${JSON.stringify(selector)}); if (b) b.click(); else if (n < 50) setTimeout(() => f(n+1), 200)})(0)`);
async function snap(window, name, wait = 700) {
  await sleep(wait);
  const r = await fetch(`${ctl}/snapshot?window=${window}`);
  if (!r.ok) { problems.push(`${name}: no ${window} window on screen`); console.log("  ✗ " + name); return; }
  const file = join(shots, `${String(++n).padStart(2, "0")}-${name}.png`);
  writeFileSync(file, Buffer.from(await r.arrayBuffer()));
  console.log("  ✓ " + name);
}
async function until(f, what, ms = 10000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(200)) if (await f()) return;
  throw new Error("timed out waiting for " + what);
}

try {
  await until(async () => (await fetch(ctl + "/network").catch(() => null))?.ok, "the app");
  await sleep(1500);
  await snap("main", "first-run-starting");
  await post("/network", { phase: "needs_login" });
  await snap("main", "sign-in");
  await post("/network", { phase: "needs_funnel", checks: { magic_dns: true } });
  await snap("main", "funnel-checklist");
  await fetch(ctl + "/enable-funnel");
  await sleep(3500);
  await snap("main", "connect-claude");

  // Claude asks to connect; approve inline with (simulated) Touch ID.
  const origin = "http://localhost:" + port;
  const clientID = await registerClient(origin);
  const az = authorizeURL(origin, clientID, "");
  const res = await fetch(az.url, { redirect: "manual" });
  const consent = new URL(res.headers.get("location"), origin);
  await sleep(2200);
  await snap("main", "connect-request");
  await click("main", ".incoming .btn.primary");
  let info;
  await until(async () => (info = await (await fetch(consent.href + "/info")).json()).redirect, "the approval");
  const code = new URL(info.redirect).searchParams.get("code");
  const tok = await exchangeCode(origin, clientID, code, az.verifier, "");
  const mcpURL = (await (await fetch(ctl + "/connector")).json()).url;
  await new MCP(mcpURL, tok.access_token).init();
  await sleep(2500);
  await snap("main", "passkey-step");

  await click("main", "#passkey-body .actions .btn.quiet");
  await sleep(1200);
  await snap("main", "ready");

  // A session request while the window is hidden: the panel opens itself.
  await post("/request?reason=Deploy%20the%20site");
  await click("main", "#setup-done .btn.primary");
  await snap("main", "dashboard-request");
  await post("/show?what=panel");
  await snap("panel", "panel-request");
  await click("panel", ".pp-req .btn.primary");
  await snap("panel", "panel-approved", 750); // the panel closes itself ~1.4 s after the decision
  await post("/show?what=main&view=settings");
  await snap("main", "settings");
} catch (e) {
  problems.push(e.message);
} finally {
  app.kill();
}
console.log(`\n${n} snapshots in ${shots}`);
if (problems.length) { console.log(problems.map((p) => "  - " + p).join("\n")); process.exit(1); }
