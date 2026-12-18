// Recompute the offline walkthrough from real Tessera and Node invocations.
// Only loopback connections, generated credentials and a disposable database.
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { generateKeyPairSync } from "node:crypto";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";

const mode = process.argv[2] ?? "--check";
if (!["--check", "--write", "--json"].includes(mode)) throw Error("Use --check, --write or --json");
const binary = resolve("bin/tessera");
const html = resolve("docs/release.html");
const temp = mkdtempSync(join(tmpdir(), "tessera-publisher-"));
const env = { HOME: temp, TMPDIR: temp, PATH: process.env.PATH };
const save = (name, data) => writeFileSync(join(temp, name), data, { mode: 0o600 });
const keys = {};
const services = {};
let base;
async function serve(bootstrap, action) {
  const child = spawn(binary, ["serve", "--db", "sqlite://" + join(temp, "demo.db"),
    "--addr", "127.0.0.1:0", "--otlp-grpc", "off"], {
    stdio: ["ignore", "pipe", "inherit"], env: { ...env, AUTH_DISABLED: String(bootstrap) },
    cwd: temp, timeout: 60000,
  });
  const closed = once(child, "close");
  try {
    const lines = createInterface({ input: child.stdout });
    const [line] = await Promise.race([
      once(lines, "line"),
      closed.then(() => { throw Error("Demo server did not start"); }),
    ]);
    const [, url] = line.match(/^Open (http:\/\/127\.0\.0\.1:\d+\/)\s/) ?? [];
    assert(url);
    base = url;
    return await action();
  } finally {
    child.kill("SIGINT");
    await closed;
  }
}

async function request(role, path, body, status = 200) {
  const api = path === "mcp" || path === "v1/traces" ? path : "api/v1/" + path;
  const response = await fetch(base + api, {
    method: body ? "POST" : "GET",
    signal: AbortSignal.timeout(10000), redirect: "error",
    headers: { "Content-Type": "application/json", ...(role && { "X-API-Key": keys[role] }) },
    body: body && JSON.stringify(body),
  });
  assert.equal(response.status, status, path + " returned " + response.status);
  return response.json();
}

async function mcp(role, name, args) {
  const { result } = await request(role, "mcp", { jsonrpc: "2.0", id: 1, method: "tools/call",
    params: { name: "tessera_" + name, arguments: args } });
  assert(!result.isError, "Unexpected tool error from " + name);
  assert.deepEqual(result.structuredContent, JSON.parse(result.content[0].text));
  return result.structuredContent;
}

function cli(role, args, status = 0, file) {
  const run = spawnSync(binary, [...args, "-f", "json"], {
    cwd: temp, encoding: "utf8", timeout: 15000,
    env: { ...env, TESSERA_URL: role ? base : "http://127.0.0.1:1", TESSERA_API_KEY: keys[role] ?? "" },
  });
  assert.equal(run.status, status, args.slice(0, 2).join(" ") + " returned " + run.status + " " + run.stderr);
  if (file) save(file, run.stdout);
  return JSON.parse(run.stdout || run.stderr);
}

function catalog(version) {
  const example = { id: "7", title: "The Glass Sea" };
  if (version === "new") example.format = "audio";
  const properties = Object.fromEntries(Object.keys(example).map(k => [k, { type: "string" }]));
  const schema = { type: "object", required: ["id", "title"], properties };
  const spec = {
    openapi: "3.0.3", info: { title: "Catalog", version: "1.0" },
    paths: {
      "/books/{id}": { get: {
        parameters: [{ name: "id", in: "path", required: true, schema: { type: "string" } }],
        responses: { 200: { description: "Book", content: { "application/json": { schema, example } } } },
      } },
      "/authors": { get: { responses: { 200: { description: "Authors" } } } },
    },
  };
  return { example, input: { interface_name: "books", protocol: "openapi", raw_spec: JSON.stringify(spec) } };
}

