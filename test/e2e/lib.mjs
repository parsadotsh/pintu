// Helpers for Pintu's browser tests: start the harness build, act as
// Claude (OAuth + MCP), compute authenticator codes, and check pages.

import { spawn, execFile } from "node:child_process";
import { promisify } from "node:util";
import { createHash, createHmac, randomBytes } from "node:crypto";
import { mkdtempSync, writeFileSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

export const root = join(dirname(fileURLToPath(import.meta.url)), "..", "..");

const run = promisify(execFile);

// build builds the harness (resolves once built; the builds can run side by
// side).
export async function build(out) {
  await run("go", ["build", "-tags", process.platform === "linux" ? "harness,purego" : "harness", "-ldflags", "-X main.version=v0.2.0", "-o", out, "./cmd/pintu"], { cwd: root });
}

// buildFakeMCP builds the pretend chat app's MCP server (test/fakemcp).
export async function buildFakeMCP(out) {
  await run("go", ["build", "-o", out, "./test/fakemcp"], { cwd: root });
}

// fakeCloudflared writes a stand-in for cloudflared that "connects" and
// waits, for the Cloudflare Tunnel flow.
export function fakeCloudflared() {
  const dir = mkdtempSync(join(tmpdir(), "pintu-cf-"));
  const bin = join(dir, "cloudflared");
  writeFileSync(bin, "#!/bin/sh\necho 'INF Starting tunnel tunnelID=4a1c2b3d' >&2\nsleep 0.2\necho 'INF Registered tunnel connection connIndex=0 location=lhr01 protocol=quic' >&2\nexec sleep 3600\n", { mode: 0o755 });
  return bin;
}

// tunnelToken is a well-formed (made-up) Cloudflare tunnel token.
export const tunnelToken = Buffer.from(JSON.stringify({ a: "0123456789abcdef0123456789abcdef", t: "4a1c2b3d-0000-1111-2222-333344445555", s: "c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0" })).toString("base64");

// fakeHome makes a home folder whose Claude Desktop and Claude Code configs
// list MCP servers, for the import flow.
export function fakeHome(fakemcp) {
  const home = mkdtempSync(join(tmpdir(), "pintu-home-"));
  const desktop = process.platform === "darwin" ? join(home, "Library", "Application Support", "Claude") : join(home, ".config", "Claude");
  mkdirSync(desktop, { recursive: true });
  writeFileSync(join(desktop, "claude_desktop_config.json"), JSON.stringify({ mcpServers: {
    "chat-mcp": { command: fakemcp, args: ["-name", "chat"], env: { FAKEMCP_TOKEN: "s3cret-token" } },
    notion: { url: "https://mcp.notion.com/mcp" },
  } }, null, 2));
  writeFileSync(join(home, ".claude.json"), JSON.stringify({ numStartups: 4, mcpServers: {
    notes: { type: "stdio", command: fakemcp, args: ["-name", "notes"] },
  } }, null, 2));
  return home;
}

// Harness is a running Pintu (harness build) in a fresh data folder.
export class Harness {
  constructor(bin, { port, control, env = {} }) {
    this.bin = bin;
    this.env = env;
    this.port = port;
    this.control = "http://" + control;
    this.controlAddr = control;
    this.dir = mkdtempSync(join(tmpdir(), "pintu-e2e-"));
    writeFileSync(join(this.dir, "config.json"), JSON.stringify({ mode: "local", hostname: "maple-4821", local_addr: "localhost:" + port, proxy_addr: "127.0.0.1:" + (port + 2) }));
    this.out = "";
    this.launches = [];
    this.offset = 0; // how far the harness's clock was moved forward (ms)
  }

  start() {
    this.proc = spawn(this.bin, ["--headless", "--data-dir", this.dir, "--secrets", "file"], {
      env: { ...process.env, ...this.env, PINTU_HARNESS_CONTROL: this.controlAddr },
      stdio: ["ignore", "pipe", "pipe"],
    });
    const onData = (d) => {
      this.out += d.toString();
      for (const m of this.out.matchAll(/Open Pintu \(this computer only\): (\S+)/g)) {
        if (!this.launches.includes(m[1])) this.launches.push(m[1]);
      }
    };
    this.proc.stdout.on("data", onData);
    this.proc.stderr.on("data", onData);
    return this.waitForLaunch(0);
  }

  async waitForLaunch(n) {
    for (let i = 0; i < 200; i++) {
      if (this.launches.length > n) return this.launches[n];
      await sleep(100);
    }
    throw new Error("harness did not start:\n" + this.out.slice(-3000));
  }

  get origin() { return "http://localhost:" + this.port; }

  async network(st) {
    const r = await fetch(this.control + "/network", { method: "POST", body: JSON.stringify(st) });
    if (!r.ok) throw new Error("control /network: " + r.status);
  }
  async touchID(answer, delay_ms) {
    await fetch(this.control + "/touchid", { method: "POST", body: JSON.stringify({ answer, delay_ms }) });
  }
  async prompts() { return (await fetch(this.control + "/touchid/prompts")).json(); }
  // screen sets the simulated Screen Recording permission.
  async screen(allowed) { await fetch(this.control + "/screen", { method: "POST", body: JSON.stringify({ allowed }) }); }
  // request asks to unlock as the connected Claude would, without using up
  // Claude's own request limit (5 at once, then 10 an hour); returns the
  // unlock link.
  async request(reason) {
    const r = await fetch(this.control + "/request?reason=" + encodeURIComponent(reason), { method: "POST" });
    if (!r.ok) throw new Error("control /request: " + r.status + " " + await r.text());
    return this.origin + "/r/" + (await r.json()).id;
  }
  // clock moves the harness's clock forward (authenticator codes).
  async clock(ms) {
    const r = await fetch(this.control + "/clock", { method: "POST", body: JSON.stringify({ advance_ms: ms }) });
    if (!r.ok) throw new Error("control /clock: " + r.status);
    this.offset += ms;
  }

  stop() { if (this.proc) this.proc.kill(); }
}

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ---------- acting as Claude ----------

const b64u = (b) => Buffer.from(b).toString("base64url");
export const CALLBACK = "https://claude.ai/api/mcp/auth_callback";

export async function registerClient(origin) {
  const r = await fetch(origin + "/oauth/register", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ client_name: "Claude", redirect_uris: [CALLBACK], token_endpoint_auth_method: "none",
      grant_types: ["authorization_code", "refresh_token"], response_types: ["code"] }),
  });
  if (!r.ok) throw new Error("register: " + r.status + " " + await r.text());
  return (await r.json()).client_id;
}

