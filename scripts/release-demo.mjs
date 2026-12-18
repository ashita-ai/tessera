// Recompute the offline walkthrough from real Tessera and Node invocations.
// Only loopback connections, generated credentials and a disposable database.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { generateKeyPairSync } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { releaseFixture } from "./lib/release-fixture.mjs";

const mode = process.argv[2] ?? "--check";
if (!["--check", "--write", "--json", "--browser"].includes(mode)) throw Error("Use --check, --write, --json or --browser");
const binary = resolve("bin/tessera");
const html = resolve("docs/release.html");
const temp = mkdtempSync(join(tmpdir(), "tessera-publisher-"));
const { env, save, services, request, cli, mcp, team, run, connection } = releaseFixture(binary, temp);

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

// Exercise policy enforcement even with the local flag explicitly disabled.
function traceGate(service, contract, baseline, digest, max_breaking_trace_age) {
  save("trace-policy.json", JSON.stringify({ version: 1, service_id: service, environment: "production", require: ["breaking_traces"], max_breaking_trace_age }));
  const policy = cli(null, ["release", "policy", "trace-policy.json"]);
  return ["release", "gate", "--policy", "trace-policy.json", "--policy-sha256", policy.policy_sha256,
    "--contract", contract, "--from-contract", baseline, "--sha256", digest, "--require-breaking-traces=false"];
}

// An unrelated dependency can leave the removal of another route unreviewed.
async function checkUncoveredRemoval(input) {
  await team("library");
  const service = services.library;
  const publish = "services/" + service + "/publish";
  const [baseline] = (await request("library", publish, { interfaces: [input] }, 201)).contracts;
  cli("checkout", ["dependency", "declare", "--consumer", services.checkout, "--producer", service,
    "--interface", baseline.interface_id, "--operation", "GET /books/{id}"]);
  const spec = JSON.parse(input.raw_spec);
  delete spec.paths["/authors"];
  const candidate = { ...input, raw_spec: JSON.stringify(spec) };
  save("removal.json", candidate.raw_spec);
  const args = { service, ...candidate, expected_contract_id: baseline.id, summary_only: true };
  const control = await mcp("library", "check_contract", { ...args, ...input, require_breaking_traces: true });
  assert(control.safe_to_ship, control.summary);
  const ordinary = await mcp("library", "check_contract", args);
  assert(ordinary.safe_to_ship && ordinary.breaking_coverage.without_specific_caller === 1);
  const held = await mcp("library", "check_contract", { ...args, require_breaking_callers: true });
  assert(!held.safe_to_ship && !held.requires_proposal);
  assert.equal(held.breaking_coverage.example.operation, "GET /authors");
  const policy = "--require-breaking-callers";
  const checked = cli("library", ["check", "--service", service, "--spec", "removal.json", "--interface", "books",
    "--expected-contract-id", baseline.id, policy], 1, undefined, "brief");
  assert.deepEqual(checked, held);
  const [target] = (await request("library", publish, { interfaces: [candidate] }, 201)).contracts;
  const live = await mcp("library", "release", { section: "missing_callers", contract_id: target.id, from_contract_ids: [baseline.id] });
  assert.deepEqual(live.items, [held.breaking_coverage.example]);
  const gate = ["release", "gate", "--contract", target.id, "--service", service, "--environment", "production",
    "--from-contract", baseline.id, "--sha256", live.publication.sha256];
  assert(cli("library", gate).current);
  assert.equal(cli("library", [...gate, policy], 1).code, "MISSING_BREAKING_CALLERS");
  const tracePolicy = "--require-breaking-traces";
  assert.equal(cli("library", [...gate, tracePolicy], 1).code, "MISSING_BREAKING_TRACES");
  const forced = traceGate(service, target.id, baseline.id, live.publication.sha256);
  assert.equal(cli("library", forced, 1).code, "MISSING_BREAKING_TRACES");
  const gaps = await mcp("library", "release", { section: "missing_traces", contract_id: target.id, from_contract_ids: [baseline.id] });
  assert.deepEqual(gaps.items, [{ ...held.breaking_coverage.example, trace_gap: "no_server_span" }]);
}

