// Pintu end-to-end: drives every page in a real browser against the
// harness build, acting as Claude where needed.
//
//   cd test/e2e && npm install && npx playwright install chromium webkit
//   node run.mjs           # quick: every check, no screenshots (everyday)
//   node run.mjs --full    # also screenshots of each state, light and dark,
//                          # in test/e2e/shots/ (before a release)
//
// Both modes run the same steps and checks, including the page audits
// (broken images, overflow, "undefined"…). Nothing waits out real time:
// pages poll fast (window.__pintuPoll), the harness's simulated delays are
// short, and its clock moves forward for the authenticator step.
//
// Fails (exit 1) on any page problem, console error or broken expectation.

import { chromium, webkit } from "playwright";
import { join } from "node:path";
import { rmSync, readFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import assert from "node:assert/strict";
import { Harness, build, buildFakeMCP, fakeHome, fakeCloudflared, tunnelToken, sleep, registerClient, authorizeURL, exchangeCode, MCP, totp, audit, ensureDir, root } from "./lib.mjs";

// What the pages call things on this system (words() in ui.js).
const W = process.platform === "darwin" ? { computer: "this Mac", local: "Touch ID" } : { computer: "this computer", local: "your password" };

const FULL = process.argv.includes("--full") || process.env.E2E === "full";
const started = Date.now();
const shots = join(root, "test", "e2e", "shots");
if (FULL) for (const f of ["light", "dark"]) rmSync(join(shots, f), { recursive: true, force: true });
const bin = join(root, "test", "e2e", ".pintu-harness");
const failures = [];
const consoleErrors = [];
let shotN = 0;

function fail(msg) { failures.push(msg); console.log("  ✗ " + msg); }
function ok(msg) { console.log("  ✓ " + msg); }

// A state worth seeing: audited in both modes (once its images have
// loaded and it has painted), screenshotted in light and dark in full mode.
async function shot(page, name, { full = true } = {}) {
  await page.waitForFunction(() => [...document.images].every((i) => i.complete), null, { timeout: 3000 }).catch(() => {});
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  const problems = await audit(page);
  for (const p of problems) fail(`${name}: ${p}`);
  const n = String(++shotN).padStart(2, "0");
  if (!FULL) return;
  // Pintu's window and panel fill the viewport and scroll inside.
  if (await page.evaluate(() => /\b(app|panel-page)\b/.test(document.body.className))) full = false;
  await page.waitForTimeout(150);
  for (const scheme of ["light", "dark"]) {
    await page.emulateMedia({ colorScheme: scheme });
    await page.waitForTimeout(120);
    await page.screenshot({ path: join(ensureDir(join(shots, scheme)), `${n}-${name}.png`), fullPage: full });
  }
  await page.emulateMedia({ colorScheme: "light" });
}

function watch(page, label) {
  page.on("console", (m) => { if (m.type() === "error") consoleErrors.push(`${label}: ${m.text()}`); });
  page.on("pageerror", (e) => consoleErrors.push(`${label}: ${e.message}`));
}

// A virtual passkey authenticator on a page (Chrome DevTools Protocol).
async function authenticator(page, credentials = []) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: { protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });
  for (const c of credentials) await cdp.send("WebAuthn.addCredential", { authenticatorId, credential: c });
  return { cdp, id: authenticatorId, credentials: async () => (await cdp.send("WebAuthn.getCredentials", { authenticatorId })).credentials };
}

