// Makes the website's pictures from the real thing: the menu-bar panel (from
// the harness build, light and dark), the icon sizes and the share image.
//
//   node site.mjs      → site/public/*.png
import { chromium } from "playwright";
import { join } from "node:path";
import { readFileSync } from "node:fs";
import { build, Harness, MCP, registerClient, authorizeURL, root, sleep } from "./lib.mjs";

const out = join(root, "site", "public");
const bin = join(root, "test", "e2e", ".pintu-harness");
await build(bin);
const h = new Harness(bin, { port: 8841, control: "127.0.0.1:8842" });
const browser = await chromium.launch({ channel: process.env.CHANNEL || "msedge" });
try {
  const page = await (await browser.newContext({ viewport: { width: 360, height: 600 }, deviceScaleFactor: 3 })).newPage();
  await page.goto(await h.start());
  await h.network({ state: "online" }).catch(() => {});
  // A connected Claude, for the request to come from.
  const id = await registerClient(h.origin);
  const mcpURL = (await (await page.request.get(new URL("/api/state", page.url()).href)).json()).connector?.url;
  await fetch(authorizeURL(h.origin, id, mcpURL).url);
  await h.touchID(true, 0);
  await page.goto(new URL("/panel", page.url()).href);
  await page.click('button:has-text("Touch ID")');
  await sleep(1200);
  await h.request("Find the lease in Documents");
  await page.waitForSelector('.mod.req:has-text("Find the lease")');
  const box = await page.locator(".mod.req").boundingBox();
  for (const [scheme, file] of [["light", "panel.png"], ["dark", "panel-dark.png"]]) {
    await page.emulateMedia({ colorScheme: scheme });
    // Just the request, on a transparent page.
    await page.evaluate(() => { document.documentElement.style.background = document.body.style.background = "transparent"; });
    await page.waitForTimeout(150);
    await page.screenshot({ path: join(out, file), omitBackground: true, clip: { x: 0, y: box.y - 6, width: 360, height: box.height + 12 } });
  }

  const icon = "data:image/png;base64," + readFileSync(join(root, "internal/icon/app-mac.png")).toString("base64");
  const full = "data:image/png;base64," + readFileSync(join(root, "internal/icon/app.png")).toString("base64");
  const art = await (await browser.newContext({ deviceScaleFactor: 1 })).newPage();
  const draw = async (file, w, ht, html) => {
    await art.setViewportSize({ width: w, height: ht });
    await art.setContent(`<style>*{margin:0}img{display:block}</style>${html}`);
    await art.evaluate(() => document.fonts.ready.then(() => Promise.all([...document.images].map((i) => i.decode()))));
    await art.screenshot({ path: join(out, file), omitBackground: true });
  };
  await draw("icon.png", 384, 384, `<img src="${icon}" width="384" height="384">`);
  await draw("icon-64.png", 64, 64, `<img src="${icon}" width="76" height="76" style="margin:-6px">`);
  await draw("icon-touch.png", 180, 180, `<img src="${full}" width="180" height="180">`);
  const font = readFileSync(join(out, "geist.woff2")).toString("base64");
  await draw("share.png", 1200, 630, `<style>@font-face{font-family:G;src:url(data:font/woff2;base64,${font});font-weight:100 900}
    body{background:#f5f5f4;color:#18181b;font-family:G;height:630px;display:flex;flex-direction:column;align-items:center;justify-content:center;-webkit-font-smoothing:antialiased}
    h1{font-size:76px;font-weight:600;letter-spacing:-.03em;line-height:1.1;margin-top:4px} p{font-size:34px;color:#52525b;margin-top:12px}</style>
    <img src="${icon}" width="280" height="280"><h1>Pintu</h1><p>Let Claude use your computer, locked until you let it in.</p>`);
} finally {
  h.stop();
  await browser.close().catch(() => {});
}
process.exit(0);
