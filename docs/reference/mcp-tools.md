# MCP Tools Reference

Tessera exposes **17 read-only MCP tools** split cleanly across two modes:

- **8 Local Tools** (stdio via `tessera mcp --local`, `--git-root`, or `--workspace`) — trace code, inspect Git diffs, plan edits, and check operation watches offline.
- **9 Shared Registry Tools** (HTTP `POST /mcp` or stdio `tessera mcp --db ...`) — query persisted topology, preview consumer impact, dry-run contract checks, and inspect pending ChangeSets and release receipts.

Every MCP tool is strictly read-only (`readOnlyHint: true`). Tools cannot approve ChangeSets, publish contracts, send Slack messages, or edit files.

---

## Local Mode Tools (8)

Start locally with `tessera mcp --local /path/to/project` or `tessera mcp --git-root`. Multi-input workspaces (`--workspace` or repeated `--local`) expose `tessera_preflight`, `tessera_context`, `tessera_impact`, and `tessera_plan`. Single Git checkouts enable all 8 tools.

### `tessera_preflight`

One-call entry point combining impact tracing, matching diff findings, and watch targets.

| Argument | Description |
|---|---|
| `file`, `line` | Project-relative path and optional 1-based line number to trace and match against tracked edits. |
| `locations` | Array of up to 8 `{"file": "...", "line": N}` objects to trace a caller, handler, and control in one scan (mutually exclusive with top-level `file`/`line`). |
| `commit` | Full `head_commit` SHA from `recent_history` or `tessera_history` to replay a historical pair. |
| `expected_base` | Full Git SHA assertion to detect a stale checkout or wrong worktree before checking. |
| `freeze` | Boolean. Run stricter compatibility freeze rules (blocks missing routes, Go JSON advisories, and incomplete checks). |
| `limit` | Max results per section (`1`–`10`, default `5`). |

Omit `file` and `locations` to review tracked working-tree edits, or surface recent breaking commits on a clean checkout.

### `tessera_impact`

Trace a specific file (and optional line) to its route registration, handler range, OpenAPI/gRPC/GraphQL declaration, and possible callers.

| Argument | Description |
|---|---|
| `file` | Required. Project-relative path. |
| `line` | Optional 1-based line number. Omit to see all direct matches in the file. |
| `limit`, `offset` | Pagination (`limit` `1`–`20`, default `5`). |

Result statuses: `located`, `conflict` (duplicate OpenAPI declarations), `incomplete` (invalid contract or missing owner), or `unresolved`.

### `tessera_context`

Multi-mode repository search, HTTP coverage audit, SQL lineage lookup, and request-log comparison.

| Mode | Key Arguments | What It Returns |
|---|---|---|
| **General search** | `query`, `limit`, `offset` | Matching services, operations, files, handlers, SDK methods, and Java message codecs. Omit `query` for a repo overview. |
| **HTTP route coverage** | `route_coverage` (`all`\|`matched`\|`outside`\|`unverified`\|`unmatched`), `caller_check` (`present`\|`missing`) | Local HTTP registrations vs. OpenAPI documents, `route_issue` diagnostics, distinct local caller counts, and `preflight_arguments`. |
| **Database column lookup** | `relation`, optional `column` | Static SQL queries and JPA mappings referencing that table/column (`column`, `ambiguous_join`, `wildcard`, `positional`). |
| **Request log comparison** | `traffic` (1–100 grouped `{service, route, status, count}` rows), optional `previous_traffic`, `compare_base`, `traffic_id`, `response_check` | Maps grouped HTTP log counts against local registrations, OpenAPI status selectors, error write sites, and OTLP Collector exporters. |

### `tessera_plan`

Investigate blast radius, readers, candidate tests, and server conditions *before* editing an operation or message field.

| Argument | Description |
|---|---|
| `change` | Required. One of `change_operation`, `remove_operation`, `remove_response_field`, `rename_response_field`, `require_request_field`, `change_message_field`. |
| `service`, `operation` | Target producer service and exact operation key (e.g. `GET /books/{id}`, `TOPIC orders`). |
| `query` | Free-text search to discover candidate operations when you don't know the exact key yet. |
| `field` | Literal top-level JSON or Protobuf field name for field-level changes. |
| `history` | Boolean. Include up to 3 recent first-parent commits touching cited lines. |
| `limit`, `offset`, `expected_plan` | Paged retrieval pinned by `plan_id`. |

### `tessera_review`

Full paged JSON review brief comparing tracked edits (or a selected history commit) against the baseline.

| Argument | Description |
|---|---|
| `commit` | Full `head_commit` SHA returned by `tessera_preflight` or `tessera_history`. |
| `expected_base` | Full Git SHA assertion for the baseline. |
| `freeze` | Boolean. Apply compatibility freeze gate. |
| `finding_id` | Focus on one finding's `id` to page through all of its callers and evidence. |
| `expected_review` | Pin `review_id` across pages (restarts cleanly if working files changed). |
| `limit`, `offset` | Pagination (`limit` `1`–`20`, default `5`). |

Key fields to read together: `gate` (`pass`\|`fail`), `status` (`no_findings`\|`needs_review`\|`incomplete`\|`breaking`), `coverage`, `breaking_rules` (when >5 breaks), and `unknowns`.

### `tessera_repair`

Prioritize fixes, recommend rollout order (`consumer_first`, `provider_first`, `staged`), find candidate tests, and measure what remains after editing.

