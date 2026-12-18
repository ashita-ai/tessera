// Trace an actual Airflow revision through a synthetic release.
// Never execute a project's code, install its dependencies or use a shared server.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash, generateKeyPairSync } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { publicProject } from "./lib/public-project.mjs";
import { releaseFixture } from "./lib/release-fixture.mjs";
import { demoBinary, usage } from "./lib/demo.mjs";

const readersOnly = process.argv[2] === "--readers";
const includeBodies = process.argv[3] === "--json";
const valid = process.argv.length === 2 ||
  (readersOnly && (process.argv.length === 3 || (process.argv.length === 4 && includeBodies)));
usage(`node scripts/check-agent-release.mjs [--readers [--json]]
  --readers   Compare two strict readers over loopback without Tessera.
  --json      Include the observed fixture bodies with --readers.
  No options  Run the complete release review and print a JSON summary after make build.
Both use Git to fetch two pinned Airflow revisions unless TESSERA_AGENT_SAMPLES_DIR/airflow contains them.
See docs/getting-started/airflow.md.`, valid);
const binary = demoBinary(!readersOnly, process.env.TESSERA_BIN || undefined);
const temp = mkdtempSync(join(tmpdir(), "tessera-agent-release-"));
const { run, team, request, connection, services, mcp, cli, save, env } = releaseFixture(binary, temp);
const producer = "airflow-core";
const reader = "strict-reader";
const operation = "GET /api/v2/triggers";
const control = "GET /api/v2/version";
const head = "6e860845b61409a5bf622b648bb5995284732e70";
const spec = "airflow-core/src/airflow/api_fastapi/core_api/openapi/v2-rest-api-generated.yaml";
const models = "airflow-ctl/src/airflowctl/api/datamodels/generated.py";
const bytes = obj => Buffer.byteLength(JSON.stringify(obj));

