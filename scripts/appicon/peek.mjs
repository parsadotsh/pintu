// Draws Pintu's app icon, "Peek": an arched door in its frame, swung open into
// the dark room on its right hinge, and two eyes peeking out from behind it, on
// a cream tile. It writes the two images internal/icon embeds:
//
//   app-mac.png  macOS: the rounded tile with its shadow, inside the
//                standard transparent margin (824 of 1024 px)
//   app.png      full-bleed (home screens, the web pages, Claude's connector
//                list), the drawing inside the maskable-icon safe zone
//
//	node scripts/appicon/peek.mjs
//
// The frame, the doorway through the wall and the door are modelled in 3D and
// seen from one point, so the door hangs in its frame and the perspective fits.
// Rendering uses the Playwright from test/e2e (cd test/e2e && npm ci).

import { createRequire } from "node:module";
import { writeFileSync } from "node:fs";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const f = (n) => (Math.round(n * 10) / 10).toString();
const P = (pts) => "M" + pts.map(([x, y]) => f(x) + "," + f(y)).join(" L") + " Z";

// The macOS tile: a superellipse (n = 5), 824 px wide, centred.
function squircle(cx = 512, cy = 512, r = 412, n = 5, steps = 240) {
  const pts = [];
  for (let i = 0; i < steps; i++) {
    const t = (2 * Math.PI * i) / steps, c = Math.cos(t), s = Math.sin(t);
    pts.push([cx + r * Math.sign(c) * Math.abs(c) ** (2 / n), cy + r * Math.sign(s) * Math.abs(s) ** (2 / n)]);
  }
  return P(pts);
}

// An arch-topped outline, W wide: u from one side (0) to the other (W), v down.
function arch(W, top, bot, n = 48) {
  const r = W / 2, pts = [[0, bot]];
  for (let i = 0; i <= n; i++) { const a = (Math.PI * i) / n; pts.push([r - r * Math.cos(a), top + r - r * Math.sin(a)]); }
  pts.push([W, bot]);
  return pts;
}

function drawing() {
  // The opening in the wall, the frame around it, the wall's thickness, and how
  // far into it the door hangs. z goes into the room.
  const L = 306, R = 718, TOP = 236, BOT = 790, W = R - L;
  const casing = 30, wall = 90, hung = 30, gap = 3, theta = (62 * Math.PI) / 180;
  // The eye is D in front of the wall, facing (cx, cy).
  const D = 1500, cx = 512, cy = 560;
  const see = (x, y, z) => { const s = D / (D + z); return [cx + (x - cx) * s, cy + (y - cy) * s]; };
  const flat = (x0, pts, z) => pts.map(([u, v]) => see(x0 + u, v, z));

  const frame = flat(L - casing, arch(W + 2 * casing, TOP - casing, BOT), 0);
  const open = flat(L, arch(W, TOP, BOT), 0);
  const room = flat(L, arch(W, TOP, BOT), wall);
  const floor = [see(L, BOT, wall), see(R, BOT, wall), see(R + 40, BOT, 700), see(L - 40, BOT, 700)];

  // A point on the door: u from the hinge, on the right jamb, to the free edge.
  const at = (u, v) => see(R - u * Math.cos(theta), v, hung + u * Math.sin(theta));
  const Wd = W - 2 * gap, ins = 46;
  const door = arch(Wd, TOP + gap, BOT - 2).map(([u, v]) => at(u + gap, v));
  const panel = arch(Wd - 2 * ins, TOP + ins, BOT - ins - 8).map(([u, v]) => at(u + gap + ins, v));
  const knob = at(Wd - 44, 582), ks = D / (D + hung + (Wd - 44) * Math.sin(theta));

  // Eyes: the right one half behind the door's edge.
  const [rx, ry, pr, between] = [42, 52, 23, 12];
  const xr = at(Wd, BOT)[0] - rx * 0.62, ey = TOP + (BOT - TOP) * 0.4;
  const eyes = [xr - rx * 2 - between, xr].map((x) =>
    `<ellipse cx="${f(x)}" cy="${f(ey)}" rx="${rx}" ry="${ry}" fill="#fff"/><circle cx="${f(x + rx * 0.27)}" cy="${f(ey - ry * 0.12)}" r="${pr}" fill="#150A03"/>`).join("");

  const ys = frame.map(([, y]) => y), xs = frame.map(([x]) => x);
  const dy = 512 - (Math.min(...ys) + Math.max(...ys)) / 2;
  const box = { x0: Math.min(...xs), x1: Math.max(...xs), y0: Math.min(...ys) + dy, y1: Math.max(...ys) + dy };

  const defs = `
<linearGradient id="bg" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#FFFFFF"/><stop offset="1" stop-color="#ECEAE6"/></linearGradient>
<linearGradient id="frame" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#FFFFFF"/><stop offset="1" stop-color="#F3EFE9"/></linearGradient>
<linearGradient id="jamb" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#CDBFAE"/><stop offset=".5" stop-color="#B7A793"/><stop offset="1" stop-color="#E4DACD"/></linearGradient>
<linearGradient id="dark" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#170A03"/><stop offset="1" stop-color="#2C1507"/></linearGradient>
<linearGradient id="floor" x1="0" y1="1" x2="0" y2="0"><stop offset="0" stop-color="#5A2F12"/><stop offset="1" stop-color="#2C1507"/></linearGradient>
<linearGradient id="door" x1="1" y1="0" x2="0" y2="0"><stop offset="0" stop-color="#FFB240"/><stop offset="1" stop-color="#EE7310"/></linearGradient>
<radialGradient id="knob" cx=".35" cy=".3" r=".8"><stop offset="0" stop-color="#FFFFFF"/><stop offset=".55" stop-color="#FFE9C6"/><stop offset="1" stop-color="#E8B87A"/></radialGradient>
<clipPath id="inDoor"><path d="${P(door)}"/></clipPath>
<clipPath id="inOpening"><path d="${P(open)}"/></clipPath>
<filter id="frameShadow" x="-20%" y="-20%" width="140%" height="140%"><feDropShadow dx="0" dy="6" stdDeviation="9" flood-color="#5A3A1A" flood-opacity=".3"/></filter>
<filter id="doorShadow" x="-40%" y="-20%" width="180%" height="150%"><feDropShadow dx="-12" dy="6" stdDeviation="16" flood-color="#200C00" flood-opacity=".5"/></filter>
<filter id="soft" x="-30%" y="-30%" width="160%" height="160%"><feGaussianBlur stdDeviation="9"/></filter>`;
  const body = `<g transform="translate(0 ${f(dy)})">
<path d="${P(frame)}" fill="url(#frame)" filter="url(#frameShadow)"/>
<path d="${P(frame)}" fill="none" stroke="#5A3A1A" stroke-opacity=".12" stroke-width="2"/>
<g clip-path="url(#inOpening)">
<path d="${P(open)}" fill="url(#jamb)"/>
<path d="${P(room)}" fill="url(#dark)"/>
<path d="${P(floor)}" fill="url(#floor)"/>
${eyes}
<path d="${P(door)}" fill="url(#door)" filter="url(#doorShadow)"/>
<g clip-path="url(#inDoor)">
<path d="${P(door)}" fill="none" stroke="#fff" stroke-opacity=".34" stroke-width="8"/>
<path d="${P(panel)}" fill="none" stroke="#fff" stroke-opacity=".28" stroke-width="4" transform="translate(2.5 3)"/>
<path d="${P(panel)}" fill="none" stroke="#8A3A00" stroke-opacity=".18" stroke-width="4"/>
</g>
<ellipse cx="${f(knob[0])}" cy="${f(knob[1])}" rx="${f(15 * ks)}" ry="${f(20 * ks)}" fill="url(#knob)"/>
<path d="${P(open)}" fill="none" stroke="#2A1200" stroke-opacity=".35" stroke-width="10" filter="url(#soft)"/>
</g>
</g>`;
  return { defs, body, box };
}

