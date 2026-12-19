// Reproduce a silent partial export and the decisions that stop it.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { createHash, generateKeyPairSync } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { demoBinary, usage } from "./lib/demo.mjs";
import { localProject } from "./lib/public-project.mjs";
import { releaseFixture } from "./lib/release-fixture.mjs";

const mode = process.argv[2] ?? "--check";
usage(`node scripts/last-page.mjs [option]
  --http      Run eight exports without Tessera. Requires Node 22 and Git.
  --brief     Show the export counts and release decisions.
  --json      Print the recorded exchanges and deployment trials.
  --evidence  Keep the offline verification files and print their directory.
  --check     Compare a replay with docs/last-page.html (default).
  --write     Replace the recorded results in docs/last-page.html.
Run make build first for all options except --http. See docs/getting-started/missing-orders.md.`,
  process.argv.length <= 3 && ["--http", "--brief", "--json", "--check", "--write", "--evidence"].includes(mode));
const binary = demoBinary(mode !== "--http", process.env.TESSERA_BIN || undefined);
const temp = mkdtempSync(join(tmpdir(), "tessera-orders-"));
const { run, env, save, team, services, request, cli, mcp, connection } = releaseFixture(binary, temp);
const fixture = file => readFileSync(join("testdata/last-page", file), "utf8").replaceAll("\r\n", "\n");
const sha256 = data => createHash("sha256").update(data).digest("hex");
const patterns = ["original", "candidate", "mixed", "rollback"];
const raw = fixture("orders.json");

// Make two tiny histories. Only the implementation changes in Orders.
// Use the actual commits as test inputs instead of inventing version IDs.
function revisions(name, file, oldLine, newLine) {
  const cwd = join(temp, name);
  mkdirSync(cwd);
  const git = (...args) => execFileSync("git", ["-c", "user.name=Example", "-c", "user.email=test@example.invalid",
    "-c", "core.autocrlf=false", ...args], { cwd, env: { ...env, GIT_CONFIG_NOSYSTEM: "1" }, encoding: "utf8" });
  git("init", "--quiet");
  if (name === "orders") writeFileSync(join(cwd, "orders.json"), raw);
  const current = fixture(file);
  assert.equal(current.split(newLine).length, 2);
  function commit(label, code) {
    writeFileSync(join(cwd, file), code);
    git("add", ".");
    git("commit", "--quiet", "-m", label);
    assert.equal(git("show", "HEAD:" + file), code);
    return { rev: git("rev-parse", "HEAD").trim(), code };
  }
  const original = commit("Original", current.replace(newLine, oldLine));
  const candidate = commit("Candidate", current);
  return { original, candidate };
}

function testExport(api, reader, label) {
  const cwd = join(temp, label);
  mkdirSync(cwd);
  writeFileSync(join(cwd, "original.mjs"), api.original.code);
  writeFileSync(join(cwd, "candidate.mjs"), api.candidate.code);
  writeFileSync(join(cwd, "export.mjs"), reader.code);
  writeFileSync(join(cwd, "verify.mjs"), fixture("verify.mjs"));
  const test = spawnSync(process.execPath, ["--test", "--test-reporter=junit", "verify.mjs"], {
    cwd, encoding: "utf8", timeout: 20000,
    env: { ...env, SERVING: api.original.rev, PRODUCER: api.candidate.rev, READER: reader.rev },
  });
  if (test.error) throw test.error;
  assert.equal(test.status, label === "old" ? 1 : 0, test.stderr);
  if (label === "old") assert.match(test.stdout, /Export lost or duplicated orders/);
  const samples = {};
  for (const pattern of patterns) {
    const sample = JSON.parse(readFileSync(join(cwd, pattern + ".json"), "utf8"));
    const length = label === "fixed" || pattern === "original" ? 5 : pattern === "mixed" ? 4 : 2;
    assert.deepEqual(sample.ids, [101, 102, 103, 104, 105].slice(0, length));
    assert.equal(sample.count, 5);
    assert.equal(sample.pages.length, Math.ceil(length / 2));
    const firstNew = pattern === "candidate" || pattern === "rollback";
    const switches = pattern === "mixed" || pattern === "rollback";
    for (const [i, page] of sample.pages.entries()) {
      const useNew = switches && i > 0 ? !firstNew : firstNew;
      assert.equal(page.build, useNew ? "candidate" : "original");
      assert.equal(page.status, 200);
      assert.equal(page.path, i === 0 ? "/orders" : "/orders?after=" + (i * 2));
      assert.deepEqual(page.body.ids, sample.ids.slice(i * 2, i * 2 + 2));
      if (i < 2) assert.equal(page.body[useNew ? "cursor" : "next"], String(2 * (i + 1)));
    }
    samples[pattern] = sample;
  }
  // Node 24's JUnit reporter emits absolute file paths inside testcase attributes.
  // Strip the temporary workspace prefix so archived reports stay deterministic and private.
  let junit = test.stdout;
  for (const prefix of new Set([cwd, realpathSync(cwd)])) {
    junit = junit.replaceAll(prefix + "/", "").replaceAll(prefix + "\\", "");
  }
  save(label + ".xml", junit);
  return samples;
}