// Limit the reader model to a strict check of two status fields. Confirm the
// binding at both revisions so a moved or untyped field breaks this fixture.
function members(source) {
  const block = name => source.split("class " + name + "(")[1].split("\nclass ")[0];
  assert.match(block("TriggerCollectionResponse"), /triggers: Annotated\[list\[TriggerDetailResponse\]/);
  assert.match(block("AssetCollectionResponse"), /assets: Annotated\[list\[AssetResponse\]/);
  assert.match(block("AssetResponse"), /watchers: Annotated\[list\[AssetWatcherResponse\]/);
  for (const name of ["TriggerDetailResponse", "AssetWatcherResponse"]) {
    assert.match(block(name), /status: Annotated\[\s*TriggerStatus,/);
  }
  return [...block("TriggerStatus").matchAll(/^    [A-Z_]+ = "([a-z_]+)"$/gm)].map(m => m[1]);
}

// Pin the script that serves the responses. A rebuild under the same
// revision gets different bytes, so it must fail against the original report.
const runner = readFileSync(resolve("testdata/release/triggers.test.mjs"));
const output = source => "fixture=sha256:" + createHash("sha256").update(source).digest("hex");
const artifact = output(runner), rebuilt = output(Buffer.concat([runner, Buffer.from("\n")]));

// A test name alone cannot establish that the request completed or the
// reader saw the expected status. Check the observations separately.
const observations = [];
function exercise(values, status, pass, build, server, serving = []) {
  assert(server.values.includes(status));
  for (const s of serving) assert(s.values.includes("failing"));

  const log = join(temp, "requests.jsonl");
  save("requests.jsonl", "");
  const r = spawnSync(process.execPath, ["--test", "--test-reporter=junit", resolve("testdata/release/triggers.test.mjs")], {
    cwd: temp, env: { ...env, TESSERA_FIXTURE_LOG: log, READER_ENUM: JSON.stringify(values), TRIGGER_STATUS: status, READER_BUILD: build, PRODUCER_BUILD: server.rev,
      SERVING_BUILDS: JSON.stringify(serving.map(s => s.rev)) },
    timeout: 15000, encoding: "utf8",
  });
  assert.equal(r.status, pass ? 0 : 1);
  const rows = readFileSync(log, "utf8").trim().split("\n").filter(Boolean).map(line => JSON.parse(line));
  const expected = [{ rev: server.rev, decoded: status }, ...serving.map(s => ({ rev: s.rev, decoded: "failing" }))];
  assert.equal(rows.length, 2 * expected.length, "Need both response bodies for each serving revision and status");
  for (const { rev, decoded } of expected) {
    for (const route of ["triggers", "assets"]) {
      const row = rows.find(r => r.route === route && r.serving === rev && r.decoded === decoded);
      assert(row, "Missing " + route + " response with status " + decoded + " from " + rev);
      assert.equal(row.http, 200);
      assert.equal(row.supported, pass);
      const { body } = row;
      const field = route === "triggers" ? body.triggers?.[0]?.status : body.assets?.[0]?.watchers?.[0]?.status;
      assert.equal(field, decoded, "Unexpected " + route + " status in response body");
      observations.push({ reader: build, ...row });
    }
  }
  for (const route of ["triggers", "assets"]) {
    assert(r.stdout.includes('name="reads ' + route + ' status ' + status + ' [' + build + '] from ' + server.rev + " " + artifact + '"'));
    for (const s of serving) {
      assert(r.stdout.includes('name="reads ' + route + ' status failing [' + build + '] from ' + server.rev + " served by " + s.rev + " " + artifact + '"'));
    }
    if (!pass) assert(r.stdout.includes("Unsupported " + route + " status finished"));
  }
  return r.stdout;
}

async function replay(project) {
  const { base, git } = project;
  assert.equal(base, "3cd59f28062e53f9cf5634d3e4f3d84e628338cf");
  const [old, next] = [base, head].map(rev => {
    const raw = git("show", rev + ":" + spec);
    const values = members(git("show", rev + ":" + models));
    const list = raw.match(/^    TriggerStatus:\n      type: string\n      enum:\n((?:      - [a-z_]+\n)+)/m);
    assert(list);
    assert.deepEqual(list[1].trim().split(/\s*-\s+/).slice(1), values);
    return { raw, values, rev };
  });
  assert.deepEqual(next.values, [...old.values, "finished"]);
  exercise(old.values, "failing", true, base, old);
  const stale = exercise(next.values, "failing", true, head, old);
  exercise(old.values, "failing", true, base, next);
  const common = exercise(next.values, "failing", true, head, next);
  const failed = exercise(old.values, "finished", false, base, next);
  if (readersOnly) {
    exercise(next.values, "finished", true, head, next);
    if (includeBodies) {
      console.log(JSON.stringify({ base, head, observations }));
      return;
    }
    console.log("Airflow TriggerStatus · strict field checks over loopback");
    console.log("Parent " + base + "\nChange " + head);
    console.log("\nReader   Server   HTTP   Status     Triggers  Asset watchers");
    const version = sha => (sha === base ? "Parent" : "Change").padEnd(9);
    const verdict = accepted => accepted ? "accept" : "reject";
    for (let i = 0; i < observations.length; i += 2) {
      const row = observations[i];
      console.log(version(row.reader) + version(row.serving) + String(row.http).padEnd(7) +
        row.decoded.padEnd(11) + verdict(row.supported).padEnd(10) + verdict(observations[i + 1].supported));
    }
    console.log("\nThe responses are fixtures. The accepted values come from the pinned reader definitions.");
    return;
  }
  const onlyNext = exercise(next.values, "finished", true, head, next, [next]);
  const passed = exercise(next.values, "finished", true, head, next, [next, old]);

  const { privateKey, publicKey } = generateKeyPairSync("ed25519");
  save("reader.pem", publicKey.export({ type: "spki", format: "pem" }));
  save("private.pem", privateKey.export({ type: "pkcs8", format: "pem" }));
  save("candidate.yaml", next.raw);
  for (const name of [producer, reader, "monitor"]) await team(name);
  const service = services[producer];
  const publish = "services/" + service + "/publish";
  const input = raw_spec => ({ raw_spec, interface_name: "rest", protocol: "openapi" });
  const [contract] = (await request(producer, publish, { interfaces: [input(old.raw)], commit_sha: base }, 201)).contracts;
  const check = raw => mcp(producer, "check_contract", { service, ...input(raw),
    expected_contract_id: contract.id, require_baseline: true, summary_only: true });
  function declare(role, op, signed) {
    const dep = cli(role, ["dependency", "declare", "--producer", service, "--consumer", services[role],
      "--interface", contract.interface_id, "--operation", op]);
    return cli(role, ["dependency", "condition", dep.id, "--if-updated-at", dep.updated_at, "--trigger",
      ...(signed ? ["signed_operation_change", "--verification-key", "reader.pem"] : ["operation_change"])]);
  }
  const monitor = declare("monitor", control, false);
  const standing = cli("monitor", ["dependency", "inspect", monitor.id]);
  assert.equal(standing.terms.operation, control);
  assert.equal(standing.terms.release_condition.id, monitor.release_condition.id);
  const pin = ["--require-agreement", monitor.id + "=" + standing.sha256];
  const before = await check(next.raw);
  assert(before.safe_to_ship && !before.requires_proposal);
  declare(reader, operation, true);
  const after = await check(next.raw);
  assert(after.requires_proposal && !after.safe_to_ship);
  assert.deepEqual(after.consumers.map(c => c.consumer), [reader]);
  assert.equal(after.signed_conditions, 1);
  assert.equal(after.breaking_changes, 0);
  assert.equal(after.interfaces[0].source_sha256, createHash("sha256").update(next.raw).digest("hex"));
  assert.notEqual(before.check_token, after.check_token);
  assert((await check(old.raw)).safe_to_ship);
  const pinned = (args, status = 0) => cli(producer, args, status, undefined, "brief", project.dir);
  const compare = ["check", "--service", service, "--spec", spec, "--interface", "rest",
    "--expected-contract-id", contract.id, "--head", head, "--base"];
  assert.equal(pinned([...compare, head], 1).code, "BASELINE_SOURCE_MISMATCH");
  const concise = pinned([...compare, base], 1);
  assert.deepEqual(concise, { ...after, base_commit: base, head_commit: head });
  assert.equal(concise.interfaces[0].baseline_source_sha256, createHash("sha256").update(old.raw).digest("hex"));

  const sizes = { check: bytes(after) };
  await project.local(async ({ first, call }) => {
    assert.equal(first.review.gate, "pass");
    for (const [op, who] of [[operation, reader], [control, "monitor"], [operation + "/{trigger_id}/logs", null]]) {
      const plan = await call("plan", { service: producer, operation: op, change: "change_operation" });
      const t = plan.target;
      assert.equal(t.registered_conditions, who ? 1 : 0);
      assert.deepEqual((t.conditions || []).map(c => c.consumer), who ? [who] : []);
      assert.equal(t.preview_arguments.expected_contract_id, contract.id);
      const preview = await mcp(producer, "preview_operation", t.preview_arguments);
      assert.equal(preview.reviews_if_compatible, who ? 1 : 0);
      if (op === operation) {
        sizes.plan = bytes(plan);
        sizes.preview = bytes(preview);
        assert.equal(preview.signed_conditions, 1);
        assert(t.test_candidates.some(c => c.role !== "mock_handler"));
      }
    }
  }, connection(producer));
  for (const size of Object.values(sizes)) assert(size < 8192);


  // Single-spec CLI and MCP preserve guarantees. An HTTP submission that
  // implicitly drops them must fail even if it has exactly the same source.
  const mismatched = { interfaces: [input(next.raw)], commit_sha: head, check_token: after.check_token };
  assert.equal((await request(producer, publish, mismatched, 409)).code, "CHECK_STALE");
  const submit = ["publish", "--service", service, "--spec", spec, "--interface", "rest",
    "--head", concise.head_commit, "--check-token"];
  assert.equal(pinned([...submit, before.check_token], 1).code, "CHECK_STALE");
  const submission = pinned([...submit, concise.check_token]);
  sizes.publish = bytes(submission);
  const { changeset } = submission;
  const inbox = await mcp(reader, "pending_changesets", { consumer_id: services[reader] });
  assert.equal(inbox.items.length, 1);
  assert.equal((await mcp("monitor", "pending_changesets", { consumer_id: services.monitor })).items.length, 0);
  const assignment = await mcp(reader, "get_changeset", { ...inbox.items[0].review_arguments, action_only: true });
  assert.equal(assignment.changeset_id, changeset.id);
  assert.equal(assignment.approval_can_publish, true);
  assert.equal(assignment.previous_response_id, "none");
  assert.equal(assignment.verification_key_count, 1);
  assert.equal(assignment.proposal_receipt.sha256, submission.receipt.sha256);
  const terms = await mcp(reader, "get_changeset", assignment.next_arguments);
  assert.equal(terms.impact.requirements[0].operation, operation);
  sizes.inbox = bytes(inbox);
  sizes.assignment = bytes(assignment);
  assert(sizes.inbox < 1024 && sizes.assignment < 3072);
  const { next_action: action } = await mcp(reader, "get_changeset", { changeset_id: changeset.id, action_only: true });
  assert.equal(action.kind, "verify_signed_check");
  const proposal = cli(reader, ["release", "show", "--changeset", changeset.id, "--proposed"], 0, "proposal.json");
  assert.equal(proposal.sha256, action.signed_check.proposal.sha256);
  const routes = ["triggers", "assets"];
  const testsFor = (server, pin = "{artifact:fixture}") => routes.flatMap(route => ["--junit-test", `test#reads ${route} status finished [${head}] from ${server} ${pin}`]);
  const tests = testsFor(head);
  const cases = status => routes.flatMap(route => ["--junit-per-commit", `test#reads ${route} status ${status} [{commit}] from {producer} {artifact:fixture}`]);
  const perBuild = [...cases("finished"), "--serving-commit", base,
    ...routes.flatMap(route => ["--junit-per-commit", "test#reads " + route + " status failing [{commit}] from {producer} served by {serving} {artifact:fixture}"])];
  const signing = ["release", "attest", "--file", "proposal.json", "--sha256", proposal.sha256, "--if-response", "none",
    "--from-contract", contract.id, "--commit", head, "--spec", "rest=candidate.yaml", "--consumer", services[reader],
    "--report", "reader.xml", "--private-key", "private.pem"];
  const requireOutput = ["--require-producer-artifact", artifact];
  const sign = [...signing, ...perBuild, "--producer-artifact", artifact];
  // Same reader, two producers, same status. Reject a passing report for
  // the old server independently of the newly required scenario.
  const checkCommon = [...signing, "--producer-artifact", artifact, "--consumer-commit", head, ...cases("failing")];
  save("reader.xml", stale);
  const wrongPair = cli(null, checkCommon, 1);
  assert.match(wrongPair.error, /expected exactly one passing case/);
  assert(wrongPair.error.includes("from " + head));
  save("reader.xml", common);
  cli(null, checkCommon);
  assert.match(cli(null, [...sign, "--consumer-commit", head], 1).error, /reads triggers status finished/);
  save("reader.xml", failed);
  assert.match(cli(null, [...sign, "--consumer-commit", base], 1).error, /JUnit report contains a failed/);
  save("reader.xml", onlyNext);
  const skipped = cli(null, [...sign, "--consumer-commit", head], 1);
  assert.match(skipped.error, /expected exactly one passing case/);
  assert(skipped.error.includes("served by " + base));
  save("reader.xml", passed);
  // One passing reader must not cover two builds under the per-commit policy.
  const overclaim = cli(null, [...sign, "--consumer-commit", head, "--consumer-commit", base], 1);
  assert.match(overclaim.error, /expected exactly one passing case/);
  assert(overclaim.error.includes(base));
  const reused = cli(null, [...sign.map(value => value === artifact ? rebuilt : value), "--consumer-commit", head], 1);
  assert.match(reused.error, /expected exactly one passing case/);
  cli(null, [...sign, "--consumer-commit", head], 0, "proof.json");
  cli(null, ["release", "verify-check", "--file", "proposal.json", "--sha256", proposal.sha256, "--if-response", "none",
    "--report", "reader.xml", "--trusted-key", services[reader] + "=reader.pem", "--attestation", "proof.json",
    "--require-consumer-commit", services[reader] + "=" + head, ...perBuild, ...requireOutput]);
  const ack = ["changeset", "ack", changeset.id, "--consumer", services[reader],
    "--if-response", assignment.previous_response_id, "--response", "ready", "--attestation", "proof.json"];
  assert.equal(cli(producer, ack, 1).status, 403);
  const consent = cli(reader, ack, 0, undefined, "brief");
  sizes.ack = bytes(consent);
  assert.equal(consent.response, "ready");
  assert.equal(consent.consumer_service_id, services[reader]);
  assert.equal(consent.changeset.status, "pending");
  assert(!consent.publication_receipt);
  const decision = await mcp(producer, "get_changeset", { changeset_id: changeset.id, action_only: true });
  assert.equal(decision.next_action.kind, "finalize");
  const token = decision.next_action.finalization_token;
  const finalize = ["changeset", "finalize", changeset.id, "--if-review", token];
  assert.equal(cli(reader, finalize, 1).status, 403);
  const confirmed = cli(producer, finalize, 0, undefined, "brief");
  sizes.finalize = bytes(confirmed);
  assert.equal(confirmed.changeset.status, "published");
  const published = confirmed.published_contracts[0].id;
  const release = await mcp(producer, "release", { contract_id: published, section: "obligations" });
  assert.equal(release.unmet, 0);
  assert.deepEqual(release.items[0].attestations[0].statement.consumer_commits, [head]);
  assert.equal(release.finalization_token, token);
  assert.equal(release.items[0].response_id, consent.acknowledgment_id);
  assert.equal(confirmed.publication_receipt.sha256, release.receipt.sha256);
  assert.equal(submission.receipt.sha256, proposal.sha256);
  assert(sizes.publish < 1024 && sizes.ack < 1024 && sizes.finalize < 1024);
  const gate = ["release", "gate", "--service", service, "--environment", "production",
    "--contract", published, "--sha256", confirmed.publication_receipt.sha256, "--from-contract", contract.id, "--require-producer-confirmation",
    "--require-authenticated", "--require-baseline", "--spec", spec,
    "--trusted-key", services[reader] + "=" + join(temp, "reader.pem"), "--report", join(temp, "reader.xml"), ...tests, ...requireOutput];
  const readerPin = sha => services[reader] + "=" + sha;
  const deploy = (ref, status, readers = [head]) => cli(producer, [...gate, "--head", ref,
    ...readers.flatMap(sha => ["--require-consumer-commit", readerPin(sha)])], status, undefined, "json", project.dir);
  assert.equal(deploy(base, 1).code, "RELEASE_REJECTED");
  for (const readers of [[base], [head, base]]) {
    const rejected = deploy(head, 1, readers);
    assert.equal(rejected.code, "RELEASE_REJECTED");
    assert(rejected.error.includes(base));
  }
  const gateBuilds = ["--head", head, "--require-consumer-commit", readerPin(head), ...perBuild];
  const otherGate = gate.map(value => value === artifact ? rebuilt : value);
  const untested = cli(producer, [...otherGate, ...gateBuilds], 1, undefined, "json", project.dir);
  assert.match(untested.error, /expected exactly one passing case/);
  const missingBuild = cli(producer, [...gate, ...gateBuilds, "--require-consumer-commit", readerPin(base)], 1, undefined, "json", project.dir);
  assert(missingBuild.error.includes(base) && missingBuild.error.includes("expected exactly one passing case"));
  const current = cli(producer, [...gate, ...gateBuilds], 0, undefined, "json", project.dir);
  assert(current.current);
  assert.deepEqual(current.checked_serving_commits, [head, base]);
  const extra = "d".repeat(40);
  const unknown = cli(producer, [...gate, ...gateBuilds, "--serving-commit", extra], 1, undefined, "json", project.dir);
  assert(unknown.error.includes("served by " + extra));
  const strict = "--require-caller-conditions";
  const protectedRelease = cli(producer, [...gate, ...gateBuilds, strict, "--require-breaking-callers"], 0, undefined, "json", project.dir);
  assert(protectedRelease.require_breaking_callers);
  assert.equal(protectedRelease.caller_changes.agreements.conditioned, 1);
  assert(protectedRelease.require_caller_conditions);
  const standingGate = cli(producer, [...gate, ...gateBuilds, strict, ...pin], 0, undefined, "json", project.dir);
  assert.equal(standingGate.agreement_sha256[monitor.id], standing.sha256);
  assert.deepEqual(current.checked_consumer_commits, [readerPin(head)]);
  // Review stable requirements separately from the current inventory. Derive
  // the trust anchor from the independent key, never from a returned receipt.
  const signer = { consumer_id: services[reader], verification_key: publicKey.export({ type: "spki", format: "der" }).subarray(-32).toString("base64") };
  const requirements = ["authenticated", "baseline", "spec", "caller_conditions", "breaking_callers"];
  const policy = {
    version: 1, service_id: service, environment: "production", agreements: [pin[1]],
    require: [...requirements, "producer_confirmation", "git_source"],
    checks: [{ ...signer, junit_per_commit: perBuild.filter(item => item.startsWith("test#")) }],
  };
  const approve = value => {
    const raw = JSON.stringify(value, null, 2);
    const digest = createHash("sha256").update(raw).digest("hex");
    save("policy.json", raw);
    assert.equal(cli(null, ["release", "policy", "policy.json"]).policy_sha256, digest);
    return ["release", "gate", "--policy", join(temp, "policy.json"), "--policy-sha256", digest];
  };
  const deploymentInputs = ["--contract", published, "--sha256", confirmed.publication_receipt.sha256, "--from-contract", contract.id,
    "--head", head, "--spec", spec, "--serving-commit", base, "--require-consumer-commit", readerPin(head),
    "--report", join(temp, "reader.xml"), ...requireOutput];
  const checked = (args, status = 0) => cli(producer, args, status, undefined, "json", project.dir);
  const protectedGate = [...approve(policy), ...deploymentInputs];
  const plan = ["release", "plan", "policy.json", "--policy-sha256", protectedGate[5],
    "--commit", head, "--serving-commit", base, "--require-consumer-commit", readerPin(head), ...requireOutput];
  const work = cli(null, [...plan, "--limit", "1"]);
  assert.equal(work.status, "planned");
  assert.equal(work.next_offset, 1);
  assert.equal(work.cases[0].consumer_id, services[reader]);
  const reportMatch = cli(null, [...plan, "--report", "reader.xml"]);
  assert.equal(reportMatch.status, "reports_match");
  assert.equal(reportMatch.matched_cases, work.required_cases);
  const gaps = cli(null, [...plan, "--report", "reader.xml", "--require-consumer-commit", readerPin(base), "--limit", "1"], 1);
  assert.equal(gaps.matched_cases, work.required_cases);
  assert.equal(gaps.missing_cases, work.required_cases);
  assert.equal(gaps.cases[0].status, "missing");
  assert(gaps.cases[0].name.includes(base));
  assert.equal(gaps.next_offset, 1);
  assert(bytes(gaps) < 1500);
  const gateResult = checked(protectedGate);
  assert.equal(gateResult.policy_sha256, protectedGate[5]);
  assert.equal(gateResult.agreement_sha256[monitor.id], standing.sha256);
  assert(gateResult.current && gateResult.require_breaking_callers && gateResult.require_caller_conditions);
  for (const flag of ["--policy", "--policy-sha256", "--spec", "--head", "--serving-commit", "--require-consumer-commit", "--report", "--require-producer-artifact", "--from-contract"]) {
    const incomplete = protectedGate.slice();
    incomplete.splice(incomplete.indexOf(flag), 2);
    assert(checked(incomplete, 1).error, flag);
  }
  assert.match(checked([...protectedGate, "--environment", "staging"], 1).error, /conflicts/);
  assert.match(checked(protectedGate.map(v => v === artifact ? rebuilt : v), 1).error, /expected exactly one passing case/);
  save("policy.json", JSON.stringify({ ...policy, checks: [] }));
  assert.equal(checked(protectedGate, 1).code, "POLICY_CHANGED");
  const stricter = approve({ ...policy, require: [...policy.require, "build_review"] });
  assert.match(checked([...stricter, ...deploymentInputs, "--require-build-review=false"], 1).error, /implementation review/);

  const statusPins = { contract_id: published, from_contract_ids: [contract.id], expected_sha256: confirmed.publication_receipt.sha256,
    section: "current", require_agreements: policy.agreements };
  const currentTerms = await mcp(producer, "release", statusPins);
  assert(currentTerms.current && currentTerms.checked_agreements === 1);
  sizes.pinned_status = bytes(currentTerms);
  assert(sizes.pinned_status < 1500);
  const coverage = (target, commits, pins = {}) => mcp(producer, "release", {
    section: "readers", contract_id: target, from_contract_ids: [contract.id],
    consumer_id: services[reader], consumer_commits: commits, ...pins,
  });
  const match = await coverage(published, [head], { producer_artifacts: [artifact] });
  const mismatch = await coverage(published, [head], { producer_artifacts: [rebuilt] });
  assert.equal(match.status, "all_recorded");
  assert.equal(match.producer_artifacts.matching_checks, 1);
  assert.equal(mismatch.status, "artifact_mismatch");
  assert.equal(mismatch.producer_artifacts.example_missing, rebuilt);
  assert.equal(mismatch.producer_artifacts.example_unexpected, artifact);
  sizes.rebuild = bytes(mismatch);
  assert(sizes.rebuild < 1024);
  const mixed = await coverage(published, [head, base], {
    expected_sha256: release.receipt.sha256, expected_status: "none",
  });
  assert.equal(mixed.status, "missing_commits");
  assert.deepEqual(mixed.builds.map(b => [b.commit, b.signed_checks]), [[head, 1], [base, 0]]);
  assert.equal(mixed.builds[1].example_missing_key, release.items[0].attestations[0].statement.verification_key);
  assert.equal((await coverage(published, [head])).status, "all_recorded");
  assert.equal((await coverage(published, [head], { consumer_id: services.monitor })).status, "no_obligation");
  sizes.readers = bytes(mixed);
  assert(sizes.readers < 1024);
  // Simulate a subsequent publication with one unrelated addition. A
  // deployer still on the original parent skips the signed middle step.
  const later = next.raw.replace("\npaths:\n", "\npaths:\n  /additional:\n    get:\n      responses:\n        '200': {description: ok}\n");
  assert.notEqual(later, next.raw);
  const final = (await request(producer, publish, { interfaces: [input(later)] }, 201)).contracts[0].id;
  const compareFrom = from => mcp(producer, "release", {
    section: "transition", contract_id: final, from_contract_ids: [from],
  });
  const lastStep = await compareFrom(published);
  assert(lastStep.matches_publication_baselines);
  assert.equal(lastStep.blocking_consumers, 0);
  const direct = await compareFrom(contract.id);
  assert(!direct.matches_publication_baselines);
  assert.equal(direct.breaking_changes, 0);
  assert.equal(direct.signed_conditions, 1);
  assert.equal(direct.interfaces[0].reviewed_from_contract_id, published);
  assert.deepEqual(direct.consumers.map(c => c.consumer), [reader]);
  assert.equal(direct.safe_to_ship, undefined);
  sizes.transition = bytes(direct);
  // The intermediate approval covers different bytes. Exercise the
  // direct rollout without changing the active contract or reusing it.
  const rollout = ["release", "rollout", "--contract", final];
  const from = ["--from-contract", contract.id];
  const peek = cli(producer, [...rollout, "preview", ...from]);
  assert.equal(peek.scope_sha256, direct.scope_sha256);
  const start = [...rollout, "propose", ...from, "--sha256", direct.receipt.sha256,
    "--scope-sha256", direct.scope_sha256, "--if-review", "none"];
  assert.equal(cli(reader, start, 1).status, 403);
  const opened = cli(producer, start);
  const inspect = () => mcp(reader, "release", { section: "rollout", contract_id: final, from_contract_ids: [contract.id] });
  const pending = await inspect();
  assert.equal(pending.outstanding, 1);
  assert.equal((await coverage(final, [head])).status, "pending");
  assert.equal((await coverage(published, [head])).status, "publication_held");
  assert.equal(pending.items[0].signed_conditions, 1);
  const rolloutProposal = cli(reader, [...rollout, "show", "--proposal"], 0, "rollout.json");
  assert.equal(rolloutProposal.sha256, pending.proposal.sha256);
  const respond = [...rollout, "respond", "approved", "--consumer", services[reader],
    "--proposal-sha256", rolloutProposal.sha256, "--if-response", "none", "--attestation"];
  assert.match(cli(reader, [...respond, "proof.json"], 1).error, /attestation/);
  save("later.yaml", later);
  // This synthetic follow-up has no Git revision, so pin its exact case names.
  save("later.xml", exercise(next.values, "finished", true, head, { ...next, rev: "synthetic" }));
  const laterTests = testsFor("synthetic", artifact);
  const statement = ["--file", "rollout.json", "--sha256", rolloutProposal.sha256, "--if-response", "none",
    ...from, "--report", "later.xml", ...laterTests];
  const attested = cli(null, ["release", "attest", ...statement, "--private-key", "private.pem", "--spec", "rest=later.yaml",
    "--consumer", services[reader], "--consumer-commit", head], 0, "rollout-check.json");
  assert.equal(attested.statement.rollout_id, rolloutProposal.id);
  const trusted = ["--trusted-key", services[reader] + "=reader.pem", "--require-consumer-commit", readerPin(head)];
  cli(null, ["release", "verify-check", ...statement, ...trusted, "--attestation", "rollout-check.json"]);
  assert.equal(cli(producer, [...respond, "rollout-check.json"], 1).status, 403);
  const closed = cli(reader, [...respond, "rollout-check.json"]);
  const ready = await inspect();
  assert.equal(ready.outstanding, 0);
  assert.equal(ready.review_sha256, closed.review_sha256);
  sizes.rollout = bytes(ready);
  const directBuilds = await coverage(final, [base, head], { expected_status: closed.review_sha256 });
  assert.equal(directBuilds.status, "missing_commits");
  assert.deepEqual(directBuilds.builds, mixed.builds.toReversed());
  assert.equal(directBuilds.rollout_event_id, ready.items[0].previous_response_id);
  sizes.rollout_readers = bytes(directBuilds);
  assert(sizes.rollout_readers < 1200);
  const ship = ["release", "gate", "--service", service, "--environment", "production", "--contract", final,
    "--sha256", direct.receipt.sha256, ...from, ...trusted, "--report", "later.xml", ...laterTests, "--spec", "later.yaml"];
  assert.equal(cli(producer, ship, 1).code, "RELEASE_REJECTED");
  assert.equal(cli(producer, [...ship, "--rollout-sha256", opened.review_sha256], 1).code, "ROLLOUT_REJECTED");
  const gateDirect = [...ship, "--rollout-sha256", closed.review_sha256];
  assert.equal(cli(producer, [...gateDirect, "--require-consumer-commit", readerPin(base)], 1).code, "ROLLOUT_REJECTED");
  const frozen = [...gateDirect, "--freeze-callers"];
  assert(cli(producer, frozen).current);
  assert(cli(producer, [...gateDirect, strict, "--require-breaking-callers"]).current);
  const live = cli(producer, [...frozen, strict, ...pin]);
  assert.equal(live.agreement_sha256[monitor.id], standing.sha256);
  const directPolicy = approve({ ...policy, require: [...requirements, "freeze_callers"],
    checks: [{ ...signer, junit_test: laterTests.filter(item => item.startsWith("test#")) }] });
  const protectedDirect = [...directPolicy, "--contract", final, "--sha256", direct.receipt.sha256, ...from,
    "--require-consumer-commit", readerPin(head), "--report", "later.xml", "--spec", "later.yaml", "--rollout-sha256", closed.review_sha256];
  const deployed = cli(producer, protectedDirect);
  assert.equal(deployed.policy_sha256, directPolicy[5]);
  assert(deployed.current && deployed.freeze_callers);
  const rolloutPins = { ...statusPins, section: "rollout", contract_id: final, expected_sha256: direct.receipt.sha256 };
  const rolloutTerms = await mcp(producer, "release", rolloutPins);
  assert.equal(rolloutTerms.checked_agreements, 1);
  assert.equal(rolloutTerms.outstanding, 0);
  sizes.pinned_rollout = bytes(rolloutTerms);
  assert(sizes.pinned_rollout < 1800);
  const monitorTerms = await mcp("monitor", "inspect_service", { service, section: "terms", dependency_id: monitor.id, expected_inspection: standing.sha256});
  assert.equal(monitorTerms.inspection_id, standing.sha256);
  assert.equal(monitorTerms.terms.consumer_id, services.monitor);
  sizes.terms = bytes(monitorTerms);
  assert(sizes.terms < 1400);
  // Losing a rule on an unchanged operation is invisible to a transition-only
  // check. Retaining the monitor's original terms catches both its removal
  // and its replacement even when the new trigger has the same spelling.
  const off = cli("monitor", ["dependency", "condition", monitor.id, "--if-updated-at", monitor.updated_at, "--trigger", "off"]);
  assert(cli(producer, [...frozen, strict]).current);
  assert.equal(cli(producer, [...frozen, strict, ...pin], 1).code, "AGREEMENT_CHANGED");
  assert.equal(cli(producer, protectedDirect, 1).code, "AGREEMENT_CHANGED");
  const { require_agreements: omitted, ...onlyTransition } = rolloutPins;
  assert.equal(omitted.length, 1);
  assert.equal((await mcp(producer, "release", onlyTransition)).outstanding, 0);
  const recheckTerms = async () => {
    const { result } = await request(producer, "mcp", { jsonrpc: "2.0", id: 1, method: "tools/call",
      params: { name: "tessera_release", arguments: rolloutPins } });
    assert(result.isError && result.content[0].text.includes("AGREEMENT_CHANGED"));
    assert(result.content[0].text.includes(monitor.id) && result.content[0].text.includes(service));
  };
  await recheckTerms();
  const again = cli("monitor", ["dependency", "condition", off.id, "--if-updated-at", off.updated_at, "--trigger", "operation_change"]);
  assert.notEqual(again.release_condition.id, monitor.release_condition.id);
  await recheckTerms();
  assert.equal(cli(producer, [...gateDirect, ...pin], 1).code, "AGREEMENT_CHANGED");
  // Monitor already consumes another operation. It now declares a link
  // on the changed route, without requesting another approval.
  cli("monitor", ["dependency", "declare", "--producer", service, "--consumer", services.monitor,
    "--interface", contract.interface_id, "--operation", operation]);
  const changed = cli(producer, gateDirect);
  assert(changed.current);
  assert.equal(changed.caller_changes.new_links, 1);
  assert.equal(changed.caller_changes.example.operation, operation);
  assert.equal(changed.caller_changes.example.consumer_id, services.monitor);
  const callers = await mcp(producer, "release", {
    section: "callers", contract_id: final, from_contract_ids: [contract.id], expected_sha256: direct.receipt.sha256,
  });
  assert.equal(callers.review_sha256, closed.review_sha256);
  assert.equal(callers.proposal.id, rolloutProposal.id);
  assert.deepEqual(callers.items, [changed.caller_changes.example]);
  sizes.callers = bytes(callers);
  assert(sizes.callers < 1400);
  assert.equal(cli(producer, frozen, 1).code, "CALLER_EVIDENCE_CHANGED");
  assert.equal(cli(producer, [...gateDirect, strict], 1).code, "CALLER_CONDITIONS_MISSING");
  const agreements = await mcp(producer, "release", {
    section: "agreements", contract_id: final, from_contract_ids: [contract.id], expected_sha256: direct.receipt.sha256,
  });
  assert.equal(agreements.total, 2);
  assert.equal(agreements.items[0].consumer_id, services.monitor);
  assert(agreements.items[0].declaration_id && !agreements.items[0].condition_id);
  assert.equal(agreements.items[1].consumer_id, services[reader]);
  assert(agreements.items[1].condition_id);
  assert.deepEqual(agreements.caller_changes.agreements, { declared: 2, conditioned: 1 });
  sizes.agreements = bytes(agreements);
  assert(sizes.agreements < 2100);
  // The inventory includes the control operation that the rollout excludes.
  const inspectInventory = args => mcp(producer, "inspect_service", args);
  const inventory = await inspectInventory({ service, section: "agreements", limit: 1 });
  assert.equal(inventory.total, 3);
  assert.equal(inventory.service_coverage.operations_with_callers, 2);
  assert.equal(inventory.service_coverage.declared_links, 3);
  assert.equal(inventory.service_coverage.conditioned_links, 2);
  assert.equal(inventory.items[0].operation, operation);
  assert.equal(inventory.items[0].operation_callers, 2);
  assert.equal(inventory.items[0].consumer_id, services.monitor);
  const protectedPage = await inspectInventory(inventory.next_arguments);
  assert.equal(protectedPage.items[0].condition_id, agreements.items[1].condition_id);
  const controlPage = await inspectInventory(protectedPage.next_arguments);
  assert.equal(controlPage.items[0].operation, control);
  assert(controlPage.items[0].condition_id);
  assert(!controlPage.next_arguments);
  sizes.inventory = bytes(inventory);
  assert(sizes.inventory < 1800);
  cli(reader, [...rollout, "respond", "blocked", "--consumer", services[reader], "--proposal-sha256", rolloutProposal.sha256,
    "--if-response", ready.items[0].previous_response_id]);
  assert.equal(cli(producer, gateDirect, 1).code, "ROLLOUT_REJECTED");
  const withdrawn = await coverage(final, [head]);
  assert.equal(withdrawn.status, "blocked");
  assert.equal(withdrawn.builds[0].signed_checks, 0);
  assert.equal((await compareFrom(published)).receipt.sha256, direct.receipt.sha256);
  console.log(JSON.stringify({ base, head, operation, reader_requests: observations.length, planned_cases: work.required_cases, missing_reader_cases: gaps.missing_cases, policy_changed: "rejected", stale_producer: "rejected", different_output: "rejected", relabeled_report: "rejected", missing_serving_build: "rejected", missing_status: "rejected", historical_gate: "pass",
    compatible_reviews: after.blocking_consumers, old_reader: "rejected", updated_reader: "ready", producer_confirmed: true,
    mixed_deployment: "rejected", missing_build_cases: "rejected", verified_before_next_publication: true, late_caller_freeze: "rejected",
    skipped_step_reviews: direct.blocking_consumers, direct_rollout: "verified", removed_agreement: "rejected",
    replaced_agreement: "rejected", retracted_rollout: "rejected", response_bytes: sizes }));
}

try {
  const project = publicProject(binary, temp, "apache/airflow", head);
  if (readersOnly) await replay(project);
  else await run(() => replay(project));
} finally {
  rmSync(temp, { recursive: true, force: true });
}