async function main() {
  console.log(`Building the harness… (${FULL ? "full: with screenshots" : "quick: no screenshots; --full for them"})`);
  const fakemcp = join(root, "test", "e2e", ".fakemcp");
  // Microsoft Edge (Chromium) if Playwright's own Chromium isn't installed.
  const launching = chromium.launch(process.env.CHANNEL === "chromium" ? {} : { channel: process.env.CHANNEL || "msedge" });
  await Promise.all([build(bin), buildFakeMCP(fakemcp)]);
  // Other apps' MCP configs (for the import flow) come from a made-up home.
  // The one-click Funnel approval takes 0.8 s instead of 2.5.
  const hs = new Harness(bin, { port: 8811, control: "127.0.0.1:8891", env: { PINTU_HARNESS_HOME: fakeHome(fakemcp), PINTU_HARNESS_CLOUDFLARED: fakeCloudflared(), PINTU_HARNESS_ENABLE_MS: "800" } });
  const launch = await hs.start();
  await hs.touchID("approve", 100); // a quick (simulated) Touch ID
  const browser = await launching;
  const desk = await browser.newContext({ viewport: { width: 1180, height: 900 }, deviceScaleFactor: 2 });
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true,
    userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1" });
  await desk.grantPermissions(["clipboard-read", "clipboard-write"]);
  // Pages check for changes every 0.4 s instead of every few seconds (any
  // faster, and the pages left open together trip Pintu's rate limits).
  for (const ctx of [desk, phone]) await ctx.addInitScript(() => { window.__pintuPoll = 400; });
  // Claude's callback: capture the code instead of leaving for claude.ai.
  const callbacks = [];
  for (const ctx of [desk, phone]) {
    await ctx.route("https://claude.ai/**", (route) => {
      callbacks.push(new URL(route.request().url()));
      route.fulfill({ status: 200, contentType: "text/html", body: "<!doctype html><title>Claude</title><p>Back in Claude (test stand-in).</p>" });
    });
  }

  try {
    // Pintu's window: the size the desktop app opens at.
    const mac = await desk.newPage();
    await mac.setViewportSize({ width: 900, height: 620 });
    watch(mac, "setup");
    await mac.goto(launch);

    // ---------- 1. Go online ----------
    console.log("\n1. Go online");
    await mac.waitForSelector('.rstep.on:has-text("Go online")');
    await shot(mac, "setup-starting");

    await hs.network({ phase: "needs_login" });
    await mac.waitForSelector("text=Sign in to Tailscale");
    await shot(mac, "setup-sign-in");

    // Clicking "Sign in" opens Tailscale (simulated); the page follows.
    const [login] = await Promise.all([desk.waitForEvent("page"), mac.click("a.btn:has-text(\"Sign in to Tailscale\")")]);
    await login.waitForLoadState();
    await login.close();
    await mac.waitForSelector("text=Turn on Funnel in Tailscale");
    await shot(mac, "setup-funnel-checklist");
    const checks = await mac.locator(".checks .row").count();
    assert.equal(checks, 4, "four checks shown at once"); ok("all four checks shown together");

    await hs.network({ phase: "needs_funnel", checks: { magic_dns: true }, enable_url: "-",
      enable_text: "Funnel isn't enabled on your tailnet. Ask a tailnet admin to enable it." });
    await mac.waitForSelector("text=Ask a tailnet admin");
    await shot(mac, "setup-funnel-admin-only");

    await hs.network({ phase: "needs_approval" });
    await mac.waitForSelector("text=Open Tailscale machines");
    await shot(mac, "setup-needs-approval", { full: false });

    await hs.network({ phase: "error", detail: "dial tcp: lookup controlplane.tailscale.com: no such host" });
    await mac.waitForSelector("#pane .callout.err");
    await shot(mac, "setup-error", { full: false });

    // The certificate wait counts up, and explains itself after 90 s.
    await hs.network({ phase: "certificate", checks: { magic_dns: true, https: true, funnel: true } });
    await mac.waitForSelector("#cert-elapsed");
    await mac.waitForFunction(() => /\d+ s/.test(document.getElementById("cert-elapsed").textContent));
    // Between attempts it says so, instead of counting up.
    await hs.network({ phase: "certificate", checks: { magic_dns: true, https: true, funnel: true }, cert_attempt: 2, cert_retry_at: Math.floor(Date.now() / 1000) + 9 });
    await mac.waitForSelector("text=checking again in");
    await shot(mac, "setup-certificate-retry", { full: false });
    await hs.network({ phase: "certificate", checks: { magic_dns: true, https: true, funnel: true }, cert_attempt: 3 });
    await mac.waitForFunction(() => /^Getting it · \d+ s$/.test(document.getElementById("cert-row").textContent));
    assert.match(await mac.locator("#cert-progress").getAttribute("class"), /busy/);
    ok("certificate wait tells asking from waiting to retry");
    await mac.clock.install();
    await mac.clock.fastForward("01:35");
    await mac.waitForSelector("text=Taking longer than usual", { timeout: 5000 });
    assert.match(await mac.locator("#cert-row").textContent(), /^Still trying · 1 min/);
    await shot(mac, "setup-certificate-slow");
    ok("certificate wait shows a counter and a long-wait note");

    await hs.network({ phase: "needs_funnel", checks: { magic_dns: true } });
    await mac.waitForSelector("text=Turn on Funnel in Tailscale");
    await mac.click("text=Set it up yourself");
    await shot(mac, "setup-funnel-manual");
    const [enable] = await Promise.all([desk.waitForEvent("page"), mac.click("a.btn:has-text(\"Turn on Funnel in Tailscale\")")]);
    await enable.close();
    await mac.waitForSelector("#cert-elapsed");
    await shot(mac, "setup-certificate");
    await mac.waitForSelector('.rstep.done:has-text("Go online")', { timeout: 10000 });
    ok("online after the one-click link");

    // ---------- 2. Connect Claude ----------
    console.log("\n2. Connect Claude");
    await mac.waitForSelector('.rstep.on:has-text("Connect Claude")');
    await shot(mac, "setup-claude");
    const mcpURL = await mac.locator("#pane .urlbox code").first().textContent();
    assert.match(mcpURL, /^http:\/\/localhost:8811\/mcp\//);

    // Claude: discover, register and open the consent page in the browser.
    const unauth = await fetch(mcpURL, { method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream" }, body: "{}" });
    assert.equal(unauth.status, 401); assert.match(unauth.headers.get("www-authenticate"), /resource_metadata/);
    const clientID = await registerClient(hs.origin);
    const az = authorizeURL(hs.origin, clientID, mcpURL);
    const consent = await desk.newPage();
    watch(consent, "consent");
    await consent.goto(az.url);
    await consent.waitForSelector("#view-consent:not([hidden])");
    await shot(consent, "consent-no-passkey-desktop");

    // The setup page shows the same request inline; approve with Touch ID.
    await mac.bringToFront();
    await mac.waitForSelector(".req");
    const consentCode = await consent.locator("#code").getAttribute("data-code");
    assert.equal(await mac.locator(".req .keys").getAttribute("aria-label"), "Verification code " + consentCode, "same code on both pages"); ok("same verification code on the connect page and in Pintu");
    await shot(mac, "setup-claude-request");
    await mac.click(`.req >> text=Approve with ${W.local}`);
    await consent.waitForURL(/claude\.ai/, { timeout: 10000 });
    const cb = callbacks.at(-1);
    assert.equal(cb.searchParams.get("state"), az.state);
    const tokens = await exchangeCode(hs.origin, clientID, cb.searchParams.get("code"), az.verifier, mcpURL);
    const claude = new MCP(mcpURL, tokens.access_token);
    await claude.init();
    ok("Claude connected via OAuth (Touch ID on the setup page)");
    await consent.close();
    await mac.waitForSelector('.rstep.done:has-text("Connect Claude")');

    // ---------- 3. Passkey ----------
    console.log("\n3. Passkey");
    await mac.waitForSelector('.rstep.on:has-text("Add a passkey")');
    // The phone's QR code is ready at once (no click needed).
    await mac.waitForSelector(".choice .qr img");
    await shot(mac, "setup-passkey-qr");
    await mac.click(`text=Create a passkey on ${W.computer}`);
    await shot(mac, "setup-passkey-mac");

    // On this Mac: a new tab opens the enrolment page; create the passkey there.
    let enrollPage;
    desk.once("page", (p) => { enrollPage = p; });
    await mac.click(".choice .detail >> text=Create a passkey");
    for (let i = 0; i < 50 && !enrollPage; i++) await sleep(100);
    assert.ok(enrollPage, "enrolment tab opened");
    watch(enrollPage, "enroll");
    const macAuth = await authenticator(enrollPage);
    await enrollPage.waitForSelector("#view-enroll:not([hidden])");
    await shot(enrollPage, "enroll-mac");
    await enrollPage.click("#enroll-btn");
    await enrollPage.waitForSelector("#view-created:not([hidden])");
    await shot(enrollPage, "enroll-mac-created", { full: false });
    const appURL = enrollPage.url();
    const creds = await macAuth.credentials();
    assert.equal(creds.length, 1);
    await enrollPage.close();
    await mac.bringToFront();

    // ---------- 4. Permissions (macOS) ----------
    if (process.platform === "darwin") {
      console.log("\n4. Permissions");
      await mac.waitForSelector('.rstep.on:has-text("Permissions")');
      // (The harness's folders are in a made-up home: no real prompts.)
      assert.equal(await mac.locator('.row:has-text("Not asked yet")').count(), 3, "three folders, not asked yet");
      await shot(mac, "setup-permissions");
      await mac.click('button:text-is("Allow common folders")');
      await mac.waitForFunction(() => document.querySelectorAll(".perm-act .stxt.ok").length === 3);
      await mac.click('button:has-text("Want Full Disk Access instead?")');
      await mac.waitForSelector("text=Open Full Disk Access");
      await shot(mac, "setup-permissions-folders");
      ok("permissions step: the common folders asked one by one, each row live");
      // Screen Recording (simulated): asked, then turned on in Settings; the
      // row follows by itself, and the step completes.
      await mac.click('button:text-is("Open Screen Recording")');
      await mac.waitForSelector("text=Checking automatically…");
      await shot(mac, "setup-permissions-screen-waiting");
      await hs.screen(true);
      ok("screen recording: asked, and noticed once it's on");
    }
    await mac.waitForSelector("text=Pintu is ready");
    await shot(mac, "setup-done");
    ok("passkey created on this Mac; setup finished");

    // ---------- the first unlock, approved on the phone ----------
    console.log("\nFirst unlock");
    await mac.click("text=Open Dashboard");
    await mac.waitForSelector('.navi.on:has-text("All activity")');
    await mac.waitForSelector(".locked-bar");
    await shot(mac, "dashboard-empty");
    // Locked: every tool says so.
    let res = await claude.call("run_command", { command: "id" });
    assert.ok(res.isError && res.text.startsWith("Pintu is locked for Claude."), res.text);
    ok("locked: tools refuse until Pintu is unlocked");

    res = await claude.call("unlock", { reason: "List what's on the Desktop" });
    assert.ok(!res.isError, res.text);
    const link = res.text.match(/Unlock link: (\S+)/)[1];
    const code1 = res.text.match(/Verification code: (\S+)/)[1];
    const chat = res.text.match(/pintu_chat: (\S+)/)?.[1];
    assert.ok(chat && /Then stop/.test(res.text), "the chat's ID, and stop: " + res.text);
    assert.match(link, /\/r\/req_/); ok("unlock gives a per-request link: " + link.replace(/req_.*/, "req_…"));
    // The new request is selected in the window by itself.
    await mac.waitForSelector(".req");
    assert.equal(await mac.locator(".navi.on .t").textContent(), "List what's on the Desktop");
    await shot(mac, "dashboard-pending");
    // The tray panel (in the app it opens by itself for a new request).
    const panel = await desk.newPage();
    await panel.setViewportSize({ width: 360, height: 460 });
    watch(panel, "panel");
    await panel.goto(new URL("/panel", mac.url()).href);
    await panel.waitForSelector(".mod.req");
    await shot(panel, "panel-request", { full: false });

    const p1 = await phone.newPage();
    watch(p1, "request");
    const a1 = await authenticator(p1, creds);
    await p1.goto(link);
    await p1.waitForSelector("#view-pending:not([hidden])");
    await p1.click('.idle-pick button:text-is("15 min")');
    await shot(p1, "request-phone");
    // "Done" too early: the call points at the waiting request.
    res = await claude.call("run_command", { pintu_chat: chat, command: "id" });
    assert.ok(res.isError && res.text.includes(`unlock request ${code1} is waiting`) && res.text.includes(link), "call before approving: " + res.text);
    ok("a call before approving points back at the waiting request (no second request)");
    await p1.click("#p-approve");
    await p1.waitForSelector("#view-done:not([hidden])");
    // No phone runs Pintu from its Home Screen yet: offered, under "Unlocked".
    await p1.waitForSelector("#home-offer:not([hidden])");
    await shot(p1, "request-phone-approved");
    ok("after unlocking on the phone, the page offers Pintu on the Home Screen");
    // Approved: Claude's next call simply works, as its chat, with the
    // chosen 15 minutes. No second unlock call.
    res = await claude.call("run_command", { pintu_chat: chat, command: "echo unlocked" });
    assert.ok(!res.isError && res.text.includes("unlocked"), "call after approving: " + res.text);
    const st1 = await mac.evaluate(() => fetch("/api/state").then((r) => r.json()));
    assert.ok((st1.sessions || []).some((x) => x.idle_seconds === 900), "15 minutes: " + JSON.stringify(st1.sessions));
    ok("approving on the phone unlocked Claude: its next call worked, with the chosen 15 minutes (the second choice)");
    // Every step is in Pintu's log with its timing, the phone's included
    // (which the phone sends just after approving).
    for (let i = 0; i < 50 && !readFileSync(join(hs.dir, "pintu.log"), "utf8").includes("phone timings"); i++) await sleep(100);
    const timeline = execFileSync("go", ["run", "./scripts/unlocktimeline", hs.dir], { cwd: root }).toString();
    for (const step of ["Claude asked to unlock", "unlock page opened", "passkey started", "approved with a passkey", "on the phone: page load", "Claude continued"]) {
      assert.ok(timeline.includes(step), "timeline has " + step + ":\n" + timeline);
    }
    ok("the unlock's timeline is in the log: " + timeline.trim().split("\n").length + " lines");

    // Some activity: no token anywhere.
    await claude.call("run_command", { pintu_chat: chat, command: "ls ~/Desktop | head -5" });
    await claude.call("run_command", { pintu_chat: chat, command: "git status --short" , cwd: root });
    await claude.call("read_file", { pintu_chat: chat, path: join(root, "README.md"), max_bytes: 200 });
    await claude.call("write_file", { pintu_chat: chat, path: join(hs.dir, "note.txt"), content: "hello\n" });
    await claude.call("run_command", { pintu_chat: chat, command: "false" });
    // Once unlocked, the window shows it, with what Claude did.
    await mac.waitForSelector(".counters");
    await mac.waitForFunction(() => document.querySelectorAll(".log-tbl .tr").length >= 7);
    await mac.waitForFunction(() => [...document.querySelectorAll(".counter b")].map((b) => b.textContent).join() === "4,1,1", null, { timeout: 5000 })
      .catch(() => {});
    const counts = await mac.locator(".counter b").allTextContents();
    assert.deepEqual(counts, ["4", "1", "1"], "unlock counters: 4 commands, 1 read, 1 write");
    await shot(mac, "dashboard-session");
    ok("the unlock's own ledger and counters");
    // A second chat while Claude is unlocked: its own ID at once, its own log.
    res = await claude.call("unlock", { reason: "Clean up Downloads" });
    const chat2 = res.text.match(/pintu_chat: (\S+)/)?.[1];
    assert.ok(res.text.startsWith("Pintu is already unlocked for Claude") && chat2 && chat2 !== chat, res.text);
    await claude.call("run_command", { pintu_chat: chat2, command: "ls ~/Downloads | head -3" });
    res = await claude.call("run_command", { command: "id" });
    assert.ok(res.isError && res.text.startsWith("This tool needs pintu_chat"), "no chat ID: " + res.text);
    await mac.waitForSelector('.navi:has-text("Clean up Downloads")');
    await mac.click('.navi:has-text("Clean up Downloads")');
    await mac.waitForSelector('.log-tbl .tr code:text("ls ~/Downloads | head -3")');
    assert.equal(await mac.locator(".log-tbl .tr").count(), 1, "only this chat's activity");
    await shot(mac, "dashboard-chat");
    ok("each chat gets its own ID and its own log; a call without one is told how");
    await mac.click('.navi:has-text("All activity")');
    await mac.waitForSelector(".log-tbl .tr code");
    await shot(mac, "dashboard-activity");
    await mac.click('.seg >> text=Commands');
    await mac.waitForFunction(() => [...document.querySelectorAll(".log-tbl .tr .c-act")].every((e) => e.textContent.trim() === "Ran" || e.textContent.trim() === "Refused"));
    // Five ran; the two tried while locked (before unlocking, and before
    // approving) show as refused.
    assert.deepEqual((await mac.locator(".log-tbl .tr .c-act").allTextContents()).map((t) => t.trim()), ["Ran", "Ran", "Ran", "Ran", "Ran", "Refused", "Refused"]);
    await mac.fill("#all-search", "git status");
    await mac.waitForFunction(() => document.querySelectorAll(".log-tbl .tr").length === 1);
    await shot(mac, "dashboard-activity-filtered");
    await mac.fill("#all-search", "");
    await mac.click('.seg >> text=All');
    ok("activity filters and search");
    await panel.waitForSelector(".mod.sessions .row");
    await shot(panel, "panel-sessions", { full: false });
    // Lock from the panel; it then offers to unlock.
    await panel.click(".mod.sessions >> text=Lock now");
    await panel.waitForSelector(".mod.locked");
    await shot(panel, "panel-locked", { full: false });
    res = await claude.call("read_file", { pintu_chat: chat, path: "x" });
    assert.ok(res.isError && res.text.startsWith("Pintu is locked for Claude."), res.text);
    ok("locked from the panel; Claude is refused at once");
    await panel.close();

    // ---------- request page states ----------
    console.log("\nRequest page states");
    res = await claude.call("unlock", { reason: "Deploy the site" });
    let link2 = res.text.match(/Unlock link: (\S+)/)[1];
    const p2 = await phone.newPage();
    watch(p2, "request2");
    await p2.goto(link2);
    await p2.waitForSelector("#view-pending:not([hidden])");
    await p2.click("#show-other");
    await p2.waitForSelector("#ways:not([hidden])");
    await shot(p2, "request-other-ways");
    // Unlock on the Mac (Touch ID): the phone page follows.
    await mac.bringToFront();
    await mac.waitForSelector(".req");
    await mac.click(`.req >> text=Unlock with ${W.local}`);
    await p2.waitForSelector("text=Already unlocked", { timeout: 8000 });
    await shot(p2, "request-already-approved");
    ok("request page notices an approval made with Touch ID");
    // That approval unlocked Claude; lock again for the next requests.
    res = await claude.call("lock", { pintu_chat: chat });
    assert.ok(res.text.startsWith("Pintu is now locked"), "approval with Touch ID unlocked Claude: " + res.text);

    res = await claude.call("unlock", { reason: "Something you'll deny" });
    link2 = res.text.match(/Unlock link: (\S+)/)[1];
    await p2.goto(link2);
    await p2.click("#p-deny");
    await p2.waitForSelector("#d-title:text('Denied')");
    await shot(p2, "request-denied");

    await p2.goto(hs.origin + "/r/req_aaaaaaaaaaaaaaaaaaaaaaaaaa");
    await p2.waitForSelector("text=Request not found");
    await shot(p2, "request-not-found");

    // Desktop browser without a passkey: the other ways show. (Asked
    // through the harness: Claude can ask 5 times at once, and the steps
    // below need it to.)
    link2 = await hs.request("Run the tests");
    const d2 = await desk.newPage();
    watch(d2, "request-desktop");
    await d2.goto(link2);
    await d2.waitForSelector("#view-pending:not([hidden])");
    await shot(d2, "request-desktop");
    await d2.click("#p-deny");
    await d2.close();

    // ---------- phone dashboard ----------
    console.log("\nPhone page");
    const p3 = await phone.newPage();
    watch(p3, "phone");
    const a3 = await authenticator(p3, await a1.credentials());
    await p3.goto(appURL);
    await p3.waitForSelector("#view-locked:not([hidden])");
    await shot(p3, "phone-locked");
    res = await claude.call("unlock", { reason: "Check disk space" });
    await p3.click("#unlock-btn");
    await p3.waitForSelector("#view-dashboard:not([hidden])", { timeout: 8000 }).catch(async (e) => {
      throw new Error("unlock failed: " + await p3.locator("#unlock-msg").textContent());
    });
    await p3.waitForSelector("#pending-list .panel");
    // Claude is asking: its request is the one way to unlock it (no second
    // button, no second idle choice).
    await p3.waitForSelector("#door >> text=Claude asked to unlock it: see above.");
    assert.equal(await p3.locator("#door button").count(), 0, "no door button while Claude's request waits");
    assert.equal(await p3.locator(".idle-pick").count(), 1, "one idle choice");
    await shot(p3, "phone-dashboard");
    ok("a waiting request is the only unlock button on the phone");
    await p3.click('#pending-list button:text-is("Unlock")');
    await p3.waitForSelector("text=Unlocked. Tell Claude you've unlocked to continue.");
    res = await claude.call("unlock", { request_id: res.text.match(/request_id: (\S+)/)[1] });
    assert.ok(res.text.startsWith("Pintu is unlocked for Claude"), res.text);
    await p3.waitForSelector("#door >> text=Unlocked for Claude");
    await shot(p3, "phone-unlocked");
    ok("unlocked from the phone dashboard");
    // Reopened later: still signed in on this phone (no passkey to look);
    // only unlocking asks for it.
    await p3.reload();
    await p3.waitForSelector("#view-dashboard:not([hidden])");
    ok("the phone stays signed in: reopening Pintu needs no passkey");
    // Lock from the phone, then unlock right there for Claude.
    await p3.click("#door >> text=Lock now");
    await p3.waitForSelector("#door >> text=Unlock for Claude");
    await shot(p3, "phone-locked-door");
    await p3.click("#door >> text=Unlock for Claude");
    await p3.waitForSelector("#door >> text=Unlocked for Claude");
    res = await claude.call("run_command", { pintu_chat: chat, command: "echo from the phone" });
    assert.ok(!res.isError, res.text);
    ok("locked and unlocked from the phone; Claude follows");

    // ---------- Pintu on the Home Screen ----------
    console.log("\nPintu on the Home Screen");
    const iphone = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true, userAgent: await p3.evaluate(() => navigator.userAgent) };
    // Each "phone" gets the passkey as the last one left it (its signature
    // counter only goes up). Pages that poll are closed when done, so as
    // not to trip Pintu's rate limits.
    let lastCreds = await a3.credentials();
    await p3.close();
    const newPhone = async (init) => {
      const ctx = await browser.newContext(iphone);
      await ctx.addInitScript(() => { window.__pintuPoll = 400; });
      if (init) await ctx.addInitScript(init);
      const pg = await ctx.newPage();
      const auth = await authenticator(pg, lastCreds);
      pg.done = async () => { lastCreds = await auth.credentials(); await ctx.close(); };
      return pg;
    };
    // After unlocking from Claude's link on a phone: "Show me how" goes to
    // the phone page, signed in (no second passkey), with the steps on top.
    await claude.call("lock", {});
    const p5 = await newPhone();
    watch(p5, "home-offer");
    await p5.goto(await hs.request("Tidy the Desktop"));
    await p5.click("#p-approve");
    await p5.waitForSelector("#home-offer:not([hidden])");
    await p5.click("#home-add");
    await p5.waitForSelector("#view-dashboard:not([hidden])");
    assert.ok(p5.url().startsWith(appURL) && p5.url().endsWith("#home"), p5.url());
    await p5.waitForSelector("#home-guide:not([hidden]) >> text=Add to Home Screen");
    await shot(p5, "phone-home-guide");
    await p5.click("#home-guide >> text=Done");
    await p5.waitForSelector("#home-guide", { state: "hidden" });
    assert.equal(new URL(p5.url()).hash, "");
    ok("the offer opens the phone page signed in, with the Home Screen steps");
    await p5.done();
    // Claude's link: a QR code on the computer; on the phone, the passkey,
    // then the phone page with the steps.
    res = await claude.call("phone_link", { pintu_chat: chat });
    assert.ok(!res.isError && /\[Open Pintu on your phone\]\(http:\/\/localhost:8811\/h\/[\w-]{22}\)/.test(res.text), res.text);
    const homeLink = res.text.match(/\((http:\/\/localhost:8811\/h\/[\w-]+)\)/)[1];
    assert.ok(!res.text.includes(new URL(appURL).pathname), "the phone page's address stays out of the chat");
    const d3 = await desk.newPage();
    watch(d3, "home-link-desktop");
    await d3.goto(homeLink);
    await d3.waitForSelector("#view-computer:not([hidden]) #qr[src^='data:image/']");
    await shot(d3, "home-link-desktop");
    await d3.close();
    const p6 = await newPhone();
    watch(p6, "home-link");
    await p6.goto(homeLink);
    await p6.waitForSelector("#view-phone:not([hidden])");
    await shot(p6, "home-link-phone");
    await p6.click("#open-btn");
    await p6.waitForSelector("#view-dashboard:not([hidden])");
    await p6.waitForSelector("#home-guide:not([hidden])");
    ok("Claude's phone link: a QR code on the computer, the phone page after the passkey on the phone");
    await p6.done();
    // Opened from the Home Screen: no steps, one sign-in, and from then on
    // Claude's unlock message mentions it.
    const p7 = await newPhone(() => Object.defineProperty(Navigator.prototype, "standalone", { get: () => true }));
    watch(p7, "home-screen");
    await p7.goto(appURL + "#home");
    await p7.waitForSelector("#view-locked:not([hidden])");
    assert.ok(await p7.locator("#home-guide").isHidden(), "no steps on the Home Screen");
    await p7.click("#unlock-btn");
    await p7.waitForSelector("#view-dashboard:not([hidden])");
    await claude.call("lock", {});
    res = await claude.call("unlock", { reason: "Back up the photos" });
    assert.ok(res.text.includes("they can unlock from Pintu on their phone's Home Screen, by opening the link"), res.text);
    await p7.waitForSelector("#pending-list .panel");
    await p7.click('#pending-list button:text-is("Unlock")');
    await p7.waitForSelector("#door >> text=Unlocked for Claude");
    res = await claude.call("run_command", { pintu_chat: chat, command: "echo from the Home Screen" });
    assert.ok(!res.isError, res.text);
    ok("from the Home Screen: signed in once, Claude's message mentions it, unlocked there");
    await p7.done();
    const p8 = await phone.newPage();
    watch(p8, "home-link-gone");
    await p8.goto(hs.origin + "/h/AAAAAAAAAAAAAAAAAAAAAA");
    await p8.waitForSelector("#d-title:text('Link expired')");
    await shot(p8, "home-link-expired");
    await p8.close();

    // ---------- consent page with a passkey, and from the phone ----------
    console.log("\nConnect page with a passkey");
    const az2 = authorizeURL(hs.origin, clientID, mcpURL);
    const c2 = await desk.newPage();
    watch(c2, "consent2");
    await c2.goto(az2.url);
    await c2.waitForSelector("#view-consent:not([hidden])");
    await c2.waitForSelector("#ways:not([hidden])");
    await shot(c2, "consent-with-passkey");
    // Approve from the phone via the QR's link.
    const authID = new URL(c2.url()).pathname.split("/").pop();
    const p4 = await phone.newPage();
    watch(p4, "consent-phone");
    await authenticator(p4, lastCreds);
    await p4.goto(hs.origin + "/oauth/consent/" + authID + "?elsewhere=1");
    await p4.waitForSelector("#allow:not([hidden])");
    await shot(p4, "consent-phone");
    await p4.click("#allow");
    await p4.waitForSelector("#done-title:text('Approved')");
    await shot(p4, "consent-phone-approved");
    await c2.waitForURL(/claude\.ai/, { timeout: 8000 });
    assert.ok(!p4.url().includes("claude.ai"), "phone stays on Pintu");
    ok("approved on the phone; the computer's browser went back to Claude");

    // ---------- tools: the owner's MCP servers ----------
    console.log("\nTools");
    await mac.bringToFront();
    await mac.click('.navi:has-text("Tools")');
    await mac.waitForSelector("text=No MCP servers added yet");
    await mac.waitForSelector(".discover");
    assert.match(await mac.locator(".discover").textContent(), new RegExp(`Found 2 MCP servers on ${W.computer}.*From Claude Desktop and Claude Code`));
    await shot(mac, "tools-empty");
    await mac.click("text=Review & import…");
    await mac.waitForSelector("dialog.sheet");
    assert.equal(await mac.locator("dialog.sheet .row.pick.off").count(), 1, "the remote server can't be imported");
    await shot(mac, "tools-import");
    await mac.click("dialog.sheet >> text=Import 2 servers");
    await mac.waitForFunction(() => document.querySelectorAll(".row.srv .dot.ok").length === 2, null, { timeout: 20000 });
    ok("imported two servers from Claude Desktop and Claude Code; both running");
    let listed = (await claude.rpc("tools/list", {})).tools.map((t) => t.name);
    for (const n of ["post_message", "list_channels", "chat__read_file", "notes__post_message", "read_file"]) assert.ok(listed.includes(n), "Claude sees " + n + ": " + listed);
    const post = (await claude.rpc("tools/list", {})).tools.find((t) => t.name === "post_message");
    assert.equal(post.title, "Chat: Post message");
    assert.ok(!JSON.stringify(post.inputSchema).includes("session_token"), "native schema");
    ok("Claude sees the servers' tools by name, with their own schemas; clashes are renamed");
    await mac.click('.srv-main:has-text("Chat")');
    await mac.waitForSelector("text=Exposed as chat__read_file to avoid a name clash with Pintu.");
    await shot(mac, "tools-server");
    // Turning a tool off takes it away from Claude.
    await mac.locator('.tool:has-text("Delete message") input').click();
    await mac.waitForSelector('.tool.off:has-text("Delete message")');
    listed = (await claude.rpc("tools/list", {})).tools.map((t) => t.name);
    assert.ok(!listed.includes("delete_message") && listed.includes("notes__delete_message"), "switched-off tool gone: " + listed);
    ok("a tool switched off is gone from Claude's list");
    // Its env secret stays hidden until Touch ID.
    await mac.click('.srv-body >> text=Edit');
    await mac.waitForSelector("dialog.sheet");
    assert.equal(await mac.locator("dialog.sheet .kv-row .v").inputValue(), "");
    await mac.click("dialog.sheet >> text=Show saved values");
    await mac.waitForFunction(() => document.querySelector("dialog.sheet .kv-row .v").value === "s3cret-token");
    await mac.click("dialog.sheet >> text=Cancel");
    ok("saved secrets show only after Touch ID");
    // Add one by pasting its command.
    await mac.click("text=Add server");
    await mac.locator("dialog.sheet textarea").fill(`CAL_TOKEN=abc ${fakemcp} -name calendar`);
    await mac.locator("dialog.sheet textarea").dispatchEvent("paste");
    await mac.waitForSelector("text=Filled in from your pasted command.");
    assert.equal(await mac.locator("dialog.sheet .kv-row").count(), 1);
    await mac.locator("dialog.sheet .field input").first().fill("Calendar");
    await shot(mac, "tools-add");
    await mac.click("dialog.sheet >> text=Test & add");
    await mac.waitForSelector("dialog.sheet", { state: "detached", timeout: 20000 });
    await mac.waitForSelector('.srv-main:has-text("Calendar")');
    ok("added a server by pasting its command");
    // One that can't start: a clear error, and a way to save it anyway.
    await mac.click("text=Add server");
    await mac.locator("dialog.sheet textarea").fill("pintu-no-such-mcp-xyz --stdio");
    await mac.locator("dialog.sheet textarea").dispatchEvent("paste");
    await mac.waitForSelector("text=Filled in from your pasted command.");
    await mac.click("dialog.sheet >> text=Test & add");
    await mac.waitForSelector("text=Couldn't find “pintu-no-such-mcp-xyz”");
    assert.ok(await mac.locator("dialog.sheet >> text=Save anyway").isVisible());
    await shot(mac, "tools-add-failed");
    await mac.click("dialog.sheet >> text=Cancel");
    ok("a server that can't start says why");
    // Claude hasn't fetched the new list yet: Pintu says so until it does.
    await mac.waitForSelector("text=Claude hasn't picked up your latest tool changes yet.");
    await shot(mac, "tools-stale");
    await claude.rpc("tools/list", {});
    await mac.waitForSelector("text=Claude hasn't picked up", { state: "detached", timeout: 8000 });
    ok("the refresh note goes away once Claude lists the tools");
    // Claude manages the servers too: adds one by its command (its secret
    // never comes back), looks at it, removes it.
    res = await claude.call("add_mcp_server", { pintu_chat: chat, command: `${fakemcp} -name weather`, env: { WEATHER_KEY: "w-secret-123" } });
    assert.ok(!res.isError && res.text.startsWith("Added “Weather” to Pintu, and it works: 4 tools") && res.text.includes("WEATHER_KEY set (values hidden)") && !res.text.includes("w-secret-123"), res.text);
    await mac.waitForSelector('.srv-main:has-text("Weather")');
    res = await claude.call("mcp_servers", { pintu_chat: chat });
    assert.match(res.text, /Pintu runs 4 MCP servers:[\s\S]*• Weather: running, 4 tools/);
    res = await claude.call("mcp_servers", { pintu_chat: chat, server: "weather" });
    assert.ok(res.text.includes("Environment: WEATHER_KEY (values hidden)") && !res.text.includes("w-secret-123"), res.text);
    res = await claude.call("remove_mcp_server", { pintu_chat: chat, server: "Weather" });
    assert.ok(!res.isError && res.text.startsWith("Removed “Weather” from Pintu"), res.text);
    await mac.waitForSelector('.srv-main:has-text("Weather")', { state: "detached" });
    ok("Claude added, looked at and removed a server; its secret never came back");
    // Claude uses a routed tool while unlocked; locked, it can't.
    res = await claude.call("post_message", { pintu_chat: chat, channel: "pintu", text: "Deploy is done" });
    assert.ok(!res.isError && res.text === "Posted to #pintu: Deploy is done", res.text);
    await claude.call("lock", {});
    res = await claude.call("list_channels", { pintu_chat: chat });
    assert.ok(res.isError && res.text.startsWith("Pintu is locked for Claude."), "locked, no call: " + res.text);
    await mac.click('.navi:has-text("All activity")');
    await mac.click(".seg >> text=Tools");
    await mac.waitForSelector('.log-tbl .tr:has-text("Post message")');
    assert.match(await mac.locator(".log-tbl .tr").first().textContent(), /Chat.*Post message.*channel="pintu"/);
    assert.equal(await mac.locator('.log-tbl .tr:has-text("Added"):has-text("Weather")').count(), 1, "Claude's add is in the activity log");
    await shot(mac, "activity-tools");
    ok("a routed call runs while unlocked and shows in the activity log");
    await mac.click('.navi:has-text("Tools")');
    if (await mac.locator('.srv-main:has-text("Calendar")').getAttribute("aria-expanded") !== "true") await mac.click('.srv-main:has-text("Calendar")');
    await mac.click('.srv-body:has-text("calendar") >> text=Remove');
    await mac.click("dialog.ask button.primary");
    await mac.waitForSelector('.srv-main:has-text("Calendar")', { state: "detached" });
    ok("removed a server");

    // ---------- settings ----------
    console.log("\nSettings");
    await mac.bringToFront();
    await mac.click(".navi.settings-row");
    await mac.waitForSelector("text=Ways to unlock");
    await shot(mac, "settings");
    if (process.platform === "darwin") {
      const perms = mac.locator(".sec", { has: mac.locator(".sec-h > span", { hasText: /^Permissions$/ }) });
      await perms.scrollIntoViewIfNeeded();
      assert.equal(await perms.locator(".stxt.ok").count(), 4, "three folders and screen recording allowed");
      assert.equal(await perms.locator('button:text-is("Allow all")').count(), 0, "nothing left to ask");
      await shot(mac, "settings-permissions");
      ok("Settings → Permissions shows what's allowed");
    }
    // Updates: each state of the updater, put into the page's own state.
    // (test/update/run.mjs updates a real app.)
    {
      const base = { supported: true, phase: "idle", download_url: "https://pintu.computer", percent: 0, auto: true, checked_at: new Date().toISOString() };
      let update = base;
      const posted = [];
      await mac.route("**/api/state", async (route) => {
        const resp = await route.fetch();
        await route.fulfill({ response: resp, json: { ...await resp.json(), update } });
      });
      await mac.route("**/api/update/*", (route) => { posted.push(route.request().url().split("/").pop()); return route.fulfill({ json: update }); });
      const sees = async (name, u, text) => {
        update = { ...base, ...u };
        await mac.locator("#sec-updates", { hasText: text }).waitFor();
        await mac.locator("#sec-updates").scrollIntoViewIfNeeded();
        await shot(mac, "settings-update-" + name, { full: false });
      };
      await sees("none", {}, "Up to date");
      const found = { phase: "available", version: "9.0.0", notes_url: "https://github.com/parsadotsh/pintu/releases/tag/v9.0.0" };
      await sees("available", found, "Pintu 9.0.0 is available.");
      await mac.waitForSelector(".update-row:has-text('Pintu 9.0.0 is available')");
      await mac.click("#sec-updates >> text=Update…");
      await mac.waitForSelector("text=Update to Pintu 9.0.0?");
      await shot(mac, "settings-update-confirm", { full: false });
      await mac.click("dialog button:has-text('Update')");
      await sees("downloading", { ...found, phase: "downloading", percent: 42 }, "42%");
      assert.ok(posted.includes("install"), "Update didn't install");
      await sees("failed", { ...found, error: "Couldn't update. Nothing was changed. Try again, or download it from pintu.computer." }, "Nothing was changed");
      await sees("manual", { ...found, manual: "To update, quit Pintu, move it to Applications, and open it from there." }, "move it to Applications");
      await sees("rolled-back", { ...found, last: { version: "9.0.0", ok: false } }, "wasn't installed");
      update = { ...base, last: { version: "9.0.0", ok: true, permissions: true } };
      await mac.click(".update-row:has-text('Allow macOS permissions again')");
      assert.ok(posted.includes("seen"), "the notice about permissions stays");
      update = { ...base, last: { version: "9.0.0", ok: true } };
      await mac.waitForSelector("text=Updated to Pintu 9.0.0.");
      await mac.unroute("**/api/state");
      await mac.unroute("**/api/update/*");
      await mac.waitForSelector("#sec-updates >> text=This copy doesn't look for updates.");
      ok("Settings → Updates: every state");
    }
    await mac.fill("#settings-search", "passkey");
    await mac.waitForFunction(() => !document.body.innerText.includes("Erase Pintu"));
    await shot(mac, "settings-search");
    await mac.fill("#settings-search", "");
    await mac.waitForSelector("text=Erase Pintu…");
    ok("settings search");
    await mac.click('button:text-is("Set up")');
    await mac.waitForSelector(".row.inset .qr img");
    const secret = (await mac.locator(".row.inset .urlbox code").textContent()).replace(/\s/g, "");
    await shot(mac, "settings-totp-setup");
    await mac.fill(".inline-form input", totp(secret));
    await mac.click(".inline-form >> text=Confirm");
    await mac.waitForSelector("text=Authenticator app is active");
    ok("authenticator app set up");
    // A code given up front unlocks at once.
    // (The confirmation used this 30-second step's code, and codes work
    // once: move Pintu's clock to the next step instead of waiting for it.)
    await hs.clock(30000);
    res = await claude.call("unlock", { totp_code: totp(secret, Date.now() + hs.offset) });
    assert.ok(!res.isError && res.text.startsWith("Pintu is unlocked for Claude (approved with an authenticator code)"), res.text);
    ok("a code given up front unlocks at once");
    await mac.click("text=Advanced sign-in options");
    await mac.waitForSelector(".modes");
    await shot(mac, "settings-advanced");
    await mac.click("text=Erase Pintu…");
    await mac.waitForSelector("dialog.ask");
    await shot(mac, "settings-erase-confirm", { full: false });
    await mac.click("dialog.ask >> text=Cancel");

    // Phone QR from settings.
    await mac.click("text=Connect a phone");
    await mac.waitForSelector(".row.inset .qr img");
    await shot(mac, "settings-add-phone");
    // Pintu on a phone that has the passkey already: its own QR code.
    await mac.click('.row:has-text("Pintu on your phone") >> text=Show QR code');
    await mac.waitForSelector(".row.inset:has-text('confirm with your passkey') .qr img");
    assert.equal(await mac.locator(".row.inset .qr img").count(), 1, "one QR code at a time");
    assert.match(await mac.locator(".row.inset").textContent(), /Home Screen/);
    await shot(mac, "settings-phone-home");
    ok("Settings → Pintu on your phone: a QR code for the Home Screen page");

    // ---------- other ways to go online ----------
    // (Last before Erase: moving to a new address locks everything, disconnects
    // Claude and removes passkeys, as it should.)
    console.log("\nOther ways to go online");
    // Pages on the old address would lose their server.
    for (const pg of phone.pages()) await pg.close();
    await mac.bringToFront();
    await mac.click(".navi.settings-row");
    await mac.click('.row:has-text("Route") >> text=Change…');
    await mac.waitForSelector("dialog.sheet .route-opt");
    assert.equal(await mac.locator("dialog.sheet .route-opt").count(), 3);
    await shot(mac, "network-chooser");
    await mac.click('dialog.sheet .route-opt:has-text("Your own URL")');
    await mac.waitForSelector("text=Move Pintu to a new address?");
    await shot(mac, "network-move-confirm", { full: false });
    await mac.click("dialog.ask button.primary");
    await mac.waitForSelector("text=Forward HTTPS traffic to this local address:");
    assert.match(await mac.locator(".urlbox code").first().textContent(), /^http:\/\/127\.0\.0\.1:8813$/);
    await mac.locator(".url-in").fill("https://pintu.example.com/mcp");
    await mac.click("text=Verify & go online");
    await mac.waitForSelector("text=Use the domain root only");
    await mac.locator(".url-in").fill("https://down.example.com");
    await mac.click("text=Verify & go online");
    await mac.waitForSelector("text=Couldn't reach down.example.com. Check that your tunnel or proxy is running and forwarding to http://127.0.0.1:8813.");
    await mac.locator(".url-in").fill("https://badcert.example.com");
    await mac.click("text=Verify & go online");
    await mac.waitForSelector("text=The HTTPS certificate for badcert.example.com isn't valid.");
    await shot(mac, "network-proxy-error");
    await mac.locator(".url-in").fill("https://pintu.example.com");
    await mac.click("text=Verify & go online");
    await mac.waitForSelector("text=Reachable at pintu.example.com.");
    await shot(mac, "network-proxy-ready");
    ok("Your own URL: checks the address, says plainly what's wrong, goes online when it works");
    let st = await mac.evaluate(() => fetch("/api/state").then((r) => r.json()));
    assert.equal(st.network.route, "proxy");
    assert.equal(st.passkeys.length, 0, "passkeys removed after the move");
    assert.equal(st.connections.length, 0, "Claude disconnected after the move");
    assert.ok(st.connector.url.startsWith("https://pintu.example.com/mcp/"));
    ok("the move locked everything, disconnected Claude and removed passkeys; the connector URL is new");
    // Cloudflare Tunnel, with a pasted install command.
    await mac.click(".navi.settings-row");
    await mac.click('.row:has-text("Route") >> text=Change…');
    await mac.click('dialog.sheet .route-opt:has-text("Cloudflare Tunnel")');
    await mac.waitForSelector("text=Connect & verify");
    await mac.locator("textarea.paste").fill("sudo cloudflared service install " + tunnelToken);
    await mac.locator("textarea.paste").dispatchEvent("input");
    await mac.waitForSelector("text=Token extracted from your pasted command.");
    await mac.locator('input[aria-label="Public hostname"]').fill("tunnel.example.com");
    await shot(mac, "network-cloudflare-form");
    await mac.click("text=Connect & verify");
    await mac.click("dialog.ask button.primary");
    await mac.waitForSelector("text=Reachable at tunnel.example.com.", { timeout: 20000 });
    await mac.click("text=View tunnel log");
    await mac.waitForSelector(".log-box:has-text('Registered tunnel connection')");
    assert.ok(!(await mac.locator(".log-box").textContent()).includes(tunnelToken), "no token in the log");
    await shot(mac, "network-cloudflare-ready");
    st = await mac.evaluate(() => fetch("/api/state").then((r) => r.json()));
    assert.ok(st.network.route === "cloudflare" && st.network.cloudflare);
    ok("Cloudflare Tunnel: token from a pasted command, cloudflared supervised, address verified, 90 s limits on");
    // And back to Tailscale.
    await mac.click("text=Back to Settings");
    await mac.click('.row:has-text("Route") >> text=Change…');
    await mac.click('dialog.sheet .route-opt:has-text("Tailscale Funnel")');
    await mac.click("dialog.ask button.primary");
    await mac.waitForFunction(() => document.body.innerText.includes("Tailscale Funnel"));
    st = await mac.evaluate(() => fetch("/api/state").then((r) => r.json()));
    assert.equal(st.network.route, "funnel");
    ok("back on Tailscale Funnel");

    // ---------- erase ----------
    console.log("\nErase");
    // Pages on the other "devices" would see Pintu restart under them.
    for (const pg of phone.pages()) await pg.close();
    await mac.click("text=Erase Pintu…");
    await mac.click("dialog.ask >> text=Erase everything");
    await mac.waitForSelector(".erased");
    await shot(mac, "erased", { full: false });
    const launch2 = await hs.waitForLaunch(1);
    const fresh = await desk.newPage();
    watch(fresh, "after-erase");
    await fresh.setViewportSize({ width: 900, height: 620 });
    await fresh.goto(launch2);
    await fresh.waitForSelector('.rstep.on:has-text("Go online")');
    ok("erased and restarted into first run");

    // ---------- WebKit rendering ----------
    console.log("\nWebKit");
    const wk = await webkit.launch().catch(() => null);
    if (!wk) console.log("  (WebKit not installed: npx playwright install webkit)");
    else {
    const wkp = await (await wk.newContext({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3 })).newPage();
    watch(wkp, "webkit");
    await hs.network({ phase: "ready" });
    await wkp.goto(hs.origin + "/r/req_aaaaaaaaaaaaaaaaaaaaaaaaaa");
    await wkp.waitForSelector("text=Request not found");
    await shot(wkp, "webkit-request-not-found");
    await wk.close();
    }
  } finally {
    // Edge can take ~25 s to shut down after this run (it closes in a
    // fraction of a second otherwise); don't wait for it: it's killed when
    // the test exits.
    await Promise.race([browser.close(), sleep(1500)]);
    hs.stop();
  }

  const ignorable = (e) => /Failed to load resource: the server responded with a status of (404|409|403)/.test(e);
  for (const e of consoleErrors.filter((e) => !ignorable(e))) fail("console: " + e);
  console.log(FULL ? `\n${shotN} states audited and screenshotted (light and dark) in ${shots}` : `\n${shotN} states audited (no screenshots; --full for them)`);
  if (failures.length) {
    console.log(`\n${failures.length} problem(s):\n` + failures.map((f) => "  - " + f).join("\n"));
    process.exit(1);
  }
  console.log(`All good in ${Math.round((Date.now() - started) / 1000)} s.`);
  process.exit(0);
}

main().catch((e) => { console.error(e); process.exit(1); });