// Use identical report bytes and inventory for the three checks in a row.
// Each control changes a single input. The final row changes the registry.
function trialInputs(name, pins, module, dir) {
  const artifact = "api=sha256:" + sha256(name === "rebuild" ? module + "\n" : module);
  const args = ["--serving-commit", pins.serving, "--require-producer-artifact", artifact,
    "--require-consumer-commit", pins.consumer + "=" + pins.reader, "--report",
    join(dir, name === "edited" ? "edited.xml" : "fixed.xml")];
  if (name === "worker") args.push("--require-consumer-commit", pins.consumer + "=" + pins.retired_reader);
  return args;
}

function editReport(dir) {
  const file = join(dir, "edited.xml");
  writeFileSync(file, readFileSync(join(dir, "fixed.xml"), "utf8") + "\n", { flag: "wx", mode: 0o600 });
  return file;
}


// The test runner has already exited. Create temporary credentials now.
async function rehearse(api, readers) {
  const orders = "orders", billing = "billing";
  await team(orders);
  await team(billing);
  const service = services.orders, consumer = services.billing;
  const old = api.original.rev, head = api.candidate.rev;
  const dir = join(temp, orders);
  const brief = (role, args, status = 0) => cli(role, args, status, undefined, "brief", role === orders ? dir : temp);
  const { publicKey, privateKey } = generateKeyPairSync("ed25519");
  save("public.pem", publicKey.export({ type: "spki", format: "pem" }));
  save("private.pem", privateKey.export({ type: "pkcs8", format: "pem" }));

  const spec = { raw_spec: raw, protocol: "openapi", interface_name: "orders" };
  const publish = "services/" + service + "/publish";
  const [baseline] = (await request(orders, publish, { interfaces: [spec], commit_sha: old }, 201)).contracts;
  const dependency = cli(billing, ["dependency", "declare", "--producer", service, "--consumer", consumer,
    "--interface", baseline.interface_id, "--operation", "GET /orders"]);
  const condition = cli(billing, ["dependency", "condition", dependency.id, "--if-updated-at", dependency.updated_at,
    "--trigger", "signed_operation_change", "--verification-key", "public.pem"]);
  const pin = dependency.id + "=" + cli(billing, ["dependency", "inspect", dependency.id]).sha256;

  let local;
  await localProject(binary, dir, head).local(async ({ first, call }) => {
    const preflight = first.review;
    assert.equal(preflight.gate, "pass");
    assert.equal(preflight.coverage.contracts_compared, 0);
    const plan = async operation => (await call("plan", { service: orders, operation, change: "change_operation" })).target;
    const list = await plan("GET /orders");
    const count = await plan("GET /orders/count");
    assert.deepEqual(list.conditions.map(row => row.consumer), [billing]);
    assert.equal(count.registered_conditions, 0);
    assert.equal(list.preview_arguments.expected_contract_id, baseline.id);
    local = { gate: preflight.gate, compared: preflight.coverage.contracts_compared,
      consumer: list.conditions[0].consumer, trigger: list.conditions[0].trigger, countConditions: count.registered_conditions };
  }, connection(orders));
  // A normal submission of identical contract bytes has nothing to compare.
  const plain = await request(orders, publish, { interfaces: [spec], commit_sha: head });
  assert.equal(plain.action, "no_change");
  const checked = await mcp(orders, "check_contract", {
    service, ...spec, review_commit: head, expected_contract_id: baseline.id, require_baseline: true, summary_only: true,
  });
  assert.equal(checked.reviewed_commit, head);
  assert.equal(checked.breaking_changes, 0);
  assert.equal(checked.signed_conditions, 1);
  assert(checked.requires_proposal && !checked.safe_to_ship);
  const submit = ["publish", "--service", service, "--interface", "orders", "--spec", "orders.json", "--head", head,
    "--review-build", "--check-token", checked.check_token];
  const { changeset } = brief(orders, submit);
  const id = changeset.id;
  const action = async () => (await mcp(orders, "get_changeset", { changeset_id: id, action_only: true })).next_action;
  const inbox = await mcp(billing, "pending_changesets", { consumer_id: consumer });
  const assigned = await mcp(billing, "get_changeset", { ...inbox.items[0].review_arguments, action_only: true });
  assert.equal(assigned.changeset_id, id);
  assert.equal(assigned.previous_response_id, "none");
  assert.equal(assigned.next_action.kind, "verify_signed_check");
  const proposal = cli(billing, ["release", "show", "--proposed", "--changeset", id], 0, "draft.json");
  assert.equal(proposal.document.commit_sha, head);

  // Trust the locally generated public key. In deployment the protected job
  // receives the policy digest and build inventory from independent records.
  const tests = ["steady", "switch"].map(pattern =>
    "test#export " + pattern + " reader {commit} build {producer} first {serving} {artifact:api}");
  const policy = JSON.stringify({
    version: 1, service_id: service, environment: "production", agreements: [pin],
    require: ["authenticated", "baseline", "build_review", "producer_confirmation", "git_source", "caller_conditions"],
    checks: [{ consumer_id: consumer, junit_per_commit: tests,
      verification_key: publicKey.export({ type: "spki", format: "der" }).subarray(-32).toString("base64") }],
  }, null, 2);
  save("policy.json", policy);
  const approved = sha256(policy);
  assert.equal(cli(null, ["release", "policy", "policy.json"]).policy_sha256, approved);
  const artifact = "api=sha256:" + sha256(api.candidate.code);
  const fixed = readers.candidate.rev;
  const inventory = ["--serving-commit", old, "--require-consumer-commit", consumer + "=" + fixed,
    "--require-producer-artifact", artifact];
  const plan = ["release", "plan", "policy.json", "--policy-sha256", approved, "--commit", head, ...inventory];
  const testsRequired = cli(null, plan).required_cases;
  assert.equal(testsRequired, 4);
  assert.equal(cli(null, [...plan, "--report", "fixed.xml"]).matched_cases, testsRequired);

  // Billing can change its decision. Each signature binds the response it replaces.
  const sign = (previous, rev = fixed, status = 0) => cli(null, [
    "release", "attest", "--file", "draft.json",
    "--sha256", proposal.sha256, "--from-contract", baseline.id, "--spec", "orders=orders/orders.json",
    "--commit", head, "--serving-commit", old, "--producer-artifact", artifact, "--consumer", consumer,
    "--consumer-commit", rev, "--private-key", "private.pem", "--if-response", previous,
    "--report", rev === fixed ? "fixed.xml" : "old.xml", ...tests.flatMap(test => ["--junit-per-commit", test])],
  status, status ? undefined : "proof.json");
  assert.match(sign("none", readers.original.rev, 1).error, /JUnit report contains a failed/);
  const reply = (previous, response, ...args) => ["changeset", "ack", id, "--consumer", consumer, "--if-response", previous,
    "--response", response, ...args];
  const block = (previous, reason) => brief(billing, reply(previous, "blocked", "--notes", reason)).acknowledgment_id;
  const blocked = block(assigned.previous_response_id, "The candidate exported only two of five orders.");
  assert.equal((await action()).kind, "resolve_block");
  const ready = previous => reply(previous, "ready", "--attestation", "proof.json");
  sign(blocked);
  const denied = cli(orders, ready(blocked), 1);
  assert.equal(denied.status, 403);
  const consent = brief(billing, ready(blocked));
  assert.equal(consent.changeset.status, "pending");
  const token = (await action()).finalization_token;
  assert(token);
  const finalize = value => ["changeset", "finalize", id, "--if-review", value];
  const withdrawn = block(consent.acknowledgment_id, "An old export worker is still serving.");
  const hold = cli(orders, finalize(token), 1);
  assert.equal(hold.status, 409);
  assert.equal((await action()).kind, "resolve_block");
  const mixed = [...plan, "--require-consumer-commit", consumer + "=" + readers.original.rev, "--report", "fixed.xml"];
  const missing = cli(null, mixed, 1).missing_cases;
  assert.equal(missing, 4);

  // After the last old worker drains, renew readiness for the current review.
  // The earlier signature covered a different response. Retrying that
  // signature against the new block must not clear it.
  const replay = cli(billing, ready(withdrawn), 1);
  assert.match(replay.error, /attestation must match .*--if-response/);
  sign(withdrawn);
  const renewed = brief(billing, ready(withdrawn));
  const current = (await action()).finalization_token;
  assert(current && current !== token);
  const stale = cli(orders, finalize(token), 1);
  assert.equal(stale.status, 409);
  const published = brief(orders, finalize(current));
  assert.equal(published.changeset.status, "published");

  const contract = published.published_contracts[0].id;
  const digest = published.publication_receipt.sha256;
  const release = await mcp(orders, "release", { contract_id: contract, section: "obligations" });
  assert.equal(release.unmet, 0);
  assert.equal(release.receipt.sha256, digest);
  assert.equal(release.finalization_token, current);
  assert.equal(release.items[0].response_id, renewed.acknowledgment_id);
  assert.deepEqual(release.items[0].attestations[0].statement.consumer_commits, [fixed]);
  const pins = {
    contract, receipt_sha256: digest, from_contract: baseline.id, policy_sha256: approved,
    producer: head, serving: old, artifact, consumer, reader: fixed, retired_reader: readers.original.rev,
  };
  save("pins.json", JSON.stringify(pins, null, 2));
  cli(orders, ["release", "show", "--contract", contract], 0, "receipt.json");
  editReport(temp);
  const deploy = (name, status = 1) => cli(orders, ["release", "gate",
    "--policy", join(temp, "policy.json"), "--policy-sha256", approved, "--contract", contract,
    "--sha256", digest, "--from-contract", baseline.id, "--head", head, "--spec", "orders.json",
    ...trialInputs(name, pins, api.candidate.code, temp)], status, undefined, "json", dir);
  const verified = deploy("tested", 0);
  assert(verified.current && verified.require_build_review);
  assert.equal(verified.policy_sha256, approved);
  const trials = { tested: { gate: "current" } };
  const edited = deploy("edited");
  assert.equal(edited.code, "RELEASE_REJECTED");
  assert.match(edited.error, /missing trusted consumer check/);
  trials.edited = { gate: edited.code };
  for (const name of ["worker", "rebuild"]) {
    assert.match(deploy(name).error, /expected exactly one passing case/);
    trials[name] = { gate: "missing test" };
  }
  // Remove the signed rule only in this disposable registry. Nothing about
  // the candidate, approved policy, receipt or JUnit bytes has changed.
  cli(billing, ["dependency", "condition", dependency.id, "--if-updated-at", condition.updated_at,
    "--if-condition", condition.release_condition.id, "--trigger", "off"]);
  const changed = deploy("terms");
  assert.equal(changed.current, false);
  assert.equal(changed.holds[0].code, "scope_removed");
  assert.equal(changed.receipt.sha256, digest);
  trials.terms = { gate: changed.holds[0].code };
  return {
    trials, local, ordinary: plain.action, breaks: checked.breaking_changes, reviews: checked.signed_conditions,
    firstAction: assigned.next_action.kind, cases: testsRequired, producerAsConsumer: denied.status,
    ready: consent.changeset.status, withdrawn: hold.status, missing, previousSignature: "rejected", superseded: stale.status,
    finalized: published.changeset.status, rebuild: "rejected", current: verified.current, artifact,
  };
}

