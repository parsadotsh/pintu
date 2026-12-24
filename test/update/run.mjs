// The update, for real, on a Mac: an app opened by macOS downloads a newer
// one from a test server, swaps it in and restarts into it; and stays as it
// was when the download is wrong. The apps are harness builds with their own
// bundle identifier and data, so an installed Pintu isn't touched.
//
//   node test/update/run.mjs [folder for the app]
//
// /Applications as the folder is the closest to the real thing (macOS guards
// the apps there).

import { execFileSync, execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { createServer } from "node:http";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, rmSync, existsSync, readdirSync } from "node:fs";
import { promisify } from "node:util";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const exec = promisify(execFile);
const tmp = mkdtempSync(join(tmpdir(), "pintu-update-"));
const dir = join(process.argv[2] || tmp, "Pintu Update Test");
if (existsSync(dir)) throw new Error(`${dir} is in the way`);
const app = join(dir, "Pintu.app");
const control = "127.0.0.1:8796", port = 8797;
let failed = 0;
const check = (what, ok, extra = "") => { console.log(ok ? "  ok  " : "  FAIL", what, ok ? "" : extra); if (!ok) failed++; };
const sleep = ms => new Promise(r => setTimeout(r, ms));
const sha = b => createHash("sha256").update(b).digest("hex");

// ---- two versions of the app ----

