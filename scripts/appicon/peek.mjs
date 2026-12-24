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
// The door and its knob are modelled in 3D and seen from one point, level with
// the doorway's right side: the wall's thickness shows on the left and the top,
// and is hidden on the right, where the door hangs, set back into the wall.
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
// edge (W), v down; bottom corners rounded by rb. The arch is
// (x/a)^2 + (y/b)^2.8 = 1, not a half circle: its curvature grows from nothing
// where it leaves the straight sides (G2), so the top doesn't seem to bulge.
function doorOutline(W, top, bot, rb, n = 160, nc = 10) {
  const rad = W / 2, rise = rad * 1.6, spring = top + rise, pts = [];
  for (let i = 0; i <= nc; i++) { const a = ((90 + (90 * i) / nc) * Math.PI) / 180; pts.push([rb + rb * Math.cos(a), bot - rb + rb * Math.sin(a)]); }
  pts.push([0, spring]);
  for (let i = 1; i < n; i++) { const a = (Math.PI * i) / n; pts.push([rad - rad * Math.cos(a), spring - rise * Math.sin(a) ** (2 / 2.8)]); }
  pts.push([W, spring]);
  for (let i = 0; i <= nc; i++) { const a = ((90 * i) / nc) * Math.PI / 180; pts.push([W - rb + rb * Math.cos(a), bot - rb + rb * Math.sin(a)]); }
  return pts;
}

// The door leaf, hinged on the jamb at x = R, z0 behind the wall's front, swung
// towards the viewer by theta and projected from a camera D away, looking at
// (cx, cy). back moves a point through the door's thickness.
function leaf(R, z0, theta, D, cx, cy) {
  const th = (theta * Math.PI) / 180;
  return (u, v, back = 0) => {
    const X = R - u * Math.cos(th) - back * Math.sin(th);
    const Z = z0 - u * Math.sin(th) + back * Math.cos(th);
    const s = D / (D + Z);
    return [cx + (X - cx) * s, cy + (v - cy) * s];
  };
}

// The doorknob, turned on a lathe: discs along the line straight out of the door
// at (u, v), for its plate, its neck and the ball.
function doorknob(p, u, v) {
  const r = 19, thick = 4, neck = 12, c = thick + neck + r * 0.9;
  const disc = (b, rad) => P(Array.from({ length: 48 }, (_, i) => { const a = (Math.PI * i) / 24; return p(u + rad * Math.cos(a), v + rad * Math.sin(a), -b); }));
  const turned = (b0, b1, rad, fill) => {
    const discs = Array.from({ length: 41 }, (_, i) => { const b = b0 + ((b1 - b0) * i) / 40; return disc(b, rad(b)); });
    return `<path d="${discs.join(" ")}" fill="${fill}"/>`;
  };
  const [bx, by] = p(u, v, -c), [px, py] = p(u, v);
  const defs = `
<radialGradient id="ball" gradientUnits="userSpaceOnUse" cx="${f(bx)}" cy="${f(by)}" r="${f(r * 1.12)}" fx="${f(bx - r * 0.32)}" fy="${f(by - r * 0.42)}"><stop offset="0" stop-color="#FFFFFF"/><stop offset=".5" stop-color="#FFEBCB"/><stop offset="1" stop-color="#D79A55"/></radialGradient>
<linearGradient id="plate" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#F6D9AE"/><stop offset="1" stop-color="#B4713A"/></linearGradient>
<filter id="ks" x="-100%" y="-100%" width="300%" height="300%"><feGaussianBlur stdDeviation="6"/></filter>`;
  const body = `<ellipse cx="${f(px + 16)}" cy="${f(py + 20)}" rx="${f(r * 1.15)}" ry="${f(r * 0.9)}" fill="#7A3300" opacity=".42" filter="url(#ks)"/>
${turned(0, thick, () => 20, "url(#plate)")}
${turned(thick, c, () => r * 0.42, "url(#plate)")}
${turned(c - r, c + r, (b) => Math.sqrt(Math.max(0, r * r - (b - c) ** 2)), "url(#ball)")}`;
  return { defs, body };
}