// Copy only the public exercise inputs. The signing key, complete runner directories,
// registry database and failed report must never be included in the archive.
function checkArchive(trials) {
  const dir = mkdtempSync(join(tmpdir(), "tessera-evidence-"));
  let keep = false;
  try {
    for (const file of ["pins.json", "policy.json", "receipt.json", "fixed.xml", "public.pem",
      "orders/orders.json", "orders/orders.mjs"]) {
      const data = readFileSync(join(temp, file));
      assert(!data.includes(temp) && !data.includes("PRIVATE KEY"));
      writeFileSync(join(dir, file.split("/").at(-1)), data, { mode: 0o600, flag: "wx" });
    }
    const read = file => readFileSync(join(dir, file));
    const offline = (args, status = 0) => cli(null, ["release", ...args], status, undefined, "json", dir);
    const pins = JSON.parse(read("pins.json"));
    const policy = JSON.parse(read("policy.json"));
    const module = read("orders.mjs").toString();
    assert.equal("api=sha256:" + sha256(module), pins.artifact);
    const plan = ["plan", "policy.json", "--policy-sha256", pins.policy_sha256, "--commit", pins.producer];
    const verify = ["verify", "--file", "receipt.json", "--contract", pins.contract, "--sha256", pins.receipt_sha256,
      "--from-contract", pins.from_contract, "--spec", "orders.json", "--trusted-key", pins.consumer + "=public.pem",
      "--require-authenticated", "--require-baseline", "--require-build-review", "--require-producer-confirmation",
      "--commit", pins.producer, ...policy.checks[0].junit_per_commit.flatMap(test => ["--junit-per-commit", test])];
    const edited = editReport(dir);
    for (const [name, row] of Object.entries(trials)) {
      const input = trialInputs(name, pins, module, dir);
      const missing = name === "worker" || name === "rebuild";
      const report = offline([...plan, ...input], missing ? 1 : 0);
      assert.equal(report.status, missing ? "incomplete" : "reports_match");
      assert.equal(report.missing_cases, missing ? 4 : 0);
      assert.equal(report.required_cases, name === "worker" ? 8 : 4);
      row.matched = report.matched_cases;
      row.required = report.required_cases;
      const expected = name === "tested" || name === "terms";
      const historical = offline([...verify, ...input], expected ? 0 : 1);
      assert.equal(historical.current, undefined);
      if (expected) {
        assert(historical.verified && historical.require_build_review);
      } else if (name === "edited") {
        assert.equal(historical.error, "missing trusted consumer check for " + JSON.stringify(pins.consumer));
      } else {
        assert.match(historical.error, /expected exactly one passing case/);
      }
      row.verified = historical.verified === true;
    }
    rmSync(edited);
    keep = mode === "--evidence";
    return dir;
  } finally {
    if (!keep) rmSync(dir, { recursive: true, force: true });
  }
}

