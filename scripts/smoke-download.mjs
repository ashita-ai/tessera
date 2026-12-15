// Run the packaged executable in a fresh project, without a development server.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { chmodSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, isAbsolute, join, resolve } from "node:path";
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

async function withExplore(cwd, flags, check) {
  const child = spawn(binary, ["explore", ".", ...flags], {
    cwd, stdio: ["ignore", "pipe", "inherit"], timeout: 120000,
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
    await check(url);
  } finally {
    child.kill();
    await closed;
  }
}

const cwd = mkdtempSync(join(tmpdir(), "tessera first run "));
try {
  writeFileSync(join(cwd, "compose.yaml"), `services:
  app: {image: app, depends_on: [catalog]}
  catalog: {image: catalog}
`);
  const config = JSON.parse(execFileSync(binary, ["mcp", "--local", ".", "--print-config"], {
    cwd, encoding: "utf8", timeout: 15000,
  }));
  const { command, args } = config.mcpServers.tessera;
  assert(isAbsolute(command) && isAbsolute(args[2]));
  assert.deepEqual(args.slice(0, 2), ["mcp", "--local"]);
  // A desktop client need not use the working directory of the checkout.
  const agent = execFileSync(command, args, {
    cwd: directory, encoding: "utf8", timeout: 15000,
    input: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "tessera_context" } }) + "\n",
  });
  const { result } = JSON.parse(agent);
  assert.equal(result.structuredContent.coverage.services, 2);
  assert(result.structuredContent.results.some(row => row.consumer === "app" && row.producer === "catalog" &&
    row.source === "docker-compose:depends_on" && !row.operation && !row.call));
  assert.deepEqual(JSON.parse(result.content[0].text), result.structuredContent);
  assert.deepEqual(readdirSync(cwd), ["compose.yaml"]);
  console.log("Inspected a fresh checkout over MCP without a database");
  const review = useBrowser ? await import("../frontend/browser/review.mjs") : null;
  const checkReview = review?.prepareReview(cwd);
  await withExplore(cwd, [], async url => {
    // Consume every response, including the JS bundle, before reusing the
    // connection. A stalled body should identify the request in the CI log.
    async function request(path, options = {}) {
      const target = new URL(path, url);
      const label = `${options.method ?? "GET"} ${target.pathname}`;
      const start = performance.now();
      try {
        const response = await fetch(target, { ...options, signal: AbortSignal.timeout(15000) });
        const text = await response.text();
        assert.equal(response.status, 200, `${label} returned ${response.status} ${text.slice(0, 200)}`);
        return { headers: response.headers, text };
      } catch (cause) {
        throw new Error(`${label} failed after ${Math.round(performance.now() - start)} ms`, { cause });
      }
    }
    const health = JSON.parse((await request("healthz")).text);
    assert.equal(health.version, version);
    assert.equal(health.explore.services, 2);
    assert.equal(health.explore.dependencies, useBrowser ? 2 : 1);
    const { text: page } = await request("/");
    const [asset] = page.match(/\/assets\/index-[\w-]+\.js/) ?? [];
    assert(asset, "Missing embedded UI");
    const bundle = await request(asset);
    assert.match(bundle.headers.get("content-type"), /javascript/);
    assert(bundle.text.length > 0, "Empty embedded UI bundle");
    // The two SDKs export separately. The server only supplies its route
    // template in the span name, as seen with Go's otelhttp instrumentation.
    const attr = (key, stringValue) => ({ key, value: { stringValue } });
    async function exportSpan(service, span) {
      await request("v1/traces", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          resourceSpans: [{
            resource: { attributes: [attr("service.name", service)] },
            scopeSpans: [{ spans: [span] }],
          }],
        }),
      });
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
      await checkExplore(url, sendCall, checkReview);
    } else {
      await sendCall();
    }
    const graph = JSON.parse((await request("api/v1/topology")).text);
    assert.equal(graph.nodes.length, 2);
    assert.equal(graph.edges.length, 1);
    const [edge] = graph.edges;
    assert.equal(edge.consumer_name, "app");
    assert.equal(edge.producer_name, "catalog");
    assert.equal(edge.total_calls, 1);
    assert(edge.operations.some(op => op.operation_key === "GET /items/{id}" && op.call_count === 1));

    const scan = JSON.parse((await request("api/v1/explore/scan")).text);
    assert.equal(scan.path, basename(cwd));
    assert.deepEqual(scan.services.map(node => node.name).sort(), ["app", "catalog"]);
    assert(!scan.dependencies.some(dep => dep.operation_key === "GET /items/{id}"));
    console.log(`${binary} served the UI, preserved the initial scan and mapped a split OTLP call`);
  });
  if (useBrowser) {
    const history = review.preparePinnedReview(cwd);
    await withExplore(cwd, history.flags, history.check);
    const { checkRebase } = await import("../frontend/browser/rebase.mjs");
    await checkRebase(binary, cwd);
  }
  assert.deepEqual(readdirSync(cwd).sort(), useBrowser ? [".git", "compose.yaml", "services"] : ["compose.yaml"]);
} finally {
  rmSync(cwd, { recursive: true, force: true });
}
