// Draws Pintu's app icon, "Peek": an arched door, swung open towards you
// on its right hinge, and two eyes peeking out of the dark doorway, on a
// cream tile. It writes the two images internal/icon embeds:
//
//   app-mac.png  macOS: the rounded tile with its shadow, inside the
//                standard transparent margin (824 of 1024 px)
//   app.png      full-bleed (home screens, the web pages, Claude's connector
//                list), the drawing inside the maskable-icon safe zone
//
//	node scripts/appicon/peek.mjs
//
// The door is modelled in 3D and projected, so its perspective, thickness
// and panel stay consistent; the wall's thickness shows inside the doorway.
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

// An arch-topped door in its own plane: u from the hinge (0) to the free
// edge (W), v down; bottom corners rounded by rb.
function doorOutline(W, top, bot, rb, n = 48, nc = 10) {
  const rad = W / 2, spring = top + rad, pts = [];
  for (let i = 0; i <= nc; i++) { const a = ((90 + (90 * i) / nc) * Math.PI) / 180; pts.push([rb + rb * Math.cos(a), bot - rb + rb * Math.sin(a)]); }
  pts.push([0, spring]);
  for (let i = 1; i < n; i++) { const a = (Math.PI * i) / n; pts.push([rad - rad * Math.cos(a), spring - rad * Math.sin(a)]); }
  pts.push([W, spring]);
  for (let i = 0; i <= nc; i++) { const a = ((90 * i) / nc) * Math.PI / 180; pts.push([W - rb + rb * Math.cos(a), bot - rb + rb * Math.sin(a)]); }
  return pts;
}

// The door leaf, hinged on the jamb at x = R, swung towards the viewer by
// theta and projected from a camera D away, looking at (cx, cy). back moves
// a point through the door's thickness.
function leaf(R, theta, D, cx, cy) {
  const th = (theta * Math.PI) / 180;
  return (u, v, back = 0) => {
    const X = R - u * Math.cos(th) - back * Math.sin(th);
    const Z = -u * Math.sin(th) + back * Math.cos(th);
    const s = D / (D + Z);
    return [cx + (X - cx) * s, cy + (v - cy) * s];
  };
}

