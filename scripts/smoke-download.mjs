// Run the packaged executable in a fresh project, without a development server.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { chmodSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, join, resolve } from "node:path";
import { createInterface } from "node:readline";

const [, , directory, version, option] = process.argv;
const useBrowser = option === "--browser";
assert(directory && version && (!option || useBrowser), "Usage: node scripts/smoke-download.mjs DIRECTORY VERSION [--browser]");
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
  app: {image: app, depends_on: [catalog]}
  catalog: {image: catalog}
`);
  const child = spawn(binary, ["explore", "."], {
    cwd, stdio: ["ignore", "pipe", "inherit"], timeout: useBrowser ? 120000 : 30000,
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
    // The two SDKs export separately. The server only supplies its route
    // template in the span name, as seen with Go's otelhttp instrumentation.
    const attr = (key, stringValue) => ({ key, value: { stringValue } });
    async function exportSpan(service, span) {
      const response = await fetch(new URL("v1/traces", url), {
        method: "POST",
        signal: AbortSignal.timeout(5000),
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          resourceSpans: [{
            resource: { attributes: [attr("service.name", service)] },
            scopeSpans: [{ spans: [span] }],
          }],
        }),
      });
      assert.equal(response.status, 200, await response.text());
    }
    async function sendCall() {
      const traceId = "0123456789abcdef0123456789abcdef";
      const parentSpanId = "1111111111111111";
      const method = attr("http.request.method", "GET");
      await exportSpan("app", {
        traceId, spanId: parentSpanId, kind: 3, name: "HTTP GET",
        attributes: [method, attr("server.address", "127.0.0.1")],
      });
      await exportSpan("catalog", {
        traceId, parentSpanId, spanId: "2222222222222222", kind: 2, name: "GET /items/{id}",
        attributes: [method, attr("url.path", "/items/42")],
      });
    }
    if (useBrowser) {
      const { checkExplore } = await import("../frontend/browser/explore.mjs");
      await checkExplore(url, sendCall);
    } else {
      await sendCall();
    }
    const graph = await (await get("api/v1/topology")).json();
    assert.equal(graph.nodes.length, 2);
    assert.equal(graph.edges.length, 1);
    const [edge] = graph.edges;
    assert.equal(edge.consumer_name, "app");
    assert.equal(edge.producer_name, "catalog");
    assert.equal(edge.total_calls, 1);
    assert(edge.operations.some(op => op.operation_key === "GET /items/{id}" && op.call_count === 1));

    const scan = await (await get("api/v1/explore/scan")).json();
    assert.equal(scan.path, basename(cwd));
    assert.deepEqual(scan.services.map(node => node.name).sort(), ["app", "catalog"]);
    assert(!scan.dependencies.some(dep => dep.operation_key === "GET /items/{id}"));
    console.log(`${binary} served the UI, preserved the initial scan and mapped a split OTLP call`);
  } finally {
    child.kill();
    await closed;
  }
  assert.deepEqual(readdirSync(cwd), ["compose.yaml"]);
} finally {
  rmSync(cwd, { recursive: true, force: true });
}
