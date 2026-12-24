// The update, for real, on a Linux desktop: an installed Pintu downloads a
// newer one from a test server, swaps it in and restarts into it; and stays as
// it was when the download is wrong. It runs in a folder of its own, so an
// installed Pintu isn't touched. Build the two versions first (any machine):
//
//   for v in 0.2.0 0.3.0; do CGO_ENABLED=0 GOOS=linux go build -tags harness,purego \
//     -ldflags "-X main.version=v$v" -o pintu-$v ./cmd/pintu; done
//   node test/update/linux.mjs pintu-0.2.0 pintu-0.3.0     # in the desktop session

import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { createServer } from "node:http";
import { openSync, chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { homedir } from "node:os";

const [oldFile, newFile] = process.argv.slice(2);
const tmp = mkdtempSync(join(homedir(), ".pintu-update-"));
const bin = join(tmp, "bin", "pintu"), control = "127.0.0.1:8796";
let failed = 0;
const check = (what, ok, extra = "") => { console.log(ok ? "  ok  " : "  FAIL", what, ok ? "" : extra); if (!ok) failed++; };
const sleep = ms => new Promise(r => setTimeout(r, ms));
const sha = b => createHash("sha256").update(b).digest("hex");

const file = "pintu-linux-" + (process.arch === "arm64" ? "arm64" : "amd64");
const good = readFileSync(newFile), old = readFileSync(oldFile);
let served = good, sum = sha(good);
const server = createServer((req, res) => {
  if (req.url === "/releases/latest") return res.writeHead(302, { location: "/releases/tag/v0.3.0" }).end();
  if (req.url === "/releases/download/v0.3.0/pintu.sigstore.json") return res.end(JSON.stringify({ [file]: sum }));
  if (req.url === "/releases/download/v0.3.0/" + file) return res.writeHead(200, { "content-length": served.length }).end(served);
  res.writeHead(404).end();
}).listen(8798, "127.0.0.1");

mkdirSync(join(tmp, "bin")); mkdirSync(join(tmp, "data"));
copyFileSync(oldFile, bin); chmodSync(bin, 0o755);
writeFileSync(join(tmp, "data/config.json"), JSON.stringify({ mode: "local", local_addr: "127.0.0.1:8797" }));

const get = async () => { try { return await (await fetch(`http://${control}/update`)).json(); } catch { return null; } };
async function post(a) {
  const r = await fetch(`http://${control}/update/${a}`, { method: "POST" });
  if (!r.ok) throw new Error(`${a}: ${await r.text()}`);
}
async function until(what, ok, ms = 30000) {
  const end = Date.now() + ms;
  let s;
  while (Date.now() < end) { s = await get(); if (s && ok(s)) return s; await sleep(200); }
  throw new Error(`never: ${what}; last: ${JSON.stringify(s)}`);
}

let last;
const out = openSync(join(tmp, "out"), "a");
try {
  spawn(bin, ["--data-dir", join(tmp, "data"), "--secrets", "file"], { detached: true, stdio: ["ignore", out, out],
    env: { ...process.env, PINTU_HARNESS_CONTROL: control, PINTU_HARNESS_QUIET: "1", PINTU_HARNESS_UPDATES: "http://127.0.0.1:8798" } }).unref();
  const first = last = await until("Pintu starts", s => s.version === "v0.2.0");
  check("it can update itself", first.state.supported && !first.state.manual, JSON.stringify(first.state));
  for (let i = 0; i < 50 && (await post("check").then(() => false, () => true)); i++) await sleep(100);

  console.log("A download that isn't what was built:");
  served = Buffer.from(good); served[served.length >> 1] ^= 1;
  await post("check");
  check("the new version is found", (await get()).state.version === "0.3.0", JSON.stringify(await get()));
  await post("install");
  const s = await until("an answer", s => s.state.error);
  check("refused, and still on offer", s.pid === first.pid && s.state.phase === "available", JSON.stringify(s));
  check("nothing was replaced", readFileSync(bin).equals(old));

  console.log("The real one:");
  served = good;
  await post("install");
  last = await until("it restarts", s => s.version === "v0.3.0");
  check("the new version runs, in place of the old", last.pid !== first.pid && readFileSync(bin).equals(good), JSON.stringify(last));
  await sleep(2000);
  last = await get();
  check("and stays up", last && last.version === "v0.3.0", JSON.stringify(last));
  check("its data is still there", existsSync(join(tmp, "data/pintu.db")));
} catch (e) {
  console.log("  FAIL", e.message); failed++;
  for (const f of ["out", "data/pintu.log"]) if (existsSync(join(tmp, f))) console.log(readFileSync(join(tmp, f), "utf8").split("\n").slice(-15).join("\n"));
}
if (last) try { process.kill(last.pid); } catch { /* gone */ }
await sleep(1000);
server.close();
rmSync(tmp, { recursive: true, force: true });
console.log(failed ? `${failed} failed` : "All good");
process.exit(failed ? 1 : 0);
