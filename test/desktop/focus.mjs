// Window focus (macOS; shows real windows): the setup window stays reachable (Dock / Cmd-Tab) while
// open, comes back when a step finishes elsewhere, and leaves the Dock when
// closed. Uses lsappinfo (no permissions needed).
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
const root = new URL("../..", import.meta.url).pathname;
const bin = join(root, "test", "desktop", ".pintu-desktop-harness");
const ctl = "http://127.0.0.1:8893";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
// With the screen locked, nothing can come to the front: say so rather than fail.
if (/CGSSessionScreenIsLocked"?\s*=\s*(Yes|true)/.test(execFileSync("/bin/sh", ["-c", "ioreg -n Root -d1"]).toString())) {
  console.log("The screen is locked: window focus can't be tested now. Unlock it and run again.");
  process.exit(2);
}
execFileSync("go", ["build", "-tags", "harness", "-o", bin, "./cmd/session-gate"], { cwd: root, stdio: "inherit" });
const dir = mkdtempSync(join(tmpdir(), "pintu-focus-"));
writeFileSync(join(dir, "config.json"), JSON.stringify({ mode: "local", hostname: "maple-4821", local_addr: "localhost:8831" }));
const app = spawn(bin, ["--data-dir", dir, "--secrets", "file"], { env: { ...process.env, PINTU_HARNESS_CONTROL: "127.0.0.1:8893" }, stdio: "ignore" });
const sh = (c) => execFileSync("/bin/sh", ["-c", c]).toString();
const kind = () => (sh("lsappinfo list | grep 'pid = " + app.pid + " '").match(/type="(\w+)"/) || [])[1];
const frontPid = () => +(execFileSync("lsappinfo", ["info", "-only", "pid", execFileSync("lsappinfo", ["front"]).toString().trim()]).toString().match(/pid = (\d+)/) || [])[1];
const post = (p, body) => fetch(ctl + p, { method: "POST", body: body ? JSON.stringify(body) : "" });
let bad = 0;
const check = (what, ok, extra = "") => { console.log((ok ? "  ✓ " : "  ✗ ") + what + (extra ? "  (" + extra + ")" : "")); if (!ok) bad++; };
try {
  for (let i = 0; i < 60; i++) { if ((await fetch(ctl + "/network").catch(() => null))?.ok) break; await sleep(200); }
  await post("/network", { phase: "needs_login" });
  await sleep(2500);
  check("first run: window in front", frontPid() === app.pid, "front " + frontPid());
  check("while open: in the Dock and Cmd-Tab", kind() === "Foreground", kind());
  // Another app takes over (the browser for Tailscale's sign-in).
  execFileSync("open", ["-a", "Finder"]);
  await sleep(1500);
  check("another app in front: Pintu still in the Dock and Cmd-Tab", frontPid() !== app.pid && kind() === "Foreground", kind());
  // The sign-in finishes in the browser; setup moves on by itself.
  await fetch(ctl + "/login");
  await fetch(ctl + "/enable-funnel");
  await sleep(6000);
  check("a step finished elsewhere: Pintu comes back to the front", frontPid() === app.pid, "front " + frontPid());
  // Closing the window: back to a menu-bar app.
  await post("/hide");
  await sleep(1500);
  check("window closed: menu bar only", kind() === "UIElement", kind());
  // Open Pintu (from the menu bar): back in front and in the Dock.
  await post("/show");
  await sleep(1500);
  check("Open Pintu: in front and in the Dock again", frontPid() === app.pid && kind() === "Foreground", kind());
  // (Not checked here: the panel hiding on a click elsewhere. Opening
  // another app from a script isn't a click, and a panel shown without
  // one never takes the focus to lose; simulating clicks needs
  // Accessibility permission.)
} catch (e) { console.log("FAILED", e.message); bad++; }
finally { app.kill(); console.log(bad ? `${bad} problem(s)` : "All good."); process.exitCode = bad ? 1 : 0; }
