// Run only Tessera's own client. No network requests, repositories or
// scripts from scanned projects are executed.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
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
const fixtures = {
  deleteDependency: { id: token, updated_at: "2026-01-01T00:00:00Z" },
  setReleaseCondition: { id: token, expected_updated_at: "2026-01-01T00:00:00Z", trigger: "operation_change" },
};
for (const [name, method] of Object.entries(api)) {
  // Most route arguments are scalar IDs. Give destructured inputs a real shape.
  const args = Object.hasOwn(fixtures, name)
    ? [fixtures[name]]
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

// Trace the running client's consumers in the checkout, even if the developer
// hasn't committed the changes yet. Locate the lines by expression so moving
// a component or adding imports cannot accidentally test the adjacent field.
const detail = "frontend/src/pages/ServiceDetailPage.tsx";
const teams = "frontend/src/pages/TeamsPage.tsx";
const cases = [
  [detail, "detail?.service.id", "GET /api/v1/services/{id}", "service", "api.getService("],
  [detail, "detail?.interfaces?.length", "GET /api/v1/services/{id}", "interfaces", "api.getService("],
  [teams, "teamsData?.teams", "GET /api/v1/teams", "teams", "api.listTeams"],
  [teams, "webhooksData?.webhooks", "GET /api/v1/webhooks", "webhooks", "api.listWebhooks("],
  [teams, "keysData?.api_keys", "GET /api/v1/api-keys", "api_keys", "api.listAPIKeys("],
];
function lineOf(file, expression) {
  const lines = readFileSync(file, "utf8").split("\n");
  const line = lines.findIndex(text => text.includes(expression)) + 1;
  assert.ok(line, `Missing fixture ${expression} in ${file}`);
  return line;
}
const messages = cases.map(([file, expression], id) => JSON.stringify({
  jsonrpc: "2.0", id: id + 1, method: "tools/call",
  params: { name: "tessera_impact", arguments: { file, line: lineOf(file, expression) } },
}));
const output = execFileSync("./bin/tessera", ["mcp", "--local", process.cwd()], {
  encoding: "utf8", input: messages.join("\n") + "\n",
});
const replies = new Map(output.trim().split("\n").map(line => {
  const { id, result } = JSON.parse(line);
  return [id, result?.structuredContent];
}));
for (const [index, [file, expression, operation, field, call]] of cases.entries()) {
  const trace = replies.get(index + 1);
  assert.equal(trace?.total_matches, 1, expression);
  const [hit] = trace.results;
  assert.equal(hit.operation, operation);
  const [site] = hit.call_sites;
  assert.match(site.location, /^frontend\/src\/lib\/api\.ts:\d+$/);
  assert.equal(site.possible_read?.field, field, expression);
  assert.equal(site.possible_read.location, `${file}:${lineOf(file, expression)}`);
  assert.equal(site.possible_read.client_call, `${file}:${lineOf(file, call)}`);
  if (file === detail) {
    assert.deepEqual(hit.response_keys?.map(key => key.field), [field]);
    assert.match(hit.response_keys[0].location, /^internal\/api\/handlers\.go:\d+$/);
  }
}
console.log(`Verified ${cases.length} field reads through the imported client.`);
