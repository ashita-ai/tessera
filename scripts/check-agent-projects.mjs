// Replay public revisions via local stdio. Never check out, build or run sample code.
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { publicProject } from "./lib/public-project.mjs";

const binary = resolve(process.env.TESSERA_BIN || "bin/tessera");
const capture = process.argv.includes("--jsonl");
const plans = process.argv.includes("--plans");
const work = mkdtempSync(join(tmpdir(), "tessera-agent-replays-"));
let calls = 0;
let bytes = 0;

async function replay(repo, head, check) {
  const project = publicProject(binary, work, repo, head, (tool, raw) => {
    if (capture) console.log(JSON.stringify({ tool, raw }));
    calls++;
    bytes += Buffer.byteLength(raw);
  });
  await project.local(check);
}

try {
  if (process.argv.includes("--sql")) {
    await replay("GoogleCloudPlatform/bank-of-anthos", "dd38d6c30705b8a2a3cab1f6338b9624e3ca2aaf", async ({ call, line, impact, head }) => {
      const ddl = await impact("src/ledger/ledger-db/initdb/0_init_tables.sql:21");
      assert.equal(ddl.status, "needs_review");
      const args = ddl.sql_definitions.results[0].context_arguments;
      assert.deepEqual(args, { relation: "transactions", column: "amount" });
      const page = await call("context", args);
      assert.equal(page.commit, head);
      assert.equal(page.total_matches, 9);
      const { results } = await call("context", page.next_arguments);
      const all = page.results.concat(results);
      const native = all.filter(x => x.kind === "select");
      assert.equal(native.length, 4);
      assert.equal(all.filter(x => x.kind === "mapping").length, 4);
      for (const row of native) assert.match(line(row.file + ":" + row.line), /SUM\(AMOUNT\) FROM TRANSACTIONS/);
      const control = await call("context", { ...args, column: "transaction_id", limit: 20 });
      assert(!control.results.some(x => x.kind === "select"));
      assert(control.results.some(x => x.kind === "mapping"));
    });
    await replay("abhinavxd/libredesk", "554b77bd6125e83a8262c7ad49a5ab506b0b7b3a", async ({ call, line, head }) => {
      const prompt = await call("preflight", { file: "schema.sql", line: 975 });
      const args = prompt.impact.sql_definitions.results[0].context_arguments;
      assert.deepEqual(args, { relation: "activity_logs", column: "actor_id" });
      const page = await call("context", args);
      assert.equal(page.commit, head);
      assert.deepEqual(page.results.slice(0, 2).map(x => [x.kind, x.line]), [["select", 9], ["insert", 20]]);
      for (const row of page.results.slice(0, 2)) {
        assert.equal(row.file, "internal/activity_log/queries.sql");
        assert.match(line(row.file + ":" + row.line), /actor_id/);
      }
      const control = await call("context", { ...args, column: "created_at" });
      assert(control.results.some(x => x.kind === "select"));
      assert(!control.results.some(x => x.kind === "insert"));
    });
    await replay("abhinavxd/libredesk", "d42923ddf95afc32e9f190363754e6f59c468433", async ({ first, call, line, base }) => {
      const review = first.review;
      assert.equal(review.gate, "pass");
      assert.equal(review.status, "needs_review");
      const [finding] = review.findings;
      assert.equal(finding.rule, "SQL_NEW_COLUMN_USE");
      assert.equal(finding.path, "schema.sql:829");
      assert.match(line(finding.path), /display_name/);
      const detail = await call("review", { finding_id: finding.id, expected_review: review.review_id, limit: 10 });
      const file = "internal/ai/queries.sql";
      const sites = detail.findings[0].evidence;
      assert.deepEqual(sites.map(x => x.target), [106, 109, 118, 124, 128].map(n => file + ":" + n));
      for (const site of sites) {
        assert.equal(site.symbol, "ai_tools");
        assert.match(line(site.target), /display_name/);
        assert.doesNotMatch(line(site.target, base), /display_name/);
      }
      const hit = await call("preflight", { file, line: 128 });
      assert.equal(hit.matched_review.matched_total, 1);
      assert.equal(hit.matched_review.findings[0].evidence[0].target, file + ":128");
      assert.equal((await call("preflight", { file: "schema.sql", line: 829 })).matched_review.matched_total, 1);
      assert.match(line(file + ":112"), /SELECT id FROM ai_tools/);
      assert.equal((await call("preflight", { file, line: 112 })).matched_review.matched_total, 0);
    });
  }
  if (process.argv.includes("--queues")) {
    await replay("open-telemetry/opentelemetry-demo", "bc82e79f8e7224c4604e9f6bf1df2d81cd471d73", async ({ call, line, impact }) => {
      const field = await impact("pb/demo.proto:210");
      const topic = field.results.find(hit => hit.operation === "TOPIC orders");
      assert.equal(topic.service, "checkout");
      assert.equal(topic.contract_state, "source_only");
      assert.deepEqual(topic.payload_field, { name: "shipping_tracking_id", number: 2, line: 210 });
      assert.equal(field.results.filter(hit => hit.matched_by.includes("contract_type")).length, 2);
      const payload = topic.queue_payload;
      assert.equal(payload.possible_schema.name, "oteldemo.OrderResult");
      assert.match(line(payload.parameter), /result \*pb\.OrderResult/);
      assert.match(line(payload.encode), /message, err := proto\.Marshal\(result\)/);
      assert.match(line(payload.value), /Value:\s+sarama\.ByteEncoder\(message\)/);
      assert.deepEqual((await impact(payload.encode)).results.map(hit => hit.operation), ["TOPIC orders"]);
      assert(!(await impact("pb/demo.proto:217")).results.some(hit => hit.queue_payload));
      const plan = await call("plan", { operation: topic.operation, service: topic.service, change: "change_operation" });
      assert.deepEqual(plan.target.queue_payload, payload);
      assert.deepEqual(plan.target.call_sites.map(c => c.consumer), ["accounting", "fraud-detection", "fraud-detection"]);
      const request = { change: "change_message_field", service: topic.service, operation: topic.operation };
      for (const [field, expected] of [["shipping_tracking_id", 1], ["order_id", 2], ["items", 2], ["shipping_address", 1], ["shipping_cost", 1]]) {
        const { target } = await call("plan", { ...request, field });
        assert.equal(target.consumers_with_possible_read, expected);
        assert.equal(target.local_consumers, 2);
        for (const site of target.call_sites) {
          const decoder = site.possible_decoder;
          const file = site.location.split(":")[0];
          assert.match(line(file + ":" + decoder.decode_line), /OrderResult\.(Parser\.ParseFrom|parseFrom)/);
          const reads = decoder.possible_reads || [];
          if (site.consumer === "fraud-detection" && expected === 1) {
            assert.deepEqual(reads, []);
            continue;
          }
          assert.deepEqual(reads.map(r => r.field), [field]);
          if (site.consumer === "fraud-detection") {
            assert.match(line(file + ":" + reads[0].via_line), /orderMetrics\.record\(orders\)/);
            assert.match(line(reads[0].file + ":" + reads[0].line), /order\.get(OrderId|ItemsList)\(\)/);
          }
        }
      }
      const reader = await impact("src/accounting/Consumer.cs:118");
      assert.deepEqual(reader.results[0].payload_field, topic.payload_field);
      assert.deepEqual(reader.results[0].matched_by, ["payload_read"]);
      assert.equal((await call("plan", { ...request, field: "unknown_field" })).status, "incomplete");
    });
  }
  await replay("ollama/ollama", "2e036e7cdf7baccca93045a2e313b5d8d7730ae9", async ({ first }) => {
    assert.equal(first.review.coverage.contracts, 0);
    assert.equal(first.review.coverage.contracts_compared, 0);
    assert.match(first.next_action, /No API contracts were compared/);
    assert.equal(first.review.coverage.invalid_contracts, 0);
    assert.equal(first.review.coverage.route_check, "compared");
  });
  await replay("apache/airflow-client-python", "2239fa90fba4f5bc484d465e045aadf309981b5d", async ({ first, call, line, impact, base, head }) => {
    assert(first.review.coverage.contracts_compared > 0);
    const watch = first.review.findings[0].watch_arguments;
    assert.equal(watch.operation, "GET /api/v2/assets");
    for (const [control, signal] of [["GET /api/v2/version", "none"], ["GET /api/v2/dags/{dag_id}", "breaking_contract"]]) {
      const evidence = await call("watch", { ...watch, control_operation: control });
      assert.equal(evidence.base_commit, base);
      assert.equal(evidence.head_commit, head);
      assert.equal(evidence.target.signal, "breaking_contract");
      assert.equal(evidence.control.signal, signal);
    }
    const result = await call("context", { query: "DAGApi.get_dag" });
    const hit = result.results[0];
    assert.equal(hit.operation, "GET /api/v2/dags/{dag_id}");
    const method = hit.generated_sdk.methods[0];
    assert.match(line(method.definition), /def get_dag\(/);
    assert.match(line(method.serializer), /param_serialize\(/);
    for (const location of [method.definition, method.serializer]) {
      const trace = await impact(location);
      assert.equal(trace.total_matches, 1);
      assert.deepEqual(trace.results[0].matched_by, ["generated_sdk"]);
      assert.equal(trace.results[0].operation, hit.operation);
      assert.deepEqual(trace.results[0].call_sites, []);
    }
  });
  await replay("apache/airflow", "6e860845b61409a5bf622b648bb5995284732e70", async ({ call, first, line, base }) => {
    const plan = await call("repair", { tests: true, limit: 10, expected_review: first.review.review_id });
    const task = plan.tasks.find(t => t.operation === "GET /api/v2/triggers");
    assert.equal(task.rule, "RESPONSE_ENUM_VALUE_ADDED");
    assert.equal(task.operation, "GET /api/v2/triggers");
    assert.equal(plan.gate, "pass");
    assert(plan.base_decoder_search.screened_files > 0);
    for (const [op, model, field] of [
      ["triggers", "TriggerCollectionResponse", "triggers[].status"],
      ["assets", "AssetCollectionResponse", "assets[].watchers[].status"],
      ["assets/{asset_id}", "AssetResponse", "watchers[].status"],
      ["triggers/{trigger_id}", "TriggerDetailResponse", "status"],
    ]) {
      const row = plan.tasks.find(t => t.operation === "GET /api/v2/" + op);
      assert.equal(row.caller, undefined);
      const [d] = row.base_decoder_candidates;
      assert.equal(d.model, model);
      assert.equal(d.field, field);
      assert.equal(d.enum, "TriggerStatus");
      assert(line(d.file + ":" + d.model_line, base).startsWith("class " + model + "("));
      assert.match(line(d.file + ":" + d.field_line, base), /status: Annotated/);
      assert.match(line(d.file + ":" + d.enum_line, base), /^class TriggerStatus\(str, Enum\)/);
    }
    // A matching type in the public SDK cannot establish private UI use.
    assert.equal(plan.tasks.find(t => t.operation === "GET /ui/assets").caller, undefined);
    const test = task.test_candidates[0];
    assert.equal(test.basis, "pytest_base_url");
    assert.match(line(test.file + ":" + test.line), /test_client\.get\("\/triggers"\)/);
    assert.match(line(test.file + ":" + test.assertion_line), /"finished"/);
    assert.match(line(test.fixture.file + ":" + test.fixture.client_line), /base_url=/);
    assert.match(line(test.fixture.file + ":" + test.fixture.prefix_line), /"public": "\/api\/v2"/);
    assert.equal(test.argv, undefined);
    assert.equal(task.other_test_candidates, 2);
    const trigger = plan.tasks.find(t => t.operation === "GET /api/v2/triggers/{trigger_id}").test_candidates[0];
    assert.equal(trigger.basis, "pytest_template");
    assert.equal(trigger.assertion_line, undefined);
    assert.equal(trigger.asserted_status, 200);
    assert.match(line(trigger.file + ":" + trigger.line), /test_client\.get\(f"\/triggers\/\{trigger.id\}"/);
    if (plans) {
      const focused = await call("repair", { tests: true, finding_id: task.finding_id, expected_review: plan.review_id });
      const selected = focused.tasks[0].test_candidates;
      assert.equal(selected.length, 3);
      assert.equal(selected[0].line, test.line);
      assert.equal(selected[0].cwd, ".");
      assert.match(selected[0].argv.at(-1), /::TestGetTriggers::test_lists_a_finished_watcher_trigger_after_its_watcher_is_gone$/);
      const ui = plan.tasks.find(t => t.operation === "GET /ui/assets").test_candidates[0];
      assert.equal(ui.asserted_status, 200);
      assert.match(line(ui.fixture.file + ":" + ui.fixture.prefix_line), /"ui": "\/ui"/);
      assert.match(line(ui.file + ":" + ui.line), /test_client\.get\("\/assets"\)/);
      const api = plan.tasks.find(t => t.operation === "GET /api/v2/assets").test_candidates[0];
      assert.equal(api.asserted_status, 200);
      assert.equal(api.fixture.prefix_line, test.fixture.prefix_line);
      assert.notEqual(api.file, ui.file);
      assert.match(line(api.file + ":" + api.line), /test_client\.get\("\/assets"\)/);
      const asset = plan.tasks.find(t => t.operation === "GET /api/v2/assets/{asset_id}").test_candidates[0];
      assert.equal(asset.asserted_status, 200);
      assert.equal(asset.basis, "pytest_template");
      assert.match(line(asset.file + ":" + asset.line), /test_client\.get\(f"\/assets\/\{asset.id\}"/);
      const proposed = await call("plan", { change: "remove_operation", operation: task.operation });
      assert.equal(proposed.status, "located");
      assert.equal(proposed.target.contract_state, "matched");
      assert.equal(proposed.target.handler.name, "get_triggers");
      assert.match(line(proposed.target.registration), /@triggers_router.get\(/);
      assert(proposed.target.test_search.screened_files > 128);
      assert.equal(proposed.target.test_candidates.length, 3);
      assert.equal(proposed.target.test_candidates[0].basis, "pytest_base_url");
      for (const site of proposed.target.test_candidates.slice(1)) {
        assert.equal(site.role, "mock_handler");
        assert.match(line(site.file + ":" + site.line), /http\.get\("\/api\/v2\/triggers"/);
      }
      assert(!proposed.unknowns.some(s => s.includes("All returned test sites register mocks")));
    }
    if (process.argv.includes("--traffic")) {
      // Synthetic counts. The detail and logs declarations cover 404. The
      // collection declaration does not. Keep the two listed controls first.
      const rows = status => ["", "/{trigger_id}", "/{trigger_id}/logs"].map((suffix, i) =>
        ({ route: task.operation + suffix, status, count: i + 1 }));
      const summary = await call("context", { previous_traffic: rows(200), traffic: rows(404), limit: 2 });
      assert.equal(summary.previous.responses_checked, 6);
      assert.equal(summary.previous.responses_unlisted, 0);
      assert.equal(summary.current.responses_checked, 6);
      assert.equal(summary.current.responses_unlisted, 1);
      // These synthetic records reach handlers. No local client call
      // sites were bound to the three registrations in this checkout.
      assert.equal(summary.current.without_static_caller, 6);
      const noClient = await call("context", summary.missing_caller_arguments);
      assert.equal(noClient.filtered_groups, 3);
      assert(noClient.results.every(row => row.static_callers === 0));
      assert.equal(noClient.next_arguments.caller_check, "missing");
      assert.equal(noClient.unlisted_arguments.caller_check, "missing");
      const noClientException = await call("context", noClient.unlisted_arguments);
      assert.deepEqual(noClientException.results.map(row => row.operation), [task.operation]);
      assert.deepEqual(summary.previous.response_coverage, { "2xx": { records: 6, checked: 6 } });
      assert.deepEqual(summary.current.response_coverage, { "4xx": { records: 6, checked: 6, unlisted: 1 } });
      assert.equal(summary.unchecked_arguments, undefined);
      assert.deepEqual(summary.results.map(r => r.response_check), ["listed", "listed"]);
      const exceptions = await call("context", summary.unlisted_arguments);
      assert.deepEqual(exceptions.current, summary.current);
      assert.equal(exceptions.filtered_groups, 1);
      assert.equal(exceptions.results[0].operation, task.operation);
      assert.deepEqual(exceptions.results[0].status_matches, { "200": "200", "404": "unlisted" });
      assert.match(line(exceptions.results[0].registration), /@triggers_router.get\(/);
      const mixed = await call("context", {
        previous_traffic: [...rows(200), { status: 503, count: 23 }],
        traffic: [...rows(200), { route: "GET /unrecognized/private", status: 503, count: 41 }],
        limit: 1,
      });
      assert.deepEqual(mixed.current.response_coverage["5xx"], { records: 41, checked: 0 });
      assert.equal(mixed.current.responses_unlisted, 0);
      assert.equal(mixed.unlisted_arguments, undefined);
      const missing = await call("context", mixed.unchecked_arguments);
      assert.equal(missing.filtered_groups, 2);
      assert.equal(missing.next_arguments.response_check, "unchecked");
      const other = await call("context", missing.next_arguments);
      assert.deepEqual(other.previous, mixed.previous);
      assert.deepEqual(other.current, mixed.current);
      assert.deepEqual([missing, other].map(p => p.results[0].match).sort(), ["unmatched", "without_route"]);
      assert.doesNotMatch(JSON.stringify([mixed, missing, other]), /unrecognized\/private/);
      const logs = task.operation + "/{trigger_id}/logs";
      const edit = "PATCH /api/v2/dags/{dag_id}/dagRuns/{dag_run_id}/taskInstances/{task_id}/{map_index}/hitlDetails";
      const samples = (route, ...codes) => codes.map(status => ({ route, status, count: 1 }));
      const sites = await call("context", {
        previous_traffic: [...samples(logs, 400), ...samples(edit, 400, 403)],
        traffic: [...samples(logs, 429), ...samples(edit, 404, 409)],
        query: "/api/v2/",
      });
      const triggerLogs = sites.results.find(r => r.operation === logs);
      const busy = triggerLogs.possible_writes.find(site => site.status === 429);
      const file = triggerLogs.registration.split(":")[0];
      assert.match(line(file + ":" + busy.line), /raise _busy\(\)/);
      assert.match(line(file + ":" + busy.constructed_at), /return HTTPException\(/);
      const action = sites.results.find(r => r.operation === edit);
      assert.equal(action.possible_write_count, 9);
      assert.equal(action.possible_writes.length, 8);
      const last = await call("context", action.next_writes_arguments);
      assert.equal(last.operation, edit);
      assert.equal(last.offset, 8);
      assert.equal(last.next_writes_arguments, undefined);
      assert.equal(last.possible_writes.length, 1);
      assert.equal(last.possible_writes[0].status, 409);
      assert.match(line(action.registration.split(":")[0] + ":" + (last.possible_writes[0].line + 1)), /HTTP_409_CONFLICT/);
    }
    const detail = await call("review", { finding_id: task.finding_id, expected_review: plan.review_id });
    assert.equal(detail.findings[0].operation, "GET /api/v2/triggers");
  });
  await replay("snowflakedb/snowflake-rest-api-specs", "42671a90c8d81760351a956f68e41ad228b1c93c", async ({ call, first, line, impact }) => {
    const plan = await call("repair", { expected_review: first.review.review_id });
    assert.equal(plan.gate, "fail");
    assert.equal(plan.total_findings, 46);
    assert.equal(plan.tasks.length, 1);
    assert.equal(plan.tasks[0].other_blocked_contracts, 45);
    assert.equal(plan.tasks[0].unresolved_reference.kind, "sibling_component");
    const search = await call("context", { query: plan.tasks[0].path });
    const blocked = search.results.find(r => r.source === "unverified_declaration");
    assert.equal(blocked.document_issue.kind, "sibling_component");
    assert.deepEqual(blocked.document_issue.lines, plan.tasks[0].unresolved_reference.lines);
    const again = await call("repair", plan.recheck_arguments);
    const parameter = "specifications/common.yaml:341";
    assert.match(line(parameter), /rootOnly:/);
    const trace = await impact(parameter);
    assert.equal(trace.status, "incomplete");
    assert.equal(trace.total_matches, 1);
    const [list] = trace.results;
    assert.equal(list.operation, "GET /api/v2/databases/{database}/schemas/{schema}/tasks");
    assert.deepEqual(list.matched_by, ["sibling_reference"]);
    assert(!list.watch_arguments);
    const [spec] = list.contracts;
    assert.match(line(spec.path + ":" + spec.reference_lines[0]), /common\.yaml#\/components\/parameters\/rootOnly/);
    assert.equal(again.delta.remaining, 46);
    assert.equal(again.delta.resolved, 0);
  });
  await replay("snowflakedb/snowflake-rest-api-specs", "356c7550dbbd89730bdf6107b7d9dbb2547aecec", async ({ first, call, line }) => {
    assert.equal(first.gate, "pass");
    assert.equal(first.status, "incomplete");
    assert.equal(first.review.coverage.shared_component_gaps, 1);
    assert.equal(first.review.coverage.breaking_changes, 0);
    const [gap] = first.review.findings;
    assert.equal(gap.rule, "SHARED_COMPONENT_CHANGED");
    assert.equal(gap.path, "specifications/common.yaml");
    assert.match(gap.summary, /35 unchanged contracts/);
    assert.match(line("specifications/account.yaml:23"), /common\.yaml#\/components\//);
    const frozen = await call("repair", { freeze: true });
    assert.equal(frozen.gate, "fail");
    assert.equal(frozen.incomplete, true);
    assert.equal(frozen.tasks[0].finding_id, gap.id);
    assert(!frozen.tasks[0].watch_arguments);
  });
  await replay("apache/iceberg", "e9d67625c4d1e24bee9af20b9448b2e7840e69b3", async ({ call, line, impact }) => {
    const response = await call("context", { query: "GET /v1/config" });
    const row = response.results.find(r => r.operation === "GET /v1/config");
    assert.equal(row.source, "unverified_declaration");
    assert.match(line(row.declaration), /^\s*get:/);
    assert(!row.registration);
    if (plans) {
      const proposed = await call("plan", { change: "remove_operation", operation: row.operation });
      assert.equal(proposed.status, "incomplete");
      assert.equal(proposed.target.declaration, row.declaration);
      assert.equal(proposed.target.contract_state, "invalid");
      assert(!proposed.target.watch_arguments && !proposed.target.rollout);
      assert.equal(proposed.target.total_call_sites, undefined);
    }
    const file = "open-api/rest-catalog-open-api.yaml";
    assert.match(line(file + ":4499"), /CommitTableRequest:/);
    const trace = await impact(file + ":4499");
    assert.equal(trace.status, "incomplete");
    assert.equal(trace.total_matches, 2);
    const transaction = trace.results.find(r => r.operation === "POST /v1/{prefix}/transactions/commit");
    assert.deepEqual(transaction.matched_by, ["contract_component"]);
    assert(!transaction.watch_arguments);
    const [first, second] = transaction.contracts[0].reference_lines;
    assert.match(line(file + ":" + first), /schemas\/CommitTransactionRequest/);
    assert.match(line(file + ":" + second), /schemas\/CommitTableRequest/);
  });
  await replay("apache/cassandra", "3445acb757036cbedcb9c96f5db4aac4248a331f", async ({ call, line }) => {
    const result = await call("context", { query: "opcode 7" });
    assert.equal(result.total_matches, 1);
    const row = result.results[0];
    assert.equal(row.message.name, "QUERY");
    assert.equal(row.message.direction, "REQUEST");
    assert.match(line(row.declaration), /QUERY\s*\(7,/);
    assert.match(line(row.message.codec_declaration), /Codec<QueryMessage> codec/);
    assert(!row.registration && !row.call);
    assert.equal((await call("context", { query: "opcode 17" })).total_matches, 0);
  });
  await replay("elastic/elasticsearch", "10ac23a98ad59877374db6c13076e9229511afb4", async ({ call, line, impact }) => {
    for (const [query, handler] of [["GET /_cat/aliases", "doCatRequest"], ["GET /_search", "prepareRequest"]]) {
      const row = (await call("context", { query })).results.find(r => r.operation === query);
      assert.equal(row.handler, handler);
      assert.match(line(row.registration), /new Route/);
      const trace = await impact(row.registration);
      assert(trace.results.some(r => r.operation === query && r.registrations.some(s => s.handler?.name === handler)));
      if (plans) {
        const proposed = await call("plan", { change: "remove_operation", operation: query });
        assert.equal(proposed.target.handler.name, handler);
        assert.equal(proposed.target.registration, row.registration);
        assert.equal(proposed.target.total_call_sites, 0);
        assert.equal(proposed.target.test_candidates.length, query === "GET /_search" ? 3 : 1);
        for (const test of proposed.target.test_candidates) {
          assert.equal(test.role, "request_constructor");
          assert(line(test.file + ":" + test.line).includes('new Request("GET", "' + query.slice(4) + '")'));
        }
      }
    }
    const query = "GET /_sql/translate";
    const row = (await call("context", { query })).results.find(r => r.operation === query);
    const trace = await impact(row.registration);
    const [field] = trace.results.find(r => r.operation === query).registrations[0].route_constants;
    assert.match(line(field), /SQL_TRANSLATE_REST_ENDPOINT\s*=\s*"\/_sql\/translate"/);
    const uses = (await impact(field)).results.filter(r => r.matched_by.includes("route_constant"));
    assert.deepEqual(uses.map(r => r.operation).sort(), [query, "POST /_sql/translate"]);
  });
  console.error("Verified", calls, "MCP replies,", bytes, "bytes of JSON text.");
} finally {
  rmSync(work, { recursive: true, force: true });
}