// A declared caller and server-only traffic must both fail the trace check.
// One matching pair suffices even when a separate request remains unattributed.
async function checkTraceCoverage(input) {
  await team("warehouse");
  const service = services.warehouse;
  const [baseline] = (await request("warehouse", "services/" + service + "/publish", { interfaces: [input] }, 201)).contracts;
  cli("checkout", ["dependency", "declare", "--consumer", services.checkout, "--producer", service,
    "--interface", baseline.interface_id, "--operation", "GET /books/{id}"]);
  const spec = JSON.parse(input.raw_spec);
  delete spec.paths["/books/{id}"];
  const args = { service, ...input, raw_spec: JSON.stringify(spec), expected_contract_id: baseline.id, summary_only: true };
  async function check(linked, unconfirmed) {
    const report = await mcp("warehouse", "check_contract", { ...args, require_breaking_traces: true });
    const coverage = report.breaking_coverage;
    assert.equal(coverage.without_specific_caller, 0);
    assert.equal(coverage.trace_linked_operations, linked);
    assert.equal(coverage.trace_example?.trace_gap, linked ? undefined : unconfirmed ? "no_linked_caller" : "no_server_span");
    assert.equal(coverage.with_unconfirmed_spans ?? 0, unconfirmed);
    assert.equal(report.summary.startsWith("Linked traces required"), !linked);
    assert(report.requires_proposal && !report.safe_to_ship);
  }
  const attr = (key, stringValue) => ({ key, value: { stringValue } });
  function span(name, kind, traceId, spanId, parentSpanId) {
    return {
      resource: { attributes: [attr("service.name", name)] },
      scopeSpans: [{ spans: [{ traceId, spanId, parentSpanId, kind, name: "GET /books/{id}",
        attributes: [attr("http.request.method", "GET"), attr("url.path", "/books/7"), attr("server.address", "warehouse")] }] }],
    };
  }
  await check(0, 0);
  await request(null, "v1/traces", { resourceSpans: [span("warehouse", 2, "3".repeat(32), "4".repeat(16))] });
  await check(0, 1);
  const trace = "5".repeat(32), parent = "6".repeat(16);
  await request(null, "v1/traces", { resourceSpans: [
    span("checkout", 3, trace, parent), span("warehouse", 2, trace, "7".repeat(16), parent),
  ] });
  await check(1, 1);
  const timed = () => mcp("warehouse", "check_contract", { ...args, max_breaking_trace_age: "24h" });
  assert.match((await timed()).summary, /unknown_trace_time/);
  async function timedPair(id, hoursAgo) {
    const trace = id.repeat(32);
    const child = span("warehouse", 2, trace, "7".repeat(16), parent);
    child.scopeSpans[0].spans[0].endTimeUnixNano = String(Date.now() - hoursAgo * 3600000) + "000000";
    await request(null, "v1/traces", { resourceSpans: [span("checkout", 3, trace, parent), child] });
  }
  await timedPair("8", -48); // An invalid future timestamp cannot set a high-water mark.
  assert.match((await timed()).summary, /unknown_trace_time/);
  await timedPair("9", 48);
  assert.match((await timed()).summary, /stale_trace/);
  await timedPair("a", 2);
  const recent = await timed();
  assert(!recent.summary.startsWith("Linked traces required") && recent.requires_proposal);
  await timedPair("b", 48);
  assert.equal((await timed()).breaking_coverage.least_recent_trace.last_linked_at,
    recent.breaking_coverage.least_recent_trace.last_linked_at);
  const { changeset } = await request("warehouse", "services/" + service + "/publish", {
    interfaces: [{ ...input, raw_spec: args.raw_spec }],
  }, 202);
  const approved = cli("checkout", ["changeset", "ack", changeset.id, "--consumer", services.checkout,
    "--if-response", "none", "--response", "approved"]);
  const target = approved.published_contracts[0].id;
  const live = await mcp("warehouse", "release", { section: "missing_traces", contract_id: target, from_contract_ids: [baseline.id] });
  assert.equal(live.total, 0);
  const passed = cli("warehouse", traceGate(service, target, baseline.id, live.publication.sha256));
  assert(passed.current && passed.require_breaking_traces);
  const stale = await mcp("warehouse", "release", { section: "missing_traces", contract_id: target,
    from_contract_ids: [baseline.id], max_breaking_trace_age: "1h" });
  assert.equal(stale.items[0].trace_gap, "stale_trace");
  const strict = traceGate(service, target, baseline.id, live.publication.sha256, "1h");
  assert.equal(cli("warehouse", [...strict, "--max-breaking-trace-age", "24h"], 1).code, "MISSING_BREAKING_TRACES");
  const relaxed = traceGate(service, target, baseline.id, live.publication.sha256, "24h");
  assert.equal(cli("warehouse", relaxed).max_breaking_trace_age, "24h0m0s");
  assert.equal(cli("warehouse", [...relaxed, "--max-breaking-trace-age", "1h"], 1).code, "MISSING_BREAKING_TRACES");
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
  await checkUncoveredRemoval(old.input);
  await checkTraceCoverage(old.input);
  const publish = "services/" + services.catalog + "/publish";
  const [baseline] = (await request("catalog", publish, { interfaces: [old.input] }, 201)).contracts;
  const deployment = ["release", "gate", "--service", services.catalog, "--environment", "production"];
  const firstReceipt = await mcp("catalog", "release", { contract_id: baseline.id, section: "current", initial_interfaces: ["books"] });
  assert(firstReceipt.current && firstReceipt.deployment_baselines_checked);
  assert(cli("catalog", [...deployment, "--contract", baseline.id, "--sha256", firstReceipt.receipt.sha256,
    "--initial-interface", "books", "--require-breaking-traces"]).current);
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
  // Stand-ins for the two reader builds in this fixture.
  const oldReader = "1".repeat(40), newReader = "2".repeat(40);
  save("checkout.xml", matrix[1].report);
  const failed = cli(null, [...sign, "--consumer-commit", oldReader], 1);
  assert.match(failed.error, /JUnit report contains a failed/);
  save("checkout.xml", matrix[3].report);
  cli(null, [...sign, "--consumer-commit", newReader], 0, "proof.json");
  const trust = ["--trusted-key", services.checkout + "=checkout.pem", "--report", "checkout.xml", ...required,
    "--require-consumer-commit", services.checkout + "=" + newReader];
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
  const mixed = cli("catalog", [...gate, "--require-consumer-commit", services.checkout + "=" + oldReader], 1);
  assert.equal(mixed.code, "RELEASE_REJECTED");
  assert(mixed.error.includes(oldReader));
  assert.deepEqual(first.checked_consumer_commits, [services.checkout + "=" + newReader]);
  if (mode === "--browser") {
    const { checkReaderEvidence } = await import("../frontend/browser/reader-evidence.mjs");
    await checkReaderEvidence(connection("checkout"), changeset.id, oldReader, newReader);
  }
  // A second consumer can acquire a review requirement after publication.
  const extra = declare("indexer", operation);
  const ordinary = cli("catalog", gate);
  assert(ordinary.current);
  const freeze = cli("catalog", [...gate, "--freeze-callers"], 1);
  const requireConditions = cli("catalog", [...gate, "--require-caller-conditions"], 1);
  assert.equal(freeze.code, "CALLER_EVIDENCE_CHANGED");
  assert.equal(requireConditions.code, "CALLER_CONDITIONS_MISSING");
  const links = await mcp("catalog", "release", { contract_id: contract, section: "agreements",
    expected_sha256: published.receipt.sha256, from_contract_ids: [baseline.id] });
  assert.equal(links.total, 2);
  assert.equal(links.items[0].consumer_id, services.indexer);
  assert(links.items[0].new && links.items[0].declaration_id && !links.items[0].condition_id);
  assert.equal(links.items[1].consumer_id, services.checkout);
  assert(links.items[1].condition_id);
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
  // A fresh direct review preserves the exact published bytes and uses
  // separate evidence. Even the original signer must cover the new request.
  const direct = ["release", "rollout", "--contract", contract];
  const from = ["--from-contract", baseline.id];
  const preview = cli("catalog", [...direct, "preview", ...from]);
  assert.equal(preview.blocking_consumers, 2);
  assert.equal(preview.signed_conditions, 1);
  const opened = cli("catalog", [...direct, "propose", ...from, "--sha256", published.receipt.sha256,
    "--scope-sha256", preview.scope_sha256, "--if-review", "none"]);
  assert.equal(opened.outstanding.length, 2);
  const proposal = cli("checkout", [...direct, "show", "--proposal"], 0, "rollout.json");
  const respond = (role, choice, previous = "none", proofs = []) => cli(role, [...direct, "respond", choice,
    "--proposal-sha256", proposal.sha256, "--if-response", previous, "--consumer", services[role], ...proofs]);
  const step = ["--file", "rollout.json", "--sha256", proposal.sha256, "--if-response", "none", ...from];
  cli(null, ["release", "attest", ...step, "--spec", "books=books.json", "--consumer", services.checkout,
    "--private-key", "signer.pem", "--report", "checkout.xml", ...required, "--consumer-commit", newReader], 0, "direct-proof.json");
  const proof = ["--attestation", "direct-proof.json"];
  assert(cli(null, ["release", "verify-check", ...step, ...trust, ...proof]).verified);
  const waiting = respond("checkout", "approved", "none", proof);
  assert.deepEqual(waiting.outstanding, [services.indexer]);
  const checkRollout = (review, code) => cli("catalog", [...gate, "--rollout-sha256", review.review_sha256], code);
  assert.equal(checkRollout(waiting, 1).code, "ROLLOUT_REJECTED");
  const approvedStep = respond("indexer", "approved");
  const signedStep = checkRollout(approvedStep, 0);
  const directEvidence = await mcp("checkout", "release", { contract_id: contract, section: "rollout", from_contract_ids: [baseline.id] });
  assert.deepEqual(directEvidence.items.map(item => item.response), ["approved", "approved"]);
  assert.equal(directEvidence.review_sha256, approvedStep.review_sha256);
  assert.equal(signedStep.receipt.sha256, published.receipt.sha256);
  const decision = directEvidence.items.find(item => item.consumer === "indexer");
  const blocked = respond("indexer", "blocked", decision.previous_response_id);
  assert.deepEqual(blocked.outstanding, [services.indexer]);
  const withdrawn = checkRollout(approvedStep, 1);
  assert.equal(withdrawn.code, "ROLLOUT_REJECTED");
  assert.equal(checkRollout(blocked, 1).code, "ROLLOUT_REJECTED");
  const defaultGate = cli("catalog", gate, 1);
  assert(defaultGate.holds.some(h => h.code === "rollout_required"));
  const historical = cli("catalog", ["release", "show", "--contract", contract]);
  assert.equal(historical.sha256, published.receipt.sha256);
  // The earlier approval remains independently verifiable after a block.
  // No server credentials or network access are available to the verifier.
  const archive = cli("catalog", [...direct, "show", "--at-event", signedStep.rollout_event_id], 0, "archive.json");
  assert.equal(archive.review_sha256, signedStep.review_sha256);
  const offline = ["release", "verify", "--file", "receipt.json", ...pins, "--rollout-file", "archive.json"];
  const past = cli(null, [...offline, "--rollout-sha256", signedStep.review_sha256]);
  assert(past.historical && past.verified);
  assert.equal(past.current, undefined);
  assert.equal(past.rollout_event_id, signedStep.rollout_event_id);
  assert.equal(cli(null, [...offline, "--rollout-sha256", blocked.review_sha256], 1).code, "ROLLOUT_REJECTED");
  const blockID = blocked.review.decisions.find(d => d.consumer_id === services.indexer).id;
  cli("indexer", [...direct, "show", "--at-event", blockID], 0, "archive.json");
  assert.equal(cli(null, [...offline, "--rollout-sha256", blocked.review_sha256], 1).code, "ROLLOUT_REJECTED");
  // Retain just these fields. No keys, volatile IDs, reports or timestamps.
  return {
    operation, calls: calls.observed_calls,
    matrix: matrix.map(({ reader, producer, passed, observed }) => ({ reader, producer, passed, ...observed })),
    change: before.changes[0].diff.changes[0].code,
    unprotected: before.safe_to_ship, protected: after.safe_to_ship, affected: after.affected_services.map(s => s.service_name),
    action: action.kind, failed: failed.error, producerApproval: denied.status,
    decision: published.decision, required: published.required, unmet: published.unmet,
    mixed: mixed.code, initial: first.current, historical: saved.verified, current: status.current,
    policies: { ordinary: ordinary.current, freeze: freeze.code, conditions: requireConditions.code,
      added: ordinary.caller_changes.new_links, ...links.caller_changes.agreements },
    rollout: { required: preview.blocking_consumers, waiting: waiting.outstanding.length, approved: signedStep.current,
      withdrawn: withdrawn.code, publicationUnchanged: historical.sha256 === published.receipt.sha256 },
    hold: { code: status.holds[0].code, consumer: status.holds[0].consumer, operation: status.holds[0].operation },
  };
}

try {
  const data = await run(replay);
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
      console.log("Verified four decoder pairs, trace, independent approval, named test, mixed deployment, caller and trace policies, fresh rollout and withdrawal.");
    }
  }
} finally {
  rmSync(temp, { recursive: true, force: true });
}
