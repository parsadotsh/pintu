// Pintu's unlock card (an MCP App) in a stand-in host: checks the MCP Apps
// handshake, what the card shows for each kind of unlock result, its height
// reports, and the Unlock button (ui/open-link), and saves light and dark
// screenshots to test/card/shots/.
//
//   node test/card/run.mjs
import { readFileSync, mkdirSync, rmSync } from "node:fs";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";
import { createServer } from "node:http";

const here = dirname(fileURLToPath(import.meta.url));
const { chromium } = createRequire(join(here, "..", "e2e", "package.json"))("playwright");
const card = readFileSync(join(here, "..", "..", "internal", "mcpserver", "unlockcard.html"), "utf8");
const shots = join(here, "shots");
const server = createServer((req, res) => {
  if (req.url === "/card.html") { res.writeHead(200, { "content-type": "text/html" }); res.end(card); return; }
  const q = new URL(req.url, "http://x").searchParams;
  res.writeHead(200, { "content-type": "text/html" });
  res.end(hostPage(q.get("theme"), JSON.parse(q.get("result")), true));
}).listen(0);
const port = server.address().port;
rmSync(shots, { recursive: true, force: true });
mkdirSync(shots, { recursive: true });

// The host: answers ui/initialize, sends a tool result once initialized,
// records what the card sends.
const hostPage = (theme, result, openLinks) => `<!doctype html><meta name=viewport content="width=device-width">
<body style="margin:0;padding:16px;background:${theme === "dark" ? "#262624" : "#faf9f5"}">
<iframe id=f sandbox="allow-scripts allow-popups" src="http://localhost:${port}/card.html" style="border:0;width:100%;height:0;display:block"></iframe>
<script>
window.log = [];
const f = document.getElementById("f");
addEventListener("message", (e) => {
  if (e.source !== f.contentWindow) return;
  const m = e.data; log.push(m);
  const reply = (result) => f.contentWindow.postMessage({ jsonrpc: "2.0", id: m.id, result }, "*");
  if (m.method === "ui/initialize") reply({ protocolVersion: "2026-01-26", hostInfo: { name: "test", version: "1" },
    hostCapabilities: ${openLinks ? "{ openLinks: {} }" : "{}"},
    hostContext: { theme: "${theme}", displayMode: "inline", platform: "mobile",
      styles: { variables: { "--color-background-primary": "${theme === "dark" ? "#30302E" : "#FFFFFF"}" } } } });
  if (m.method === "ui/notifications/initialized")
    f.contentWindow.postMessage({ jsonrpc: "2.0", method: "ui/notifications/tool-result", params: ${JSON.stringify(result)} }, "*");
  if (m.method === "ui/notifications/size-changed") f.style.height = m.params.height + "px";
  if (m.method === "ui/open-link") { window.opened = m.params.url; reply({}); }
});
</script>`;

const link = "https://maple-4821.tail1234.ts.net/r/req_aaaaaaaaaaaaaaaaaaaaaaaaaa";
const text = (s) => [{ type: "text", text: s }];
const asked = { content: text(`Unlock needed. …\n\nUnlock link: ${link}\nVerification code: AVN-WX6\nrequest_id: req_x`),
  _meta: { "computer.pintu/unlock": { link, code: "AVN-WX6", reason: "Show the latest files in Downloads", app: "Claude" } } };
const cases = [
  { name: "asked", result: asked, shown: true },
  { name: "asked-text-only", result: { content: asked.content }, shown: true },
  { name: "waiting", result: { content: text("Request AVN-WX6 is still waiting for the user to unlock.") }, shown: false },
  { name: "unlocked", result: { content: text("Pintu is unlocked for Claude.") }, shown: false },
  { name: "error", result: { content: text("Too many unlock requests"), isError: true }, shown: false },
];
const problems = [];
const browser = await chromium.launch(process.env.CHANNEL === "chromium" ? {} : { channel: process.env.CHANNEL || "msedge" });
for (const theme of ["light", "dark"]) {
  for (const c of cases) {
    if (theme === "dark" && !c.shown) continue;
    const page = await browser.newPage({ viewport: { width: 390, height: 360 }, deviceScaleFactor: 2, colorScheme: theme });
    await page.goto(`http://127.0.0.1:${port}/?theme=${theme}&result=${encodeURIComponent(JSON.stringify(c.result))}`);
    await page.waitForTimeout(400);
    const log = await page.evaluate(() => window.log);
    const init = log.find((m) => m.method === "ui/initialize");
    if (!init || init.params.protocolVersion !== "2026-01-26" || !init.params.appInfo) problems.push(`${c.name}: no proper ui/initialize`);
    if (!log.some((m) => m.method === "ui/notifications/initialized")) problems.push(`${c.name}: no initialized notification`);
    const h = await page.evaluate(() => parseInt(document.getElementById("f").style.height || "0"));
    if (c.shown !== h > 100) problems.push(`${c.name} (${theme}): height ${h}, want it ${c.shown ? "shown" : "hidden"}`);
    if (c.shown) {
      const frame = page.frames()[1];
      const keys = await frame.evaluate(() => [...document.querySelectorAll(".key")].map((k) => k.textContent).join(""));
      if (keys !== "AVNWX6") problems.push(`${c.name}: code ${keys}`);
      await page.screenshot({ path: join(shots, `${c.name}-${theme}.png`) });
      await frame.click("#open");
      await page.waitForTimeout(200);
      const opened = await page.evaluate(() => window.opened);
      if (opened !== link) problems.push(`${c.name}: Unlock opened ${opened}`);
      if (await frame.isHidden("#note")) problems.push(`${c.name}: no note after Unlock`);
      if (c.name === "asked") await page.screenshot({ path: join(shots, `${c.name}-tapped-${theme}.png`) });
    }
    console.log(`  ${problems.length ? "·" : "✓"} ${c.name} (${theme})`);
    await page.close();
  }
}
await browser.close();
server.close();
if (problems.length) { console.log(problems.map((p) => "  - " + p).join("\n")); process.exit(1); }
console.log("All good. Screenshots in " + shots);