| Argument | Description |
|---|---|
| `commit`, `expected_base`, `freeze` | Comparison scope (same as `tessera_review`). |
| `tests` | Boolean. Search tracked Go, Python, JS/TS, and Java test files (plus Python Pydantic base decoders for enum additions) for candidate tests. |
| `finding_id`, `expected_review` | Focus on a single finding to expand up to 3 candidate test locations. |
| `recheck_arguments` / `previous_repair_id` | Compare current findings against an earlier repair snapshot in the same session to see resolved vs. remaining tasks. |
| `limit` | Max tasks returned (default `3`). |

### `tessera_history`

Scan up to 100 recent first-parent commits (within a 30-second budget) for contract breaks, Go JSON changes, and missing HTTP registrations.

| Argument | Description |
|---|---|
| `limit`, `offset` | Pagination over ranked commits. |
| `cursor` / `unchecked_routes.next_arguments` | Continue inspecting skipped route-check pairs or auditing filtered pairs (`route_search.audit_arguments`). |

Check `history.route_search` (`checked_pairs`, `candidate_pairs`, `screened_out_pairs`, `unscreened_pairs`, `limited`) and `unchecked_routes.preflight_arguments`.

### `tessera_watch`

Check a single producer operation against an optional unaffected control operation, returning source locations, a `tessera-watches.json` draft, and a notification preview (never sends alerts).

| Argument | Description |
|---|---|
| `service`, `operation` | Required. Exact producer name and operation key (or copy `watch_targets[i]` from `tessera_preflight`). |
| `control_operation` | Optional neighbor operation on the same producer expected to stay unchanged. |
| `mode` | `breaking`, `any` (default), or `source`. |
| `destination` | Logical alert destination name (e.g. `book-team`; defaults to `preview`). |
| `spec_path`, `commit`, `expected_base`, `expected_head` | Optional disambiguation and revision pins. |

---

## Shared Registry Tools (9)

Exposed on `POST /mcp` (requires a `read`-scoped API key when `AUTH_DISABLED=false`) or via `tessera mcp --db <DATABASE_URL>`.

| Tool | Purpose | Key Arguments |
|---|---|---|
| `tessera_service_map` | Browse persisted service topology and edges | `section` (`services`\|`edges`), `kind`, `environment`, `service`, `map_id` / `expected_map`, `limit`, `offset` |
| `tessera_inspect_service` | Inspect one service's interfaces, dependencies, conditions, and standing terms | `service`, `section` (`summary`\|`agreements`\|`interfaces`\|`operations`\|`dependencies`\|`conditions`\|`fields`\|`terms`), `interface_id`, `consumer_id`, `dependency_id`, `operation_filter`, `expected_inspection` |
| `tessera_preview_operation` | Model who would need to review a breaking or compatible edit to one active operation | `service`, `operation`, `interface_id`, `response_field`, `section` (`response_fields`\|`conditions`\|`evidence`), `expected_contract_id`, `expected_preview` |
| `tessera_blast_radius` | Compute direct and transitive downstream callers via BFS | `service`, optional `operation`, `max_depth` (default `5`) |
| `tessera_check_contract` | Dry-run a complete candidate OpenAPI, gRPC, or GraphQL spec against active baselines and consumers | `service`, `interface_name`, `protocol`, `raw_spec`, `expected_contract_id`, `require_baseline`, `review_commit`, `summary_only`, `include_evidence`, `require_breaking_callers`, `require_breaking_traces`, `max_breaking_trace_age`, `compact` (default `true`) |
| `tessera_drift_report` | Compare active contracts against live OTLP spans (`shadow_operation`, `zombie_operation`, `undeclared_consumer`, `stale_dependency`, `slo_breach`) | Optional `service` |
| `tessera_pending_changesets` | List open proposals, optionally filtered to a producer or consumer | `service`, `include_consumer`, `consumer_id`, `summary_only`, `limit`, `offset` |
| `tessera_get_changeset` | Inspect a pending or closed ChangeSet, conflicts, migration steps, and next action | `changeset_id`, `action_only` (returns one next action + `attention`: `mechanical`\|`owner_judgment`\|`none`), `consumer_id`, `compact` (default `true`) |
| `tessera_release` | Inspect recorded publication receipts, live holds, direct rollouts, missing callers/traces, and reader build checks | `contract_id` or `changeset_id` or `receipt_id`, `phase` (`published`\|`proposed`), `section` (`obligations`\|`interfaces`\|`coverage_gaps`\|`current`\|`callers`\|`agreements`\|`transition`\|`rollout`\|`readers`\|`missing_callers`\|`missing_traces`), `from_contract_ids`, `initial_interfaces`, `expected_sha256`, `require_agreements`, `consumer_id`, `consumer_commits`, `producer_artifacts`, `max_breaking_trace_age` |

### Pagination & Consistency Pins

Shared tools support snapshot pins so paged reads never silently mix before/after states:

- `tessera_service_map` -> `map_id` / `expected_map` (restarts on `MAP_CHANGED`)
- `tessera_inspect_service` -> `inspection_id` / `expected_inspection` (restarts on `INSPECTION_CHANGED`)
- `tessera_preview_operation` -> `preview_id` / `expected_preview` (restarts on `PREVIEW_CHANGED`)
- `tessera_release` -> `expected_sha256` and `expected_status`

Always pass returned `next_arguments` verbatim to fetch the next page.