// The trusted checkout fixture runs before signing keys exist. It exercises
// both orders against a loopback server serving the actual contract example.
function runCase(reader, producer) {
  const cwd = join(temp, reader + "-" + producer);
  mkdirSync(cwd);
  writeFileSync(join(cwd, "catalog.json"), catalog(producer).input.raw_spec);
  const result = spawnSync(process.execPath, ["--test", "--test-reporter=junit", resolve("testdata/release/checkout.test.mjs")],
    { cwd, env: { ...env, READER: reader, CATALOG: producer }, encoding: "utf8", timeout: 15000 });
  const fail = reader === "old" && producer === "new";
  assert.equal(result.status, fail ? 1 : 0);
  if (fail) assert.match(result.stdout, /Unknown book property format/);
  const observed = JSON.parse(readFileSync(join(cwd, "response.json"), "utf8"));
  assert.deepEqual(observed.body, catalog(producer).example);
  if (fail) assert.equal(observed.error, "Unknown book property format");
  return { reader, producer, passed: result.status === 0, report: result.stdout,
    observed,
    trace: JSON.parse(readFileSync(join(cwd, "trace.json"), "utf8")) };
}

async function team(name, bootstrap = false) {
  const auth = bootstrap ? null : "admin";
  const { id } = await request(auth, "teams", { name }, 201);
  keys[name] = (await request(auth, "api-keys", { name: "demo", team_id: id, scopes: [bootstrap ? "admin" : "write"] }, 201)).token;
  assert(keys[name]);
  if (!bootstrap) {
    services[name] = (await request(name, "services", { name, owner_team_id: id, otel_service_name: name }, 201)).id;
  }
}