function macSVG() {
  const { defs, body } = drawing(), sq = squircle();
  return `<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024"><defs>${defs}
<clipPath id="tile"><path d="${sq}"/></clipPath>
<filter id="shadow" x="-20%" y="-20%" width="140%" height="140%"><feDropShadow dx="0" dy="10" stdDeviation="12" flood-color="#000" flood-opacity=".25"/></filter>
<linearGradient id="gloss" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff" stop-opacity=".22"/><stop offset=".5" stop-color="#fff" stop-opacity="0"/></linearGradient></defs>
<g filter="url(#shadow)"><path d="${sq}" fill="url(#bg)"/></g>
<g clip-path="url(#tile)">${body}</g>
<path d="${sq}" fill="url(#gloss)" opacity=".6"/>
<path d="${sq}" fill="none" stroke="#000" stroke-opacity=".07" stroke-width="3"/></svg>`;
}

// Full-bleed: the drawing scaled up from the tile's size as far as the
// maskable-icon safe zone (a circle of 40% radius) allows.
function fullSVG() {
  const { defs, body, box } = drawing();
  const d = Math.max(...[[box.x0, box.y0], [box.x1, box.y0], [box.x0, box.y1], [box.x1, box.y1]].map(([x, y]) => Math.hypot(x - 512, y - 512)));
  const s = Math.min(1024 / 824, (0.4 * 1024) / d);
  return `<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024"><defs>${defs}</defs>
<rect width="1024" height="1024" fill="url(#bg)"/>
<g transform="translate(512 512) scale(${f(s * 1000) / 1000}) translate(-512 -512)">${body}</g></svg>`;
}

const { chromium } = createRequire(join(root, "test/e2e/package.json"))("playwright");
const browser = await chromium.launch({ channel: "msedge" });
const page = await browser.newPage({ viewport: { width: 1024, height: 1024 } });
for (const [name, svg] of [["app-mac.png", macSVG()], ["app.png", fullSVG()]]) {
  await page.setContent(`<!doctype html><body style="margin:0;background:transparent">${svg}</body>`);
  const png = await page.locator("svg").screenshot({ omitBackground: true });
  writeFileSync(join(root, "internal/icon", name), png);
  console.log("wrote internal/icon/" + name, png.length, "bytes");
}
await browser.close();