export function authorizeURL(origin, clientID, resource) {
  const verifier = b64u(randomBytes(32));
  const challenge = b64u(createHash("sha256").update(verifier).digest());
  const state = b64u(randomBytes(12));
  const q = new URLSearchParams({ response_type: "code", client_id: clientID, redirect_uri: CALLBACK,
    code_challenge: challenge, code_challenge_method: "S256", state, resource, scope: "mcp" });
  return { url: origin + "/oauth/authorize?" + q, verifier, state };
}

export async function exchangeCode(origin, clientID, code, verifier, resource) {
  const r = await fetch(origin + "/oauth/token", {
    method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ grant_type: "authorization_code", code, redirect_uri: CALLBACK, client_id: clientID, code_verifier: verifier, resource }),
  });
  if (!r.ok) throw new Error("token: " + r.status + " " + await r.text());
  return r.json();
}

// A minimal MCP client (stateless streamable HTTP, JSON responses).
export class MCP {
  constructor(url, token) { this.url = url; this.token = token; this.id = 0; }
  async rpc(method, params) {
    const r = await fetch(this.url, {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream",
        "MCP-Protocol-Version": "2025-06-18", ...(this.token ? { Authorization: "Bearer " + this.token } : {}) },
      body: JSON.stringify({ jsonrpc: "2.0", id: ++this.id, method, params }),
    });
    if (!r.ok) throw new Error(`${method}: ${r.status} ${await r.text()}`);
    const body = await r.json();
    if (body.error) throw new Error(`${method}: ${JSON.stringify(body.error)}`);
    return body.result;
  }
  async init() {
    return this.rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "e2e", version: "1" } });
  }
  async call(name, args = {}) {
    const res = await this.rpc("tools/call", { name, arguments: args });
    return { text: res.content.map((c) => c.text).join(""), isError: !!res.isError };
  }
}

// ---------- TOTP ----------

function base32(s) {
  const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const c of s.replace(/[\s=]/g, "").toUpperCase()) bits += alpha.indexOf(c).toString(2).padStart(5, "0");
  const out = [];
  for (let i = 0; i + 8 <= bits.length; i += 8) out.push(parseInt(bits.slice(i, i + 8), 2));
  return Buffer.from(out);
}
export function totp(secret, t = Date.now()) {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(t / 1000 / 30)));
  const mac = createHmac("sha1", base32(secret)).update(counter).digest();
  const o = mac[mac.length - 1] & 0xf;
  const n = (mac.readUInt32BE(o) & 0x7fffffff) % 1_000_000;
  return String(n).padStart(6, "0");
}

// ---------- page checks ----------

// Problems a person would notice: broken images, horizontal scrolling,
// empty buttons, raw "undefined"/"null"/"NaN" text, leftover old name.
export async function audit(page) {
  return page.evaluate(() => {
    const problems = [];
    const visible = (el) => {
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      return r.width > 0 && r.height > 0 && cs.visibility !== "hidden" && cs.display !== "none";
    };
    for (const img of document.querySelectorAll("img")) {
      if (visible(img) && (!img.complete || img.naturalWidth === 0)) problems.push("broken image: " + (img.alt || img.src.slice(0, 60)));
    }
    for (const b of document.querySelectorAll("button, a.btn")) {
      if (visible(b) && !b.textContent.trim() && !b.getAttribute("aria-label")) problems.push("empty button");
    }
    if (document.documentElement.scrollWidth > window.innerWidth + 1) problems.push(`horizontal scroll (${document.documentElement.scrollWidth} > ${window.innerWidth})`);
    const text = document.body.innerText;
    for (const bad of ["undefined", "NaN", "[object Object]", "null", "Session Gate"]) {
      const m = new RegExp("\\b" + bad.replace(/[[\]]/g, "\\$&") + "\\b").exec(text);
      if (m) problems.push(`text contains "${bad}": …${text.slice(Math.max(0, m.index - 50), m.index + 20).replace(/\s+/g, " ")}`);
    }
    for (const el of document.querySelectorAll("[hidden]")) {
      if (getComputedStyle(el).display !== "none") problems.push("hidden element shown: " + el.id);
    }
    return problems;
  });
}

export function ensureDir(d) { mkdirSync(d, { recursive: true }); return d; }