async function replay() {
  const matrix = ["old", "new"].flatMap(reader => ["old", "new"].map(producer => runCase(reader, producer)));
  const old = catalog("old");
  const next = catalog("new");
  const { publicKey, privateKey } = generateKeyPairSync("ed25519");
  save("checkout.pem", publicKey.export({ type: "spki", format: "pem" }));
  save("signer.pem", privateKey.export({ type: "pkcs8", format: "pem" }));
  save("books.json", next.input.raw_spec);
  for (const role of ["catalog", "checkout", "indexer"]) await team(role);
  const publish = "services/" + services.catalog + "/publish";
  const [baseline] = (await request("catalog", publish, { interfaces: [old.input] }, 201)).contracts;
  const deployment = ["release", "gate", "--service", services.catalog, "--environment", "production"];
  const firstReceipt = await mcp("catalog", "release", { contract_id: baseline.id, section: "current", initial_interfaces: ["books"] });
  assert(firstReceipt.current && firstReceipt.deployment_baselines_checked);
  assert(cli("catalog", [...deployment, "--contract", baseline.id, "--sha256", firstReceipt.receipt.sha256,
    "--initial-interface", "books"]).current);
  await request(null, "v1/traces", matrix[0].trace);
  const operation = "GET /books/{id}";
  const check = () => mcp("catalog", "check_contract", {
    service: services.catalog, ...next.input, expected_contract_id: baseline.id,
    include_evidence: true, compact: true,
  });
  function declare(role, op) {
    return cli(role, ["dependency", "declare", "--consumer", services[role], "--producer", services.catalog,
      "--interface", baseline.interface_id, "--operation", op]);
  }
  function protect(role, dep, signed = false) {
    cli(role, ["dependency", "condition", dep.id, "--if-updated-at", dep.updated_at,
      "--trigger", signed ? "signed_operation_change" : "operation_change",
      ...(signed ? ["--verification-key", "checkout.pem"] : [])]);
  }
  const checkout = declare("checkout", operation);
  protect("indexer", declare("indexer", "GET /authors"));
  const before = await check();
  assert(before.safe_to_ship);
  assert.equal(before.changes[0].diff.changes[0].code, "RESPONSE_FIELD_ADDED");
  protect("checkout", checkout, true);
  const after = await check();
  assert(after.requires_proposal && !after.safe_to_ship);
  assert.deepEqual(after.affected_services.map(s => s.service_name), ["checkout"]);
  const calls = after.evidence.rows.find(r => r.consumer === "checkout" && r.source === "otlp");
  assert.equal(calls?.observed_calls, 1);
  const { changeset } = await request("catalog", publish, { interfaces: [next.input] }, 202);
  const { next_action: action } = await mcp("checkout", "get_changeset", { changeset_id: changeset.id, action_only: true });
  assert.equal(action.kind, "verify_signed_check");
  const draft = cli("checkout", ["release", "show", "--changeset", changeset.id, "--proposed"], 0, "draft.json");
  assert.equal(draft.sha256, action.signed_check.proposal.sha256);
  const required = ["--junit-test", "test#checkout reads a book"];
  const common = ["--file", "draft.json", "--sha256", draft.sha256, "--if-response", "none", "--from-contract", baseline.id];
  const sign = ["release", "attest", ...common, "--spec", "books=books.json", "--consumer", services.checkout,
    "--private-key", "signer.pem", "--report", "checkout.xml", ...required];
  save("checkout.xml", matrix[1].report);
  const failed = cli(null, sign, 1);
  assert.match(failed.error, /JUnit report contains a failed/);
  save("checkout.xml", matrix[3].report);
  cli(null, sign, 0, "proof.json");
  const trust = ["--trusted-key", services.checkout + "=checkout.pem", "--report", "checkout.xml", ...required];
  assert(cli(null, ["release", "verify-check", ...common, ...trust, "--attestation", "proof.json"]).verified);
  const ack = ["changeset", "ack", changeset.id, "--consumer", services.checkout,
    "--if-response", "none", "--response", "approved", "--attestation", "proof.json"];
  const denied = cli("catalog", ack, 1);
  assert.equal(denied.status, 403);
  const approved = cli("checkout", ack);
  assert.equal(approved.changeset.status, "published");
  const contract = approved.published_contracts[0].id;
  const published = await mcp("catalog", "release", { contract_id: contract, section: "obligations" });
  assert.equal(published.unmet, 0);
  const pins = ["--contract", contract, "--sha256", published.receipt.sha256, "--from-contract", baseline.id,
    "--require-authenticated", "--require-baseline", "--spec", "books.json", ...trust];
  const gate = [...deployment, ...pins];
  const first = cli("catalog", gate);
  assert(first.current && first.deployment_baselines_checked);
  // A second consumer can acquire a review requirement after publication.
  const extra = declare("indexer", operation);
  assert(cli("catalog", gate).current);
  protect("indexer", extra);
  const later = cli("catalog", gate, 1);
  const status = await mcp("catalog", "release", { contract_id: contract, section: "current",
    expected_sha256: published.receipt.sha256, from_contract_ids: [baseline.id] });
  assert(status.deployment_baselines_checked);
  assert.equal(status.current, false);
  assert.deepEqual(later.holds, status.holds);
  assert.equal(later.holds[0].consumer_id, services.indexer);
  cli("catalog", ["release", "show", "--contract", contract], 0, "receipt.json");
  const saved = cli(null, ["release", "verify", "--file", "receipt.json", ...pins]);
  assert(saved.verified);
  // Retain just these fields. No keys, volatile IDs, reports or timestamps.
  return {
    operation, calls: calls.observed_calls,
    matrix: matrix.map(({ reader, producer, passed, observed }) => ({ reader, producer, passed, ...observed })),
    change: before.changes[0].diff.changes[0].code,
    unprotected: before.safe_to_ship, protected: after.safe_to_ship, affected: after.affected_services.map(s => s.service_name),
    action: action.kind, failed: failed.error, producerApproval: denied.status,
    decision: published.decision, required: published.required, unmet: published.unmet,
    initial: first.current, historical: saved.verified, current: status.current,
    hold: { code: status.holds[0].code, consumer: status.holds[0].consumer, operation: status.holds[0].operation },
  };
}

try {
  await serve(true, () => team("admin", true));
  const data = await serve(false, replay);
  if (mode === "--json") console.log(JSON.stringify(data, null, 2));
  else {
    const page = readFileSync(html, "utf8");
    const marker = /(<script type="application\/json" id="capture">)(.*?)(<\/script>)/s;
    assert(marker.test(page));
    if (mode === "--write") {
      writeFileSync(html, page.replace(marker, (_, open, _old, close) =>
        open + JSON.stringify(data).replaceAll("<", "\\u003c") + close));
    } else {
      assert.deepEqual(JSON.parse(page.match(marker)[2]), data);
      console.log("Verified four decoder pairs, trace, independent approval, named test and changed release conditions.");
    }
  }
} finally {
  rmSync(temp, { recursive: true, force: true });
}
