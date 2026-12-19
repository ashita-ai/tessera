#!/usr/bin/env bash
# Run the public walkthrough from a disposable prefix with no server or credentials.
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
prefix="$work/"'user prefix $5'
make install PREFIX="$prefix"
export PATH="$prefix/bin:$PATH"
test "$(command -v tessera)" = "$prefix/bin/tessera"
shop=$(TMPDIR="$work" sh docs/getting-started/bookshop.sh)
cd "$shop"

rc=0
tessera review -f brief > "$work/report.json" || rc=$?
test "$rc" = 1
jq -e '.gate == "fail" and .status == "breaking" and .coverage.breaking_changes == 1 and
       any(.findings[]; .operation == "GET /books/{id}" and .rule == "RESPONSE_FIELD_REMOVED" and
           .field_path == "title" and any(.evidence[]; .call == "services/storefront/client.ts:2" and
               .possible_read.location == "services/storefront/client.ts:4" and .field_usage == "unverified"))' \
    "$work/report.json" > /dev/null

rc=0
tessera preflight services/storefront/client.ts:4 --expected-base "$(git rev-parse HEAD)" > "$work/preflight.json" || rc=$?
test "$rc" = 1

rc=0
tessera preflight services/storefront/client.ts:4 services/catalog/main.py:4 services/catalog/main.py:8 \
    --expected-base "$(git rev-parse HEAD)" > "$work/batch.json" || rc=$?
test "$rc" = 1

rc=0
tessera repair --snapshot > "$work/before.json" || rc=$?
test "$rc" = 1

tessera mcp --local . <<'EOF' > "$work/responses"
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_impact","arguments":{"file":"services/storefront/client.ts","line":2}}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tessera_watch","arguments":{"service":"catalog","operation":"GET /books/{id}","control_operation":"GET /authors","mode":"breaking"}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tessera_review","arguments":{}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tessera_impact","arguments":{"file":"services/storefront/client.ts","line":4}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"file":"services/storefront/client.ts","line":4}}}
{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"locations":[{"file":"services/storefront/client.ts","line":4},{"file":"services/catalog/main.py","line":4},{"file":"services/catalog/main.py","line":8}]}}}
{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"tessera_repair","arguments":{}}}
{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"tessera_context","arguments":{"route_coverage":"matched","caller_check":"present"}}}
{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"tessera_context","arguments":{"route_coverage":"matched","caller_check":"missing"}}}
EOF
jq -se --slurpfile before "$work/before.json" --slurpfile batch "$work/batch.json" --slurpfile preflight "$work/preflight.json" --slurpfile brief "$work/report.json" '
    map(.result.structuredContent) as $r |
    $r[7].http_routes.matched == 2 and $r[7].total_matches == 1 and
    $r[7].results[0].operation == "GET /books/{id}" and
    $r[7].results[0].call == "services/storefront/client.ts:2" and
    $r[7].results[0].static_callers == 1 and
    $r[8].total_matches == 1 and $r[8].results[0].operation == "GET /authors" and
    $r[8].results[0].static_callers == 0 and
    ($r[6] | del(.recheck_arguments)) == ($before[0] | del(.snapshot)) and
    $r[6].review_id == $brief[0].review_id and
    $r[6].tasks[0].rollout == "consumer_first" and
    $r[6].tasks[0].possible_read == $r[3].results[0].call_sites[0].possible_read and
    $r[0].results[0].registrations[0].location == "services/catalog/main.py:4" and
    $r[1].target.signal == "breaking_contract" and $r[1].control.status == "unchanged" and
    $r[2] == $brief[0] and
    $r[3].results[0].operation == "GET /books/{id}" and
    $r[3].results[0].call_sites[0].possible_read == {
        "method":"toUpperCase","field":"title","body":"services/storefront/client.ts:3","location":"services/storefront/client.ts:4"
    } and
    $r[5] == $batch[0] and $r[5].gate == "fail" and $r[5].mode == "batch" and
    ($r[5].locations | map(.status)) == ["breaking","breaking","located"] and
    $r[5].matched_review.matched_total == 1 and
    $r[5].locations[0].finding_ids == [$r[4].matched_review.findings[0].id] and
    $r[5].locations[1].finding_ids == $r[5].locations[0].finding_ids and
    $r[5].locations[2].matched_total == 0 and
    $r[5].locations[2].impact.results[0].operation == "GET /authors" and
    $r[4] == $preflight[0] and
    $r[4].mode == "impact" and $r[4].status == "breaking" and $r[4].gate == "fail" and
    $r[4].impact.results[0].registrations[0].location == "services/catalog/main.py:4" and
    $r[4].impact.results[0].call_sites[0].possible_read.field == "title" and
    $r[4].matched_review.findings[0].rule == "RESPONSE_FIELD_REMOVED" and
    $r[4].watch_targets[0].operation == "GET /books/{id}"' "$work/responses" > /dev/null

git restore services/catalog
tessera repair --since "$work/before.json" | jq -e '.gate == "pass" and .delta.resolved == 1 and
    .delta.introduced == 0 and .delta.remaining == 0 and .delta.unverified == 0' > /dev/null
tessera review -f brief | jq -e '.gate == "pass" and .status == "no_findings"' > /dev/null
echo "Bookshop passed the install, trace, review, watch and restore checks."
