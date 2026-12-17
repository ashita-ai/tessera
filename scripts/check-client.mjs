// Run only Tessera's own client. No network requests, repositories or
// scripts from scanned projects are executed.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";

const token = "sample-path-argument";
const observed = new Set();
let requests = 0;
globalThis.fetch = async (path, init) => {
  const url = new URL(path, "http://localhost");
  assert.equal(url.origin, "http://localhost");
  assert.ok(!url.pathname.includes("undefined"), `Supply a fixture for ${path}`);
  observed.add(`${init?.method ?? "GET"} ${url.pathname.replaceAll(token, "{}")}`);
  requests++;
  return Response.json({});
};

const { api } = await import("../frontend/src/lib/api.ts");
for (const [name, method] of Object.entries(api)) {
  // Most route arguments are scalar IDs. Give destructured inputs a real shape.
  const args = name === "deleteDependency"
    ? [{ id: token, updated_at: "2026-01-01T00:00:00Z" }]
    : Array(method.length).fill(token);
  const before = requests;
  await method(...args);
  assert.equal(requests, before + 1, `Expected one HTTP request from api.${name}`);
}

const scan = JSON.parse(execFileSync("./bin/tessera", ["scan", ".", "--format", "json"], {
  encoding: "utf8", maxBuffer: 16 << 20,
}));
const calls = scan.dependencies.filter((edge) =>
  edge.consumer === "frontend" && edge.source === "code:http" && edge.operation_key !== "*");
const inferred = new Set(calls.map((edge) => edge.operation_key.replace(/\{[^}]*\}/g, "{}")));
assert.ok(observed.size > 0);
assert.deepEqual(inferred, observed, "Static operations must agree with the requests made by the client");
console.log(`Verified ${observed.size} HTTP operations from ${requests} client calls.`);