function drawing() {
  const L = 298, R = 726, TOP = 262, BOT = 792, W = R - L;
  const rb = 30, rbLeaf = 24, wall = 18, t = 22, ins = 44;
  const D = 2800, cy = 528, z0 = 200;
  const p = leaf(R, z0, 64, D, R, cy);
  // The door is as tall as the doorway where it hangs, so it's a little taller
  // in its own plane, being further away.
  const [top, bot] = [TOP, BOT].map((y) => cy + ((y - cy) * (D + z0)) / D);
  const out = doorOutline(W, top, bot, rbLeaf);
  const front = out.map(([u, v]) => p(u, v)), back = out.map(([u, v]) => p(u, v, t));
  // Only the free edge's thickness shows (the hinge side and the bottom
  // face away from us).
  let quads = "";
  for (let i = 0; i < out.length - 1; i++) {
    if (out[i][0] > W / 2 && out[i + 1][0] > W / 2) quads += `<path d="${P([front[i], front[i + 1], back[i + 1], back[i]])}"/>`;
  }
  const panel = doorOutline(W - 2 * ins, top + ins, bot - ins, 6).map(([u, v]) => p(u + ins, v));
  // The doorway and its far edge through the wall, sharing the right side
  // (tucked 3 px behind the door, so no dark edge shows past it) and the floor line.
  const door = doorOutline(W - 3, TOP, BOT, rb).map(([u, v]) => [R - 3 - u, v]);
  const far = doorOutline(W - 3 - wall, TOP + wall, BOT, rb).map(([u, v]) => [R - 3 - u, v]);
  // Eyes: the right one half behind the door's edge.
  const [rx, ry, pr, gap] = [40, 50, 22, 12];
  const xr = p(W, BOT, t)[0] - rx * 0.62, ey = TOP + (BOT - TOP) * 0.4;
  const eyes = [xr - rx * 2 - gap, xr].map((x) =>
    `<ellipse cx="${f(x)}" cy="${f(ey)}" rx="${rx}" ry="${ry}" fill="#fff"/><circle cx="${f(x + rx * 0.27)}" cy="${f(ey - ry * 0.12)}" r="${pr}" fill="#150A03"/>`).join("");
  const knob = doorknob(p, W - 50, 572);
  const ys = [...front, ...back, ...door].map(([, y]) => y);
  const xs = [...front, ...back, ...door].map(([x]) => x);
  const dy = 516 - (Math.min(...ys) + Math.max(...ys)) / 2;
  const dx = 512 - (Math.min(...xs) + Math.max(...xs)) / 2;
  const box = { x0: Math.min(...xs) + dx, x1: Math.max(...xs) + dx, y0: Math.min(...ys) + dy, y1: Math.max(...ys) + dy };

  const defs = `
<linearGradient id="bg" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#FFFFFF"/><stop offset="1" stop-color="#ECEAE6"/></linearGradient>
<linearGradient id="dark" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#170A03"/><stop offset="1" stop-color="#361B0A"/></linearGradient>
<linearGradient id="rev" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#E2DAD0"/><stop offset="1" stop-color="#D2C7B9"/></linearGradient>
<linearGradient id="leaf" x1="1" y1="0" x2="0" y2="0"><stop offset="0" stop-color="#FFB240"/><stop offset="1" stop-color="#EF7511"/></linearGradient>
<linearGradient id="leafv" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#fff" stop-opacity=".12"/><stop offset=".5" stop-color="#fff" stop-opacity="0"/><stop offset="1" stop-color="#8A3A00" stop-opacity=".10"/></linearGradient>
<linearGradient id="side" gradientUnits="userSpaceOnUse" x1="0" x2="0" y1="${TOP}" y2="${BOT}"><stop offset="0" stop-color="#C55E10"/><stop offset="1" stop-color="#A94A08"/></linearGradient>
<clipPath id="fc"><path d="${P(front)}"/></clipPath>
<clipPath id="dc"><path d="${P(door)}"/></clipPath>
<filter id="ds" x="-40%" y="-20%" width="180%" height="150%"><feDropShadow dx="-10" dy="18" stdDeviation="18" flood-color="#5A2400" flood-opacity=".26"/></filter>
<filter id="ao" x="-20%" y="-20%" width="140%" height="140%"><feGaussianBlur stdDeviation="10"/></filter>${knob.defs}`;
  const body = `<g transform="translate(${f(dx)} ${f(dy)})">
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
${knob.body}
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