function drawing() {
  const L = 296, R = 724, TOP = 262, BOT = 792, W = R - L;
  const rb = 30, rbLeaf = 24, wall = 20, t = 22, ins = 44;
  const p = leaf(R, 64, 2800, 512, 528);
  const out = doorOutline(W, TOP, BOT, rbLeaf);
  const front = out.map(([u, v]) => p(u, v)), back = out.map(([u, v]) => p(u, v, t));
  // Only the free edge's thickness shows (the hinge side and the bottom
  // face away from us).
  let quads = "";
  for (let i = 0; i < out.length - 1; i++) {
    if (out[i][0] > W / 2 && out[i + 1][0] > W / 2) quads += `<path d="${P([front[i], front[i + 1], back[i + 1], back[i]])}"/>`;
  }
  const panel = doorOutline(W - 2 * ins, TOP + ins, BOT - ins, 6).map(([u, v]) => p(u + ins, v));
  // The doorway (tucked 3 px inside the hinge so no dark edge shows past
  // the door) and its far edge through the wall, sharing the floor line.
  const door = doorOutline(W - 3, TOP, BOT, rb).map(([u, v]) => [R - 3 - u, v]);
  const far = doorOutline(W - 3 - wall, TOP + wall, BOT, rb).map(([u, v]) => [R - 3 - u, v]);
  // Eyes: the right one half behind the door's edge.
  const [rx, ry, pr, gap] = [40, 50, 22, 12];
  const xr = p(W, BOT, t)[0] - rx * 0.62, ey = TOP + (BOT - TOP) * 0.4;
  const eyes = [xr - rx * 2 - gap, xr].map((x) =>
    `<ellipse cx="${f(x)}" cy="${f(ey)}" rx="${rx}" ry="${ry}" fill="#fff"/><circle cx="${f(x + rx * 0.27)}" cy="${f(ey - ry * 0.12)}" r="${pr}" fill="#150A03"/>`).join("");
  const [kx, ky] = p(W - 50, 572);
  const ys = [...front, ...back, ...door].map(([, y]) => y);
  const xs = [...front, ...back, ...door].map(([x]) => x);
  const dy = 516 - (Math.min(...ys) + Math.max(...ys)) / 2;
  const box = { x0: Math.min(...xs), x1: Math.max(...xs), y0: Math.min(...ys) + dy, y1: Math.max(...ys) + dy };

  const defs = `
<linearGradient id="bg" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#FFFFFF"/><stop offset="1" stop-color="#ECEAE6"/></linearGradient>
<linearGradient id="dark" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#170A03"/><stop offset="1" stop-color="#361B0A"/></linearGradient>
<linearGradient id="rev" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#E2DAD0"/><stop offset="1" stop-color="#D2C7B9"/></linearGradient>
<linearGradient id="leaf" x1="1" y1="0" x2="0" y2="0"><stop offset="0" stop-color="#FFB240"/><stop offset="1" stop-color="#EF7511"/></linearGradient>
<linearGradient id="leafv" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff" stop-opacity=".12"/><stop offset=".5" stop-color="#fff" stop-opacity="0"/><stop offset="1" stop-color="#8A3A00" stop-opacity=".10"/></linearGradient>
<linearGradient id="side" gradientUnits="userSpaceOnUse" x1="0" x2="0" y1="${TOP}" y2="${BOT}"><stop offset="0" stop-color="#C55E10"/><stop offset="1" stop-color="#A94A08"/></linearGradient>
<radialGradient id="knob" cx=".35" cy=".3" r=".8"><stop offset="0" stop-color="#FFFFFF"/><stop offset=".55" stop-color="#FFE9C6"/><stop offset="1" stop-color="#E8B87A"/></radialGradient>
<clipPath id="fc"><path d="${P(front)}"/></clipPath>
<clipPath id="dc"><path d="${P(door)}"/></clipPath>
<filter id="ds" x="-40%" y="-20%" width="180%" height="150%"><feDropShadow dx="-10" dy="18" stdDeviation="18" flood-color="#5A2400" flood-opacity=".26"/></filter>
<filter id="ao" x="-20%" y="-20%" width="140%" height="140%"><feGaussianBlur stdDeviation="10"/></filter>
<filter id="ks" x="-100%" y="-100%" width="300%" height="300%"><feGaussianBlur stdDeviation="3"/></filter>`;
  const body = `<g transform="translate(0 ${f(dy)})">
<path d="${P(door)}" fill="url(#rev)"/>
<g clip-path="url(#dc)"><path d="${P(far)}" fill="none" stroke="#5A4028" stroke-opacity=".35" stroke-width="22" filter="url(#ao)"/><path d="${P(far)}" fill="url(#dark)"/></g>
${eyes}
<g filter="url(#ds)"><g fill="url(#side)" stroke="url(#side)" stroke-width="1" stroke-linejoin="round">${quads}</g><path d="${P(front)}" fill="url(#leaf)"/></g>
<g clip-path="url(#fc)">
<path d="${P(front)}" fill="url(#leafv)"/>
<path d="${P(front)}" fill="none" stroke="#fff" stroke-opacity=".32" stroke-width="9"/>
<g transform="translate(2.5 3)"><path d="${P(panel)}" fill="none" stroke="#fff" stroke-opacity=".28" stroke-width="4"/></g>
<path d="${P(panel)}" fill="none" stroke="#8A3A00" stroke-opacity=".16" stroke-width="4"/>
</g>
<ellipse cx="${f(kx + 4)}" cy="${f(ky + 6)}" rx="12" ry="17" fill="#7A3300" opacity=".3" filter="url(#ks)"/>
<ellipse cx="${f(kx)}" cy="${f(ky)}" rx="12" ry="17" fill="url(#knob)"/>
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