async function makeApp(version, out) {
  const bin = join(out, "Pintu.app/Contents/MacOS/Pintu");
  mkdirSync(dirname(bin), { recursive: true });
  await exec("go", ["build", "-p", "3", "-tags", "harness", "-ldflags", `-X main.version=v${version}`, "-o", bin, "./cmd/pintu"], { cwd: root });
  writeFileSync(join(out, "Pintu.app/Contents/Info.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>computer.pintu.updatetest</string>
<key>CFBundleName</key><string>Pintu Update Test</string>
<key>CFBundleExecutable</key><string>Pintu</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>${version}</string>
<key>CFBundleVersion</key><string>${version}</string>
<key>LSUIElement</key><true/>
</dict></plist>`);
  await sign(join(out, "Pintu.app"), "ours");
}

// Two certificates made for this run, in a keychain of their own: "ours",
// which stands in for Pintu's, and "theirs".
const keychain = join(tmp, "test.keychain-db"), prints = {};
async function makeCertificate(name) {
  const at = f => join(tmp, `${name}-${f}`);
  await exec(join(root, "scripts/signing/new-key.sh"), [at("key"), at("cert.pem")]);
  await exec("/usr/bin/openssl", ["pkcs12", "-export", "-inkey", join(at("key"), "pintu-signing-key.pem"), "-in", at("cert.pem"), "-out", at("id.p12"), "-passout", "pass:test"]);
  await exec("security", ["import", at("id.p12"), "-k", keychain, "-P", "test", "-T", "/usr/bin/codesign"]);
  const { stdout } = await exec("/usr/bin/openssl", ["x509", "-in", at("cert.pem"), "-noout", "-fingerprint", "-sha1"]);
  prints[name] = stdout.trim().replace(/.*=/, "").replaceAll(":", "");
}
const sign = (app, name) => exec("codesign", name === "ad hoc" ? ["--force", "--sign", "-", app]
  : ["--force", "--timestamp=none", "--keychain", keychain, "--sign", prints[name], app]);

console.log("Building two versions…");
await exec("security", ["create-keychain", "-p", "test", keychain]);
await exec("security", ["unlock-keychain", "-p", "test", keychain]);
await makeCertificate("ours");
await makeCertificate("theirs");
await exec("security", ["set-key-partition-list", "-S", "apple-tool:,apple:,codesign:", "-s", "-k", "test", keychain]);
await makeApp("0.2.0", join(tmp, "old"));
await makeApp("0.3.0", join(tmp, "new"));
// Zipped the way releases are.
await exec("go", ["build", "-o", join(tmp, "bundle"), "./scripts/bundle"], { cwd: root });
async function zipOf(name) {
  const out = join(tmp, name + ".zip");
  await exec(join(tmp, "bundle"), ["zip", join(tmp, name, "Pintu.app"), out], { env: { ...process.env, SOURCE_DATE_EPOCH: "1700000000" } });
  return readFileSync(out);
}
const good = await zipOf("new");
// Whole and signed, but not with the certificate.
await sign(join(tmp, "new/Pintu.app"), "theirs");
const theirs = await zipOf("new");
await sign(join(tmp, "new/Pintu.app"), "ad hoc");
const unsigned = await zipOf("new");
await sign(join(tmp, "new/Pintu.app"), "ours");
// Changed after it was signed.
writeFileSync(join(tmp, "new/Pintu.app/Contents/Info.plist"), readFileSync(join(tmp, "new/Pintu.app/Contents/Info.plist"), "utf8").replace("Update Test", "Broken"));
const broken = await zipOf("new");
// The right hash, but not an app that could run.
mkdirSync(join(tmp, "hollow/Pintu.app/Contents"), { recursive: true });
writeFileSync(join(tmp, "hollow/Pintu.app/Contents/readme"), "nothing here");
const hollow = await zipOf("hollow");

// ---- a release server ----

let zip = good, sum = sha(good);
const server = createServer((req, res) => {
  if (req.url === "/releases/latest") return res.writeHead(302, { location: "/releases/tag/v0.3.0" }).end();
  if (req.url === "/releases/download/v0.3.0/pintu.sigstore.json") return res.end(JSON.stringify({ "Pintu.zip": sum }));
  if (req.url === "/releases/download/v0.3.0/Pintu.zip") return res.writeHead(200, { "content-length": zip.length }).end(zip);
  res.writeHead(404).end();
}).listen(8798, "127.0.0.1");

// ---- the installed app ----

mkdirSync(dir);
await exec("ditto", [join(tmp, "old/Pintu.app"), app]);
writeFileSync(join(dir, "harness.json"), JSON.stringify({
  Env: { PINTU_HARNESS_CONTROL: control, PINTU_HARNESS_QUIET: "1", PINTU_HARNESS_UPDATES: "http://127.0.0.1:8798", PINTU_HARNESS_CERT: join(tmp, "ours-cert.pem") },
  Args: ["--data-dir", join(tmp, "data"), "--secrets", "file"],
}));
mkdirSync(join(tmp, "data"));
writeFileSync(join(tmp, "data/config.json"), JSON.stringify({ local_addr: `127.0.0.1:${port}` }));

const get = async () => { try { return await (await fetch(`http://${control}/update`)).json(); } catch { return null; } };
async function post(a) {
  const r = await fetch(`http://${control}/update/${a}`, { method: "POST" });
  if (!r.ok) throw new Error(`${a}: ${await r.text()}`);
}
async function until(what, ok, ms = 60000) {
  const end = Date.now() + ms;
  let s;
  while (Date.now() < end) { s = await get(); if (s && ok(s)) return s; await sleep(200); }
  throw new Error(`never: ${what}; last: ${JSON.stringify(s)}`);
}
const processes = () => { try { return execFileSync("pgrep", ["-f", join(app, "Contents/MacOS/Pintu")]).toString().trim().split("\n").length; } catch { return 0; } };

try {
  // As the Finder would, so macOS sees the app as itself, not as this
  // script's child; and without the environment this runs in.
  await exec("/usr/bin/env", ["-i", `HOME=${process.env.HOME}`, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "/usr/bin/open", "-n", "-g", app]);
  const first = await until("the app starts", s => s.version === "v0.2.0");
  check("it can update itself", first.state.supported && !first.state.manual, JSON.stringify(first.state));

  // (The updater is there once the app's window is.)
  for (let i = 0; i < 50 && (await post("check").then(() => false, () => true)); i++) await sleep(100);

  console.log("A download that isn't what was built:");
  zip = Buffer.from(good); zip[zip.length >> 1] ^= 1;
  await post("check");
  check("the new version is found", (await get()).state.version === "0.3.0", JSON.stringify(await get()));
  await post("install");
  let s = await until("an answer", s => s.state.error);
  check("refused, and still on offer", s.pid === first.pid && s.state.phase === "available", JSON.stringify(s));

  for (const [what, bad] of [["An app signed with another certificate:", theirs], ["An app signed ad hoc:", unsigned], ["An app with nothing in it:", hollow], ["An app whose signature is broken:", broken]]) {
    console.log(what);
    zip = bad; sum = sha(bad);
    for (let i = 0; i < 50 && (await post("check").then(() => false, () => true)); i++) await sleep(100);
    await post("install");
    s = await until("an answer", s => s.state.error);
    check("refused without restarting, and still on offer", s.pid === first.pid && s.version === "v0.2.0" && s.state.phase === "available", JSON.stringify(s));
    check("the download is gone", readdirSync(dir).sort().join() === "Pintu.app,harness.json", readdirSync(dir).join());
  }

  console.log("The real update, while quitting would ask:");
  zip = good; sum = sha(good);
  await post("seen");
  await post("asked");
  await post("confirm");
  await post("check");
  const t = Date.now();
  await post("install");
  s = await until("the new version runs", s => s.version === "v0.3.0", 90000);
  console.log(`  (${((Date.now() - t) / 1000).toFixed(1)} s)`);
  check("it says so", s.state.last && s.state.last.ok && s.state.last.version === "0.3.0", JSON.stringify(s.state));
  check("it keeps its permissions", s.state.last && !s.state.last.permissions, JSON.stringify(s.state));
  check("nothing newer", !s.state.version && s.state.phase === "idle", JSON.stringify(s.state));
  await sleep(1500);
  check("one Pintu runs", processes() === 1, String(processes()));
  check("nothing is left behind", readdirSync(dir).sort().join() === "Pintu.app,harness.json", readdirSync(dir).join());
  if (failed) console.log(readFileSync(join(tmp, "data/pintu.log"), "utf8").split("\n").filter(l => /permission|level=(WARN|ERROR)/.test(l)).join("\n"));
  await exec("codesign", ["--verify", "--deep", "--strict", app]).then(() => check("the signature holds", true), e => check("the signature holds", false, e.stderr));
} catch (e) {
  check(e.message, false);
  try { console.log(readFileSync(join(tmp, "data/pintu.log"), "utf8").split("\n").slice(-15).join("\n")); } catch {}
} finally {
  const s = await get();
  if (s) process.kill(s.pid);
  server.close();
  await exec("security", ["delete-keychain", keychain]).catch(() => {});
  await sleep(500);
  rmSync(dir, { recursive: true, force: true });
  rmSync(tmp, { recursive: true, force: true });
}
console.log(failed ? `${failed} failed` : "All good.");
process.exit(failed ? 1 : 0);
