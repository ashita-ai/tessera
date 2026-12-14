// Run the packaged executable in a fresh project, without a development server.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { chmodSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";

const [, , directory, version] = process.argv;
assert(directory && version, "Usage: node scripts/smoke-download.mjs DIRECTORY VERSION");
const windows = process.platform === "win32";
const os = windows ? "windows" : process.platform;
// A runner can use an emulated Node build. Exercise the runner's native download.
const cpu = (process.env.RUNNER_ARCH || process.arch).toLowerCase();
const arch = cpu === "x64" ? "amd64" : cpu;
const binary = resolve(directory, `tessera-${os}-${arch}${windows ? ".exe" : ""}`);
if (!windows) chmodSync(binary, 0o755);
assert.equal(execFileSync(binary, ["--version"], { encoding: "utf8", timeout: 10000 }).trim(),
  `tessera version ${version}`);

const cwd = mkdtempSync(join(tmpdir(), "tessera first run "));
try {
  writeFileSync(join(cwd, "compose.yaml"), `services:
  app: {image: app, depends_on: [cache]}
  cache: {image: 'redis:7'}
`);
  const child = spawn(binary, ["explore", "."], {
    cwd, stdio: ["ignore", "pipe", "inherit"], timeout: 30000,
  });
  const closed = once(child, "close");
  try {
    const lines = createInterface({ input: child.stdout });
    const [first] = await Promise.race([
      once(lines, "line"),
      closed.then(() => { throw new Error("Explore exited before printing the map URL"); }),
    ]);
    const [, url] = first.match(/^Open (http:\/\/127\.0\.0\.1:\d+\/)(?:\s|$)/) ?? [];
    assert(url, `Missing loopback address in ${first}`);
    async function get(path) {
      const response = await fetch(new URL(path, url), { signal: AbortSignal.timeout(5000) });
      assert.equal(response.status, 200, path);
      return response;
    }
    const health = await (await get("healthz")).json();
    assert.equal(health.version, version);
    assert.equal(health.explore.services, 2);
    assert.equal(health.explore.dependencies, 1);
    const page = await (await get("/")).text();
    const [asset] = page.match(/\/assets\/index-[\w-]+\.js/) ?? [];
    assert(asset, "Missing embedded UI");
    assert.match((await get(asset)).headers.get("content-type"), /javascript/);
    console.log(`${binary} served the UI and mapped both services`);
  } finally {
    child.kill();
    await closed;
  }
  assert.deepEqual(readdirSync(cwd), ["compose.yaml"]);
} finally {
  rmSync(cwd, { recursive: true, force: true });
}