async function main() {
  const api = revisions("orders", "orders.mjs", "page.next =", "page.cursor =");
  const readers = revisions("billing", "export.mjs", "const token = page.next;", "const token = page.cursor ?? page.next;");
  const samples = { old: testExport(api, readers.original, "old"), fixed: testExport(api, readers.candidate, "fixed") };
  if (mode === "--http") {
    console.log(JSON.stringify(samples, null, 2));
    return;
  }
  const review = await run(() => rehearse(api, readers));
  const archive = checkArchive(review.trials);
  if (mode === "--evidence") {
    console.log(archive);
    return;
  }
  if (mode === "--brief") {
    const counts = row => patterns.map(k => row[k].ids.length + "/" + row[k].count).join("      ");
    console.log([
      "Exports       Old      New      Old→New  New→Old",
      "Original      " + counts(samples.old),
      "Fixed         " + counts(samples.fixed),
      "",
      "Local review  " + review.local.gate + " · " + review.local.compared + " contracts compared",
      "Shared check  " + review.local.consumer + " · " + review.firstAction,
      "Billing       Old reader failed · " + review.cases + " fixed cases passed · release " + review.ready,
      "Withdrawal    " + review.missing + " old cases missing · confirmation HTTP " + review.withdrawn,
      "Renewal       Old signature " + review.previousSignature + " · old token HTTP " + review.superseded,
      "Registry      " + review.finalized + " with fresh consumer and producer decisions",
      "Gate          Changed artifact " + review.rebuild + " · tested output verified",
      "Terms removed Receipt still verifies · live gate " + review.trials.terms.gate,
    ].join("\n"));
    return;
  }
  const capture = { samples, review };
  if (mode === "--json") {
    console.log(JSON.stringify(capture, null, 2));
    return;
  }
  const page = "docs/last-page.html";
  const html = readFileSync(page, "utf8");
  const marker = /(<script type="application\/json" id="capture">)(.*?)(<\/script>)/gs;
  const found = [...html.matchAll(marker)];
  assert.equal(found.length, 1, "Expected one capture in " + page);
  if (mode === "--write") {
    const data = JSON.stringify(capture).replaceAll("<", "\\u003c");
    writeFileSync(page, html.replace(marker, (_, start, body, end) => start + data + end));
  } else {
    assert.deepEqual(JSON.parse(found[0][2]), capture, "Reproduce the example and inspect the difference before updating the capture.");
  }
  console.log("Verified eight exports, four required tests, withdrawal, stale confirmation and five deployment trials.");
}

try {
  await main();
} finally {
  rmSync(temp, { recursive: true, force: true });
}
