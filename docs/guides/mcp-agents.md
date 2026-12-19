# MCP for AI agents

Start with the question “If I change this field, who could break?” An agent can trace the local call before editing, check the actual diff afterwards, and bring a person a review with evidence. [Install Tessera](../getting-started/installation.md) once on the machine that runs your agent.

[Connect a checkout](#connect-a-checkout) for local evidence. [Connect the shared registry](#connect-a-shared-tessera-server) for other teams’ decisions.

## Choose the next question

| What you need to know | First call | What to keep |
| --- | --- | --- |
| Which reader could break? | Local [`tessera_preflight`](#check-a-caller-handler-and-control-together) with `locations` for a file, line and control | Exact operation, relevant read, matching finding and the comparison range |
| Which routes have callers but no OpenAPI match? | Local [`tessera_context`](#find-gaps-in-http-coverage) with `route_coverage` set to `unmatched` and `caller_check` set to `present` | Registration, example caller, reason and `preflight_arguments` |
| What must remain true? | Local [`tessera_plan`](#plan-an-operation-change-before-editing) with the producer and operation | Declared conditions if connected, candidate tests and unresolved callers |
| What changed in Git? | Local [`tessera_review`](#read-a-large-review) | Coverage, first relevant finding and its ID for follow-up |
| What does my team owe? | Shared [`tessera_pending_changesets`](#decide-whether-a-person-needs-to-act) with `consumer_id`, then `tessera_get_changeset` with the returned `review_arguments` and `action_only: true` | Current review, next check and the owner who can resolve it |
| Does a published decision still apply? | Shared [`tessera_release`](#connect-a-shared-tessera-server) with `section: "current"` and the pinned receipt | Holds to investigate before running the protected deployment gate |

Try this prompt in the [bookshop exercise](../getting-started/first-review.md) with the title removed.

> Trace the storefront’s title read and use the authors operation as a control. Show one failing observation, one unaffected operation and one thing the scan cannot establish. Keep the answer under 100 words. Stop before making changes.

For a different kind of failure, [try the orders export](../getting-started/missing-orders.md). After reproducing the failure, an agent could summarize the evidence in five sentences.

> Hold the rollout. The contract review passed with zero comparisons. With the new server, the old Billing reader exported two of five orders. The count endpoint returned five. Billing needs to check both server versions and both switch directions. We still need to confirm which workers are active.

The HTTP results come from the exercise. A source scan alone cannot supply those numbers.

## Start from a shell

An agent with shell access can get the same preflight JSON as a local MCP session. In the [bookshop checkout](../getting-started/first-review.md), try these checks.

```sh
tessera preflight
tessera preflight -f text services/storefront/client.ts:4
tessera preflight services/storefront/client.ts:4 --expected-base "$(git rev-parse HEAD)"
tessera preflight --head HEAD --freeze
```

The last command needs a commit with a parent. Use `--local DIR` to select another project. Paths are relative to its root. Use `--limit` to show 1–10 results. Stage new files before review. A failed gate prints the report to stdout and exits nonzero. A passing gate can still accompany a source warning or an unresolved location.

JSON is the default. The text view uses the same comparison, result limits and exit status. For a located working-tree query, `impact.query_tracked` indicates whether Git tracks the queried file in the index. If false, the current contents can supply a local trace while being absent from review. Other files in the trace can have different tracking status.

For a line query, inspect `impact`, `matched_review.matched_total` and `matched_review.other_findings`. A location can have zero matches while another change fails the repository gate. Rerun without a location to find it. To page through evidence in a shell, use `tessera review -f brief --finding ID` with the same comparison options.

### Check a caller, handler and control together

In the [bookshop](../getting-started/first-review.md), check the storefront’s `title` read, the catalog handler and a second operation you expect to stay unchanged.

```sh
tessera preflight -f text services/storefront/client.ts:4 services/catalog/main.py:4 services/catalog/main.py:8
```

For MCP, pass the following arguments to `tessera_preflight`. Use `locations` on its own, without a top-level `file` or `line`.

```json
{
  "locations": [
    {"file": "services/storefront/client.ts", "line": 4},
    {"file": "services/catalog/main.py", "line": 4},
    {"file": "services/catalog/main.py", "line": 8}
  ]
}
```

In `mode: batch`, read `locations` in request order. The first two rows have status `breaking` and share a finding ID. Look it up once in `matched_review.findings`. The authors row is `located` with zero matches. Pass the matching `watch_targets` entry directly to `tessera_watch`. Look for `control_operation` and verify that `control.status` is `unchanged`. If a row is `unresolved`, investigate the missing evidence before using it as a control. The repository gate still fails.

A request can trace up to eight distinct locations in one source scan. Omit a row’s line to trace the file. The comparison and source trace read working files separately, so rerun after concurrent edits. A commit selection pins both. In a source-only workspace there is no review or gate. With server enrichment enabled, `server_status` summarizes the shared lookup. Each operation lists its own matching consumers.

Each watch target carries the reviewed `expected_base` and either a selected history `commit` or an `expected_head` assertion. A batch can suggest a control from another location you supplied. It uses the first tracked location that resolves to a different operation on the same service, has a unique base match, and passes a check of the whole operation. A read of a different field on the affected endpoint is insufficient. Verify the suggestion against the actual watch. Uncommitted files can change between calls even with the same baseline. The control stays out of the exported watch rule.

The limit applies per location to operations and finding IDs. Counts include matches beyond the display limit. Each row has its own `impact` and `matched_total`. The shared review counts each matching finding once, with `other_findings` for the rest of the comparison. To see more operations, call `tessera_impact` with the location and its `impact.next_offset` on the same tree.

## Follow the checkout where the agent starts

For a user-wide entry, first check that your client starts a separate stdio process inside each project's directory. Generate the entry with the installed binary.

```sh
tessera mcp --git-root --print-config
```

The generated command keeps `["mcp", "--git-root"]` as its arguments. Tessera resolves the enclosing Git worktree once when the client launches it. Starting in a subdirectory still covers the whole checkout. Starting outside Git fails without scanning the launch directory. Restart the connection when switching projects. Changing directories in a tool's shell leaves the existing connection on its original checkout.

To verify a connection, run `git rev-parse HEAD` in the intended checkout and pass the result as `expected_base` to `tessera_preflight`. A mismatch means the agent should stop and reconnect. Two worktrees can share a commit, so also check a known local edit when available.

For clients with a fixed launch directory, Docker mounts, pinned comparisons or multiple inputs, configure explicit paths per project instead. A fixed path in user-wide settings sends every project to the same checkout.

## Connect a checkout

In the checkout the agent should read, run the following command with the installed binary.

```sh
tessera mcp --local . --print-config
```

The command prints JSON with absolute paths and exits. Review the paths before sharing the output. The example below uses placeholders for your installation and project.

```json
{
  "mcpServers": {
    "tessera": {
      "command": "/absolute/path/to/tessera",
      "args": ["mcp", "--local", "/absolute/path/to/project"]
    }
  }
}
```

If the client accepts `mcpServers`, merge just the `tessera` entry into its settings. Keep existing servers. Otherwise enter `command` and each `args` item separately in its stdio settings. Restart the client connection and look for `tessera_preflight`. The client runs the process and sends JSON-RPC over standard input. Running the command without `--print-config` in a terminal waits for those messages.

This configuration reads one directory selected at startup. It works offline without importing a map, opening a database or starting the application. Git is required for comparisons. A directory without a local commit offers preflight, context, planning and impact. Restart the client after creating the first commit to enable Git tools. For a fixed comparison, add `"--base", "origin/main", "--head", "HEAD"` to the arguments. Tessera resolves explicit revisions at startup. Without `--head`, context and review reread local files on each call. Without either flag, the baseline follows local `HEAD`.

To catch a stale connection, pass the full SHA you expect as `expected_base` to `tessera_preflight`, `tessera_review` or `tessera_watch`. A mismatch stops the check before a freeze can pin the wrong base. The assertion leaves revision selection to the configured comparison or `commit`. For a history row use its `base_commit`. The base assertion alone cannot verify the target. For a watch, pass `expected_head` to check a full commit SHA or `working_tree` to require a working comparison. Recheck after working files change.

Try this prompt on a clean repository.

> Find one operation where you can show both sides of the call. Cite the caller and registration. Look for a recent contract change, inspect the highest priority finding and propose one test that could disprove the risk. Tell me what you couldn't verify.

To pin the configuration to a pair of commits, add `--head HEAD` and optionally `--base <revision>` when printing it. Explicit revisions are saved as full Git object IDs and remain fixed across client restarts. Omit both flags for day-to-day work so each review follows the checkout.

## Trace across projects

Repeat `--local` to connect client and server checkouts, SDK directories or individual contracts. To try the bundled example from the Tessera checkout, start the following command through an MCP client.

```sh
tessera mcp --local testdata/storefront --local testdata/specs/catalog.yaml
```

Add `--print-config` to the command to generate a client entry with both inputs. The `args` array will look like this.

```json
["mcp", "--local", "/path/to/storefront", "--local", "/path/to/specs/catalog.yaml"]
```

1. Ask `tessera_context` for `{"query":"GET /books"}`. Expect `storefront/client.ts:2` and `catalog/catalog.yaml`. The workspace puts each directory under its basename and a standalone file under its filename stem.
2. Pass `{"file":"storefront/client.ts","line":2}` to `tessera_impact`. Expect one potential caller and `spec_only`. The inputs have no server implementation.
3. Trace back from the contract with `{"file":"catalog/catalog.yaml","line":7}`. Both directions should identify the same operation. The service names and file paths are evidence from the selected files. Check ownership and deployment separately.

A single API file also uses workspace paths. Each query scans current files. Use distinct directory names and file stems, and select a directory when a contract needs sibling files. [Workspace limits and browser instructions](../getting-started/quickstart.md#map-separate-projects-and-api-files) also apply here.

For recurring multi-repo layouts or colliding directory names, save a [`tessera-workspace.yaml`](../getting-started/configuration.md#tessera-workspaceyaml-multi-repo-workspace) file with relative paths and optional `name:` mount aliases, then pass `--workspace`:

```sh
tessera mcp --workspace ./tessera-workspace.yaml --print-config
```

Workspace sessions offer `tessera_preflight` (impact and overview without `commit` or `freeze`), `tessera_context`, `tessera_impact` and `tessera_plan`. For history, watches or a change review, start a separate session with the producer checkout as the only input. Its review covers that checkout. Retain the cross-project trace when choosing which external callers to test.

## Enrich with a Tessera server (optional, read-only)

To see cross-repo consumers that live outside your local checkout, add `--server` (and optional `--environment`) to `tessera mcp --local` or `tessera mcp --workspace`:

```sh
tessera mcp --local . --server https://tessera.internal --environment production --print-config
```

`--print-config` writes `--server` and `--environment` into the JSON arguments and omits `--api-key` so secrets stay out of client config files. Set `TESSERA_API_KEY` in the MCP client environment when the server requires authentication. Lookups are strictly read-only (`GET`), fail-open if the server is unreachable, and label every consumer by provenance (`local_static`, `server_declared`, `server_observed`, `server_static`).

Tessera requests service and dependency lists by producer and filters locally. It keeps the search text and proposed change on the client. Check the environment and `interface_id` before attributing a server declaration to a local API. Two interfaces can expose the same operation. The compact server views return only matched contract keys for observations. Unresolved traces stay at service scope. With an older server, the client can also recognize an exact operation already known locally.

For a local `tessera_plan` with `--server`, check the target in this order.

1. Read `server_consumers` for links to the operation. A `review_trigger` identifies a consumer condition on a particular active declaration.
2. Read `registered_conditions` and `conditions` separately. This counts rules, which can include a consumer that only calls another operation on the same interface. Its rule can still require review. A missing count means the scope could not be confirmed. Follow `next_offset` with `expected_plan` for more rows in both lists.
3. Pass `preview_arguments` to `tessera_preview_operation` on the **same server**. This sends the operation and pins the active contract ID. Compare the returned environment and interface with the checkout. The match only establishes a shared key. The local source may differ. When the key is ambiguous or unavailable, pass `inspect_arguments` to `tessera_inspect_service` and resolve the interface first.
4. Check the complete candidate for the publication decision. A break can require approvals even with zero registered rules. A multi-operation edit can activate more conditions.

Search and operation filters apply before the 200-row per-producer limit. Check `unknowns` and `server_status.gaps` for missing evidence, including responses over 2 MiB. A static or observed wildcard means the operation is unknown. A declared wildcard covers the declared scope.

Pinning Git revisions with `--head` keeps the source comparison fixed. The client refreshes shared dependencies on each request. One location preflight reuses each response across impact and review, with a 16 MiB aggregate limit. Independent responses can reflect different server times. If a review ID changes, restart from the first page. A failed refresh marks server coverage as failed or partial and leaves the local compatibility gate unchanged.

## Run MCP in Docker

To run the local MCP server inside a container instead of installing a host binary, pass `--docker <image>` with `--print-config`:

```sh
tessera mcp --local . --print-config --docker tessera:local
```

This emits a `docker run --rm -i` client entry that mounts your checkout read-only at `/workspace`:

```json
{
  "mcpServers": {
    "tessera": {
      "command": "docker",
      "args": [
        "run", "--rm", "-i",
        "-v", "/absolute/path/to/project:/workspace:ro",
        "tessera:local",
        "mcp", "--local", "/workspace"
      ]
    }
  }
}
```

- Multiple `--local` inputs and `--workspace ./tessera-workspace.yaml` inputs are mounted individually read-only under `/workspace/<index>/<name>` so sibling repositories and directory aliases keep their expected virtual names. Standalone API files whose `name:` alias differs from the filename stem are rejected; omit `name:`, rename the file, or run native `tessera mcp --workspace`.
- `--base`, `--head`, `--server`, and `--environment` are forwarded into the container `mcp` arguments while `--api-key` is never written to the JSON config.
- On macOS and Windows Docker Desktop, containers reach a Tessera server running on the host via `http://host.docker.internal:<port>` rather than `127.0.0.1` or `localhost` (`--print-config --docker` prints a reminder on stderr when `--server` points to loopback).
- If the remote `--server` requires an API key, add `"-e", "TESSERA_API_KEY"` before the image name in `args` and configure `TESSERA_API_KEY` in your MCP client environment.

## Measure local usage

To see which answers need work, enable recording for a native stdio client. Generate its entry with the extra flag, install the entry in your client and start a new session. Printing the entry alone records nothing.

```sh
tessera mcp --git-root --record-usage --print-config
tessera usage --days 7 --recent 10
tessera usage --format json
tessera usage --days 7 --format html > usage.html
```

Open `usage.html` offline. Group calls by tool, client, scope or UTC day
and expand a row to see outcomes, gate decisions, timings and explicit
ratings. The report counts incomplete and unresolved results as gaps.
A failed gate may be a useful catch. Calls without ratings tell you
nothing about perceived usefulness. The aggregate export omits call IDs
and cannot be combined with `--recent`. Keep the snapshot private and
outside the checkout. Clearing the database leaves exported files intact.

Check `unresolved`, `no_matches` and `incomplete` alongside the gate. A passing gate can accompany a failed lookup. `returned` means the call completed without a more specific label. `rpc_error` and `tool_error` count separately. Client labels come from initialization and can be missing or inaccurate. A later page means the request had a positive `offset`. Time covers handling the request, excluding recording and transport. Bytes measure UTF-8 text returned in content blocks, excluding the duplicate structured result and protocol overhead.

Judge an answer against the source and a control. Use the ID under `--recent` or in `result._meta["tessera/call_id"]`. JSON-RPC errors have no result, so look up their IDs with `--recent`. Each call has at most one current rating. Choose `useful`, `incorrect`, `missed` or `unclear`. Repeat to replace a rating, or use `clear` to remove it.

```sh
tessera usage rate CALL_ID missed
tessera usage --days 30
```

Recording defaults off. Only enabled stdio processes contribute. HTTP MCP, other clients without the flag, shell commands and earlier sessions are outside the sample. No rating is inferred from success or frequency. The report describes activity on this device and provides no proof of authorization.

The per-user `tessera-usage/calls.sqlite` file lives under the OS configuration directory (`~/Library/Application Support` on macOS, `$XDG_CONFIG_HOME` or `~/.config` on Linux, `%AppData%` on Windows). It holds random call IDs, UTC days, fixed client, scope, tool, outcome and gate labels, a later-page flag, timings, byte counts and ratings. It excludes repository names, paths, commit IDs, prompts, argument values, error messages and response content. There is no upload. The next recorded call prunes data beyond 30 UTC days or 10,000 calls. A storage error stops recording for that session and prints a warning on stderr. To stop collection, remove the flag and restart clients. Run `tessera usage clear --yes` to delete all rows, including ratings.

## Tool sequence

Start with **`tessera_preflight`** as the one-call entry point, then drill down with the focused tools when you need paging, full evidence, search or a control comparison.

| When | Tool | Arguments |
|---|---|---|
| Starting any check (1-call entry point) | `tessera_preflight` | Pass `{"file":"services/catalog/routes.go","line":42}` for impact plus correlated diff findings and ready `watch_targets`, or `{}` to review tracked changes (and recent breaking history on a clean tree). Accepts optional `commit`, `freeze` and `limit` (1–10, default 5). |
| [Checking several locations](#check-a-caller-handler-and-control-together) | `tessera_preflight` | Pass `locations` with up to eight file and optional line pairs. Match each row’s `finding_ids` to the shared review. |
| [Before editing an operation](#plan-an-operation-change-before-editing) | `tessera_plan` | Use `change` with an exact `operation` or a short `query` for choices. |
| At a specific line (drill-down) | `tessera_impact` | Pass `{"file":"services/catalog/routes.go","line":42}`. Omit the line to see all direct matches for the file. |
| Searching the repo | `tessera_context` | Start with `{}` or narrow by `{"query":"GET /books"}`. Search service names, operations, files and supported Go or Rust handler symbols. |
| [Finding gaps in HTTP coverage](#find-gaps-in-http-coverage) | `tessera_context` | Pass `{"route_coverage":"unmatched","caller_check":"present"}` for local registrations with callers and no unique OpenAPI match. |
| For one operation | `tessera_watch` | Pass `service` and `operation` from the producer side (or copy an entry from `watch_targets`). Add a `control_operation` to test an expected unaffected neighbor in the same comparison. |
| With a clean tree (full list) | `tessera_history` | `{"limit":3}` ranks recent contract edits, Go JSON changes and missing HTTP registrations. Look in `history.entries`. |
| After editing (full brief) | `tessera_review` | `{}` checks the configured comparison. Use `{"commit":"<full head_commit>"}` for a pair returned by `tessera_preflight` or `tessera_history` in this process. |
| To test a [compatibility freeze](ci-cd.md#test-a-contract-freeze) | `tessera_preflight` or `tessera_review` | Pass `{"freeze":true}` on each check. The first working-tree freeze pins the base commit for this process. A listed historical comparison keeps its own pair. Check `freeze`, `gate`, `status` and `coverage` together. |
| To verify more callers | `tessera_review` | Repeat the comparison with `finding_id` set to the finding's `id`. `limit` and `offset` now apply to evidence. |

`tessera_context`, `tessera_impact`, `tessera_history` and `tessera_review` accept `limit` (1–20, default 5) and `offset` (default 0). Use `next_offset` for the next page. Counts cover the full comparison. Refresh from page one if working files change.

For a review, pass `next_arguments` directly to `tessera_review`. In a repository preflight, start with `review.next_arguments`. The arguments preserve the selected commit, baseline, freeze mode and any finding ID. A finding ID stays stable when callers change. The separate `review_id` covers the ranked findings, evidence beyond the preview, provisional hints, revisions, coverage and gate. An edit that leaves the report unchanged can keep the same ID.

To inspect a single finding, pass its ID as `finding_id` and the original `review_id` as `expected_review`. For a location preflight use `matched_review.review_id`. Keep the same comparison and freeze mode. On a mismatch discard earlier pages and request the first page again without `expected_review`. The CLI equivalent is `tessera review -f brief --offset 5 --expected-review "$review_id"` for a default five-item page. Repeat any revision and gate flags on each call.

A history request considers up to 100 local first-parent pairs within 30 seconds. Check `compared_count`, `incomplete_count` and `truncated`. A shallow clone can have no available pairs. Paging keeps the same ranked history window even if `HEAD` moves. Start again with `offset: 0` and no route cursor to refresh it.

### Plan an operation change before editing

When the intended change is clear but its location is uncertain, use `tessera_plan`. A word search returns candidates, even if only one operation matches.

```json
{"change":"remove_operation","query":"remove the books endpoint"}
```

If you know the top-level JSON key but have no route yet, omit both `query` and `operation`.

```json
{"change":"rename_response_field","field":"title"}
```

This searches for an exact key in the specified direction across supported HTTP operations. `field_evidence` distinguishes declarations, producer source, and client syntax. Results with more kinds of evidence appear first. Add `service` to narrow the search. A `query` searches route and handler words independently of key presence, which can help when adding a new field. A missed key may be nested, dynamic or outside coverage.

Choose an exact operation and service. For example, before renaming a top-level response key, ask for evidence about the old key.

```json
{"change":"rename_response_field","service":"catalog","operation":"GET /books/{id}","field":"title"}
```

- `change_operation` and `remove_operation` take an operation without a field. For `remove_response_field`, `rename_response_field` or `require_request_field`, provide the literal top-level JSON key.
- A choice includes the registration or declaration when available. `checked_path` is a literal in a handler. It may reject the request. Only the parent operation has a registration.
- Check `target.contract_state`, the implementation and the contract. An invalid or conflicting declaration blocks a rollout suggestion. With one unambiguous HTTP registration, an invalid document can still yield local caller evidence. The plan stays incomplete. Resolve the document issue and repeat the plan before relying on the contract. `located` means the operation was found. It grants no compatibility verdict.
- `local_consumers` counts distinct static consumers. `total_call_sites` counts their source locations. For response changes, `call_sites_with_possible_read` counts sites where a supported access to that exact key was found. Inspect the first `possible_read` and confirm how that reader handles missing and null values. Check the encoder and an unrelated caller. A key named by a success schema may be optional. A handler assignment may only change local state.
- Repeat the same arguments with `offset` set to `next_offset` and `expected_plan` set to `plan_id`. The limit applies separately to local call sites and server dependencies. Check both arrays until the cursor disappears. `server_dependency_count` counts matching rows, including separate sources or interfaces for the same caller. The ID covers the projected evidence before paging. A mismatch requires starting over. An unchanged ID cannot detect edits outside that evidence.
- In a Git checkout, verify `test_candidates` against the service and assertions before running anything. These are candidate locations from a bounded search of tracked tests. Check `test_search.skipped_files`. No hit leaves coverage unknown.
- Compare real requests in both rollout orders. After editing, use `tessera_preflight`, pass `watch_arguments` to `tessera_watch` with an independent control, and check `tessera_repair` for remaining work. A plan can include untracked source that a review cannot see.

For example, to check adding a required key to a request, start with the existing writers.

```json
{"change":"require_request_field","service":"catalog","operation":"POST /books","field":"isbn"}
```

Inspect `target.field.request`. For one simple OpenAPI 3 JSON object, `named_in_body` covers request-visible keys. A `required_in_body` key is required when a body is supplied. `body_required` says whether callers can leave out the entire body. Missing flags indicate unavailable evidence.

The first callers shown are those with a supported literal lacking the selected key. Follow `request_literal.object_line` and, when present, `key_line` in the caller's file. Pass the object or key line and file to `tessera_impact` to go back to the operation. The index recognizes direct fetch serialization, Axios data and request options passed to a wrapper in JavaScript or TypeScript. A wrapper or serializer can change the body. A key whose value is `undefined` may disappear. A spread, computed property or dynamic body contributes to `unknown_payload`. Check the real serialized request before deciding on a rollout. Neither payload values nor other key names appear in this evidence.

For an exact operation in a Git checkout, add `"history":true`. Inspect `target.history.sites` for up to three first-parent edits per cited registration, handler span, declaration, first response key and first caller or possible reader. Source positions refer to the current target. A working file must match the bytes at `HEAD`, even with an explicit review baseline. A modified or unverified file gets a gap instead of an attribution.

These commits changed lines. Verify the actual behavior in the diff before claiming that a route was introduced, removed or deployed. A boundary can be a shallow history cutoff. For a full replay, start a separate session with `--head` and a commit that has a local parent. Line history alone does not authorize a revision selector in the current session.

### Check a database column

Before a migration, call `tessera_preflight` with the `.sql` file and the line of a table or column definition. A file lookup lists tables. Pass the relevant `impact.sql_definitions.results[].context_arguments` to `tessera_context`. You can also start directly with the names.

```json
{"relation":"invoices","column":"total"}
```

A bare relation searches all schemas. `billing.invoices` matches only explicit qualifications. Use double quotes for case-sensitive identifiers. The lookup assumes unquoted names fold to lower case. Omit `column` to find other statements using that table. Keep the same checkout and replay `next_arguments` for the remaining sites. For a historical preflight, start MCP with `--head` at that commit before following a lookup.

| Evidence | What to verify |
|---|---|
| `column` | Open the physical line. A named read or write can depend on the spelling. A Java `mapping` only names the association. |
| `ambiguous_join` | The column lacks a qualifier. Check which table actually provides it. |
| `wildcard` | Check result shape and the client's field or position mapping. |
| `positional` | Run the insert on both schemas. In SQLite even a nullable column addition can change the required value count. |
| `whole_table` or `relation` | Check the migration order and which database the client uses. |

The scanner recognizes simple SQL statements in `.sql` files, Go and Rust literals, native Java Spring queries and explicit JPA mappings. It omits common test and dependency paths. It can miss constructed queries, stored procedures, common table expressions, dialect extensions and implicit mappings. It scans up to 20,000 files, 2 MiB each, with a 128 MiB read budget and up to 10,000 retained sites. Check `coverage` for skipped or partial files and truncation. Working files can change between pages.

These are static candidates. A matching name in two projects can refer to entirely separate databases. Confirm the target, test the old client against the proposed migration and the new client against the previous schema, and assert returned values. A passing repository gate gives no assurance about SQL.

#### Review a proposed migration

In the [parcel exercise](migrations.md), upgrading either side first loses
work. The same insert succeeds on one database and fails on the other.
Run the example to see which checks need the original reader and which
need the proposed one.

After editing, run `tessera_review` or `tessera review -f brief`. Stage new migrations first. The full review compares tracked `.sql` edits with the base commit. It looks for new column drops and renames in simple `ALTER TABLE` statements and changes to explicit column lists in matching `CREATE TABLE` statements. A new column can produce `SQL_POSITIONAL_INSERT` if old code inserts values by position. Removing an entire migration file does not imply a deployed drop.

For `SQL_NEW_COLUMN_USE`, follow `evidence[].target` into the proposed revision. The changed query line names a column added in the same comparison. Try the query against the previous schema. Then migrate a copy of the old data and exercise the old client, including any values the migration rewrites. A database-first rollout can still break old readers. Ask `tessera_preflight` about an exact query line to bring that site to the front of the evidence list.

A `SQL_BACKFILL_REWRITE` points to an UPDATE that fills a newly added column and uses CASE to remap a second column selected by a baseline query. Exercise both outcomes of the condition. Compare what the old reader does before and after migration, including when the query succeeds. This check covers explicit columns and a single UPDATE in the forward script. It misses separate updates, functions and dynamic SQL.

When the same table has risks in both orders, `other_order_path` points to one related change in the proposed revision. Inspect it with `tessera_preflight`. A `staged` repair calls for an intermediate version. Check positional writes before extending the table. Preserve old values until every reader can handle both forms, then test rollback.

Tessera checks up to 256 changed source files (64 MiB total) for these uses. It skips conventional migration directories and SQL files with table definitions. An `assignment_prefix` marks a literal Go UPDATE destination before a dynamic expression. Only the fixed part was examined. Runtime queries, database selection and the deployed migration state remain unknown.

The finding path points to the proposed migration. Each `evidence[].base` points into the **previous commit or selected baseline**, even when the same edit also updated the client. Follow `finding_id` for more evidence. A mapping, wildcard or ambiguous join needs confirmation. If `possible_sql_declarations` lists competing definitions, verify which database each client uses. `tessera_repair` offers a rollout check.

Review considers up to 128 edited scripts, 32 column changes and 256 sites per lookup. Check `coverage.sql_partial` for skipped inputs or limits. It ignores `.down.sql` and conventional Goose, sql-migrate and dbmate rollback sections. It does not replay migration history, prove that the DDL is valid, or check type changes and constraints. A drop followed by an addition of the same column in one file can still affect values and indexes. SQL advisories leave both the default and freeze gates unchanged.

### Check a queue or topic

Use `tessera_context` to find the exact operation, then ask `tessera_plan` for the publisher and its possible subscribers.

```json
{"change":"change_operation","service":"checkout","operation":"TOPIC orders"}
```

`TOPIC orders` and `TOPIC Orders` are distinct. The same rule applies to `QUEUE`. In `tessera.yaml`, use `produces_topics: ["kafka:orders"]` or `consumes_topics: ["kafka:orders"]` to specify the broker. An unqualified entry can match several brokers. A configured literal takes precedence over a source default. Conflicting settings can leave the destination unresolved.

Check the broker cluster, deployed configuration and subscriptions on both sides. A specific shared environment variable can suggest a link when one side lacks a literal and there is a single candidate destination. Two different literals never agree on that basis alone. A topic link supplies no evidence of delivery or successful decoding. Test both rollout orders and a retained message.

For some Go Kafka publishers, `queue_payload` links a typed parameter through `proto.Marshal` to the record value. Use `tessera_preflight` on `encode`, `value` or a line in `possible_schema`. A top-level field on its own line includes its numeric tag in `payload_field`. Compare the generated bindings to the candidate schema before relying on it. A changed tag can leave an old decoder with an empty value even when parsing succeeds.

This trace requires a single publisher site, a direct pointer parameter and a single use of the marshaled bytes in a Sarama, kafka-go or franz-go record. The schema search matches a unique top-level type by name and `go_package` path or path suffix in up to 256 scanned Protobuf files totaling 8 MiB. Skipped, duplicate, malformed or oversized inputs can leave the binding unresolved.

For a breaking change to the message or one of its direct fields, a brief review can include `queue_subscriber` rows from the tracked baseline. A topic watch in `any` mode reports matching schema changes as `source_hint`, including compatible additions. This evidence does not turn the topic into a gRPC method, establish field use or change the compatibility gate. Check nested messages, alternate encoders and runtime destinations separately.

For a proposed change to an existing Protobuf field, pass its literal schema name.

```json
{"change":"change_message_field","field":"shipping_tracking_id","service":"checkout","operation":"TOPIC orders"}
```

Omit `service` and `operation` to discover candidates. With an exact operation, check `payload_field.number` and compare `consumers_with_possible_read` with `local_consumers`. A consumer that resubscribes counts once. Zero located reads leaves usage unknown. An unresolved schema or field produces an incomplete plan without a reader count.

Follow `possible_decoder` in the subscription file from `receive_line` through any `forward_line` to `decode_line`. A `possible_reads` entry can point to a helper in another `file` via `via_line` in the subscriber. Pass the read location to `tessera_preflight` to find the publisher and field. A break on another field can remain in `other_findings` while the repository gate fails.

This analysis recognizes selected single-topic C# Confluent and Kotlin Kafka consumers. It checks the generated namespace or import and follows a direct value decode, one local C# method, or a typed Java method called from Kotlin. It keeps the first supported read per field for up to 16 fields. Ambiguous subscriptions, transformations, nested fields and dynamic handlers can leave gaps. Confirm the actual decoder and replay representative records before claiming impact.

### Find gaps in HTTP coverage

Ask `tessera_context` for `{}`. When it finds visible HTTP registrations,
`http_routes` counts each producer, route and registration location once.
Its totals cover the whole local scan, even on a filtered page. Pass
`http_routes.unmatched_arguments` back to `tessera_context` to inspect the
gaps. To start with routes that have local callers, use

```json
{"route_coverage":"unmatched","caller_check":"present","limit":5}
```

| `route_coverage` | Which registrations appear |
|---|---|
| `all` | Every visible local HTTP registration. |
| `matched` | A unique OpenAPI method and path match. Check `route` when a prefix or parameter name differs from `operation`. |
| `outside` | Discovery compared the service’s documents and identified an undocumented route. A private endpoint may intentionally fall outside the public API. |
| `unverified` | No conclusive comparison. Check `route_issue` for an absent or invalid document, a possible mount prefix mismatch or a match that could not be uniquely established. |
| `unmatched` | Both `outside` and `unverified`. |

Use `route_issue` to choose the next check.

| Issue | Next check |
|---|---|
| `UNDOCUMENTED_ROUTE` | Compare the registration and example call with the intended public interface. |
| `NO_OPENAPI_DOCUMENT` | Check which files discovery assigned to the producer. Inferred drafts cannot establish coverage. |
| `INVALID_OPENAPI` | Repair the service’s invalid document and repeat the scan. One invalid file can prevent matches for other routes on that service. |
| `ROUTE_PREFIX_UNVERIFIED` | Compare the router mount point, proxy prefix and document server URL. |
| `NO_UNIQUE_MATCH` | Check overlapping declarations and document scope before assigning the route to one interface. |

Use `caller_check: "missing"` to look for registrations without a visible local
caller. `static_callers` counts distinct local consumers. Each row shows at
most one example call site. A `query` for a client or file selects a matching
example and keeps the full count. Generated SDK methods, declarations and
shared-server dependencies do not count as local calls. External or dynamic
callers may still exist. Use the traffic comparison for recorded requests.

Pass `next_arguments` to `tessera_context` for another page. Pass
`preflight_arguments` to `tessera_preflight` to trace up to eight distinct
registration locations on the page. Check `omitted_locations` and narrow
the query for additional sites. For Go, a single local `http.HandlerFunc`
wrapper can lead to its inner handler when the closure forwards the original
writer and request. A guard may still reject a request before it reaches that
handler.

A Go binary can serve an OpenAPI document that the scanner cannot see inside
a string literal. Keep the document in a YAML or JSON file and embed that
file with `//go:embed`. This gives discovery, Git review and the HTTP endpoint
a common source. See [the API reference](../api/reference.md#health-stats-docs).

### Find a removed HTTP registration

1. Inspect `history.route_search`. Tessera looks for disappearing routes in Go, Java, JavaScript, TypeScript, Python and Rust. It also checks for a new route and a potential client edit in different files, even when both files are new. Changes to Go error branches, literal response keys or their JSON types can also trigger a check, as can removed or newly optional fields in a tagged struct. A declaration alone cannot establish that a route uses the type. Tessera compares both service snapshots for up to three of the newest candidate pairs. A move within one service can leave the same route available.
2. Compare `checked_pairs` with `candidate_pairs`. If `limited` is true, some checks were skipped. Zero candidates with `limited: true` means the search was unavailable. The search has an 18-second budget inside the history deadline, with limits of 4,096 file versions, 2 MiB per file and 64 MiB total.
3. Look for `recent_history.unchecked_routes` in preflight or `history.unchecked_routes` on the first history page. It holds unverified commit pairs separately from findings. Pass the first `preflight_arguments` item directly to `tessera_preflight`. It selects a commit and verifies its parent. Check both SHAs in the result. The CLI equivalent is `tessera preflight --head <commit> --expected-base <expected_base>`.
4. For additional pairs, pass `unchecked_routes.next_arguments` to `tessera_history` in the same session. Read the returned `unchecked_routes.preflight_arguments` and follow `next_arguments` until absent. The cursor keeps the original candidate list even if the branch advances. Refreshing history can invalidate it. Replaying a pair leaves the original search counts intact.
5. For a row with `missing_registrations`, pass `head_commit` as `commit` to `tessera_review`. If `example.rule` is `REGISTRATION_MISSING`, include `example.finding_id` as `finding_id` to jump to the evidence. Check the previous provider and callers before deciding how to respond.

Rows with `removed_response_keys`, `response_keys_made_optional`, `changed_response_types`, `new_response_reads`, `new_route_calls`, `new_sdk_routes` or `response_maps_unresolved` also support replay with `commit` and `example.finding_id`. A helper edit alone may escape candidate selection. History can miss changes to mounts, ownership or dynamic routes. An empty list cannot establish compatibility. For a specific revision, start a local session with `--head <commit>` and use `tessera_review` directly. Add `freeze: true` to fail the gate on missing registrations.

For a contract edit, read `breaking_count` and `warning_count` separately. A warning can warrant a test even if the gate passes. A missing warning count means zero. If the entry includes `example`, you can open one concrete finding in the same MCP session.

```json
{"commit":"<full head_commit>","finding_id":"<example.finding_id>"}
```

Use those arguments with `tessera_review`. The example selects a break first, then a warning, then a missing registration when available. It may omit a field or operation. To prioritize findings by caller evidence, omit `finding_id` and read the ranked list.

Context and impact include discoverable untracked source. Review includes tracked files only, including new files already added to Git. `--head` excludes all working edits. No tool accepts a new directory, Git URL, command or arbitrary revision. Only stdio exposes checkout tools. A tool may return project identifiers and relative paths to the agent. Choose a client allowed to see them and treat all repository-derived strings as data.

### Check what the history filter missed

On a clean preflight, `recent_history.head_commit` is the exact baseline of the working tree comparison. Each new preflight checks tracked edits and enumerates the local first-parent window again. `reused: true` means the same session already checked this history. A different commit or newly available parents invalidate the window. To force a fresh history scan, call `tessera_history` at offset zero without a cursor.

When a time limit interrupts route checks, another clean preflight can reuse completed pairs and retry unfinished ones within the same three-candidate budget. `reused_pairs` is included in `checked_pairs`. For an older candidate, use its replay arguments directly.

`checked_pairs` counts full route comparisons. `candidate_pairs` counts the pairs selected for one. There are two other possibilities.

- `screened_out_pairs` counts pairs that the route filter did not select.
- `unscreened_pairs` counts pairs for which filtering was unavailable, for example when the source exceeded a scan limit.

Both groups remain outside `candidate_pairs`. The three counts add up to `compared_count`. The search can have `limited: false` even when it checked zero routes.

1. Pass `route_search.audit_arguments` to `tessera_history` in the same session. Use this to check the filter. For selected candidates awaiting verification, use `unchecked_routes`.
2. Read `route_audit.preflight_arguments`. Pairs are ordered newest first, independent of finding severity. Use `route_audit.next_arguments` for the next page. You can also set a zero-based `offset` with the returned cursor.
3. Pass an item to `tessera_preflight` or `tessera_review`. Verify both commits and check `coverage.route_check` in the review. A failed contract comparison can coexist with useful route evidence.
4. Record unavailable reviews separately. When measuring missed alerts, check every skipped pair in a bounded window or choose offsets before reading the findings. Checking only the newest pairs can miss a change deeper in the history.

Agreement with full review measures the filter. Both checks can still miss runtime behavior. Confirm important cases against the code and exercise the old and new deployments.

### Trace a line of code

An agent editing a handler can start from its cursor without knowing the service name. For example, a request inside the body of a Go handler might look like this.

```json
{
  "name": "tessera_impact",
  "arguments": { "file": "services/catalog/routes.go", "line": 42 }
}
```

Substitute the file and one-based line from your checkout. In a local source preview, **API map → Trace code** accepts the same location as `services/catalog/routes.go:42`. Try the suggested location to see an example from your project. **Copy for agent** copies the request and one page of evidence. Keep the checkout and commit consistent when replaying it.

| Result | What to do |
|---|---|
| `located` | Check `matched_by`, handler range and caller locations. Shared handlers can serve several operations. Pass `watch_arguments` to `tessera_watch` when available. |
| `conflict` | Compare the repeated OpenAPI path or method lines. For example, if only one copy lists a 503 response, inspect the handler's timeout branch and test both clients before combining the entries. |
| `incomplete` | Verify which contract owns the operation and repair parse errors before trusting a watch. |
| `unresolved` | Check `dynamic_path` for candidate registrations. Retry without `line` or search with `tessera_context`. A missing match says nothing about safety. |

For an unresolved line with `dynamic_path`, inspect the client request at `call`. Count path segments from one after the leading slash. For example, in `/orders/{id}/assign/{kind}`, segment 4 might be `team` or `user`. Compare the runtime value with the listed registrations. These candidates never establish a caller or generate a watch. The diagnostic covers a single varying literal on one service, with two to five possible registrations and no explicit host or environment binding.

### Compare request logs with source

Use `tessera_context` when a log or trace tool has supplied **aggregate counts** for a single service, environment and time window. Group only request completion events by registered route template, method and status. A request can produce many other log lines. Keep missing route labels in a separate group per status. Avoid raw URLs, identifiers, headers and log messages. Tessera makes no telemetry queries and writes no counts to disk.

```json
{
  "traffic": [
    {"service":"catalog","route":"GET /books/{id}","status":200,"count":240},
    {"service":"catalog","route":"GET /books/{id}","status":404,"count":3},
    {"service":"catalog","route":"GET /books/{id}","status":503,"count":2},
    {"service":"catalog","route":"POST /books","status":202,"count":12},
    {"status":401,"count":8}
  ]
}
```

Send 1–100 groups. Include the method once in `route`. Use `service` to narrow to a known local producer. Omit search and pagination arguments. Results group identical service and route pairs, preserve counts by status, and reference zero-based input indices in `rows`. Unmatched values are omitted from the response.

- `matched` counts records with one candidate registration. `parameter_shape` allows different names in brace parameters. A literal ID does not match a parameter.
- `ambiguous` counts records with several candidates. Check service ownership before attributing a call.
- `unmatched` counts labeled records with no local registration. Check the deployed SHA, proxy rewrites and gaps in discovery.
- `without_route` counts records lacking a route label. Investigate why instrumentation lacks a label separately.

For a unique handler, inspect `response_check`. A `listed` group has a local OpenAPI response selector for every logged status. An `unlisted` group has at least one exception. `unverified` means there is no usable match to a declared response list. An inferred contract cannot establish coverage. `status_matches` shows the exact selector, then a class such as `4XX` if applicable, then `default`, or `unlisted`. This checks the status only. Verify the deployed version, proxy behavior and body separately.

When the sample contains HTTP 5xx responses, check `server_errors.records` and `unlocated_records`. Unlocated records lack a unique, usable registration in the selected source. Pass `server_errors.preflight_arguments` directly to `tessera_preflight` in the same session when present. This checks up to eight distinct registration lines, ordered by descending 5xx count with ties in input order. `omitted_locations` counts additional sites. When routes share a line, preflight asks for enough results to include the other registrations there, up to ten per location. Match each error group by producer and operation. A neighboring result can have zero errors. If a location has `impact.next_offset`, call `tessera_impact` with the same file and line and that offset to continue. A suggested watch control can be unchanged in Git and still be failing in the logs.

For a pinned comparison, start the local MCP server with `--base <old-sha> --head <new-sha>` and add `"compare_base":true`. An unmatched route with a single registration in the base returns `base_registration` and `watch_arguments`. Pass these arguments to `tessera_watch` and add an unaffected `control_operation` on the same service. Verify both SHAs. The `baseline_only` count is a subset of `unmatched`.

The counts describe the submitted records. Duplicate events, sampling and suppression of routine successes can distort rates. Confirm deployment and logging coverage before claiming a regression. This lookup neither establishes a caller dependency nor changes a review decision.

### Compare two log windows

Use equal, nonoverlapping windows from the same environment and source, with identical filters. Check each aggregate sum against a separate event count before sending it. A truncated top list can make a route appear to vanish. Send 1–100 groups per window. Keep the two time ranges with your investigation.

```json
{
  "previous_traffic": [
    {"route":"POST /orders","status":503,"count":12},
    {"route":"GET /orders","status":200,"count":30},
    {"route":"POST /imports","status":500,"count":5}
  ],
  "traffic": [
    {"route":"POST /orders","status":503,"count":3},
    {"route":"GET /orders","status":200,"count":30}
  ],
  "limit": 3
}
```

The comparison pairs identical service and route labels against one source snapshot. With a unique registration, `POST /orders` has a `5xx_delta` of −9. `POST /imports` is `previous_only`. No current sample means there is no evidence of recovery. Counts for ambiguous, unmatched and unlabeled rows remain visible. Only groups present on both sides with a unique source match get error deltas. Row indices start at zero in each input separately.

Groups with the largest 5xx counts in either window come first, followed by 4xx. Use `next_arguments` to page without resending the counts. For an unchanged control, call `tessera_context` with `{"traffic_id":"RETURNED_ID","query":"GET /orders"}`. This filters source matches by substring. Check the exact operation and producer. Window totals always cover the entire input. Pass `preflight_arguments` to `tessera_preflight` for this page's error sites or the selected control. Check the deployed revision independently.

Read `response_coverage` for a single window or under `previous` and `current`. For each status class, `records` counts all supplied completions, including rows without a route. `checked` counts those with a usable OpenAPI response declaration, including any `unlisted` codes. For example, if all 50 successes were checked and none of 12 server errors were checked, zero exceptions tells you nothing about the 12 errors. Check the denominator for the class you care about. Tessera compares status codes only. It cannot verify response bodies or how much traffic reached your logs.

For a comparison, pass `unchecked_arguments` to `tessera_context` to inspect gaps across pages or `unlisted_arguments` for unexpected statuses. For a narrower check, supply `traffic_id` with `response_check` set to `unverified` for mapped operations missing usable declarations or `fallback` for groups where at least one status used a class range or `default`. The `range` and `default` counts are part of `checked`. Filtering by `query` or `response_check` includes `status_matches` when available. The totals still cover the full windows.

To find active routes that lack a known client, pass `missing_caller_arguments`
to `tessera_context`. Each window counts matched records without a static caller
in `without_static_caller` and the 5xx subset in `5xx_without_static_caller`.
Both omit zeros. Missing route labels, ambiguous matches and unresolved
requests have separate counts.

For example, combine `caller_check: "missing"` with `response_check: "unchecked"`
and the `traffic_id` to find requests with neither a local call site nor
a verified response code. Use `caller_check: "present"` for controls.
`static_callers` counts distinct local clients with an HTTP call site
linked to that registration. Several call sites in one client count once.
The sender of a particular request remains unknown. Check the deployed
revision and external clients before changing a busy route.

If an operation has `possible_write_count`, repeat the call with `traffic_id` and a `query` for that operation. `possible_writes` lists up to eight places per route that could emit one of the 4xx or 5xx codes in the two windows. Replay a result’s `next_writes_arguments` with `tessera_context` for the next page of that route’s sites. Server errors come first. Use `line` in the registration file unless `file` names a sibling.

For a Go `net/http` forwarding helper, `forwarded_at` points to where it passes that status to `WriteHeader` or `http.Error`. Check `forwarded_file` if the helper lives in another file. A nearby `err != nil` check can identify the preceding call in `error_from` and `call_line`. An `errors.Is` guard can identify an `error_symbol`.

For FastAPI and Starlette, check direct `raise HTTPException(...)` statements in decorated module-level handlers. Tessera recognizes literal codes and named status constants imported with `from`. A simple helper with no arguments that returns an exception can supply a `constructed_at` line. The `line` field still points to the raise. Dynamic exceptions, dependency injection and nested handlers may be missed.

Treat these as leads. Check the guard, any earlier response and a matching trace or diagnostic. Middleware, other packages, computed codes and deeper calls can be missed. Several branches can return the same code.

For `POST /v1/logs`, `POST /v1/metrics` and `POST /v1/traces`, `possible_otlp_exports` lists up to four OpenTelemetry Collector configuration sites and counts any omitted sites. Pass `file` and `pipeline_line` or `endpoint_line` as `file` and `line` to `tessera_preflight`. Check which configuration was deployed and where the exporter pointed. These hints add no callers or release obligations.

You can also check `compression_line` and `encoding_line`. For example, removing `compression: none` can change the wire format even when the URL stays the same. Check the installed exporter's default and send a request to a test receiver. `unset` means the key is absent, while `unknown` means Tessera could not identify a supported literal. These settings do not establish receiver compatibility.

Tessera follows YAML pipeline references to OTLP/HTTP exporters when a literal destination matches the service and standard path. A whole environment variable as the base URL requires a unique route registration in the workspace. Tessera never resolves the variable or includes endpoint values or headers in these hints. Dynamic signal overrides, generated configurations and nonstandard paths can be missed.

Only the latest successful comparison stays in session memory. Paging returns that snapshot even after a working file changes. Resend both windows to rescan. Optional `compare_base` checks unmatched templates against a pinned Git baseline. The two log windows have no implied association with either Git revision.


### Follow a request through an Axum dispatcher

One registration can serve several paths. For example, a handler for `POST /parcel/{op}` can pass `uri.path()` to a function that checks `"/parcel/ship"`. Try these requests in a project with that structure.

1. Search `tessera_context` for `{"query":"POST /parcel/ship"}`. A `path_check` result lists the parent operation, registration, handler, checked path and comparison location. Keep the parent key for watches. The overview reports the number of checks on its registration.
2. Pass the comparison's file and line to `tessera_impact`. Follow `registrations[].path_checks[].via` in order from the handler to the comparison. All these lines belong to the handler file. A comparison may be a guard that rejects the request. Check the return and an unrelated branch.
3. Inspect `possible_requests` for a matching method and path. A typed reqwest client can build a URL with `join` using a literal or a formatted segment supplied by a method invocation. Check that the configured base URL points to this service before attributing the call. A match on this evidence alone has status `incomplete`. These hints never add caller links or change a contract verdict.

Tracing covers simple, named Axum handlers with a `Uri` parameter and up to two same-file forwarding calls. It looks for literal equality checks and match arms. Client hints cover sibling Rust files with explicit client and URL fields and at most one forwarding method. Arbitrary data flow, macros, runtime branches and traffic remain unverified. Impact shows up to 12 checks and three possible requests per check. Search by concrete path or trace a specific line to prioritize it.

### Find operations that reference a shared OpenAPI component

Pass a line inside a reusable schema, response, parameter, header, media type or request body to `tessera_impact`. For example, in Apache Iceberg at `e9d67625c`, try the definition of `CommitTableRequest`.

```json
{"file":"open-api/rest-catalog-open-api.yaml","line":4499}
```

Two operations reference this schema. The table update points to it at line 1202. The transaction operation goes through `CommitTransactionRequest`. Follow `contracts[].reference_lines` in order, first line 1630 and then 4543. Both results have `matched_by: ["contract_component"]`. This revision fails contract validation, so treat the locations as leads. No operation watch is available until the document validates.

If several files in one directory refer to a shared file, query the shared file by itself to see the referring operations. Add a line to narrow the result to a component definition the scanner found. For `sibling_reference`, follow `reference_lines` in the referring document, then `sibling_lines` in the queried file when present. A file-only lookup can match a literal spelling even if the file is missing. The status remains `incomplete`. **A passing gate cannot verify edits confined to a shared fragment.** Bundle each revision with its own dependencies before comparing the contracts.

When a tracked fragment changes, review checks unchanged YAML and JSON contracts in the same directory for references to that file. `SHARED_COMPONENT_CHANGED` reports one coverage gap per shared file, including an example in the referring document. This check works at file level, so even a documentation edit can trigger it. Inspect the edited line to narrow the search. The default gate leaves this advisory and reports `incomplete`. Strict freeze blocks until the gap is addressed. Contracts that also changed already receive the normal comparison.

The trace shows one path of up to 16 literal references per operation and document. It can cross one sibling boundary. The scanner considers standalone `components` maps in ordinary YAML and JSON inputs, up to 2 MiB per file and 8 MiB of fragment candidates per scan. It does not read files named by pointers or fetch remote documents. Path-level parameters, alias targets, nested resource IDs, arbitrary JSON pointers and links through examples are outside this trace. A reference to a schema alone cannot tell you which properties a client reads.

### Find an operation in a rejected document

Search `tessera_context` by method and path. A result with `source: "unverified_declaration"` points to a literal OpenAPI method even if the document failed validation. Trace its `declaration` with `tessera_impact` and check for duplicate paths or methods. A document may need bundling if its references live in other files. Keep the document blocked until it validates. These coordinates do not establish contract ownership or a caller.

Look for `document_issue` on the context result or an impact result’s `contracts` entry. Its `lines` locate a duplicate key, a missing local schema reference or an unresolved sibling component. A blocker can be anywhere in the document, including an unrelated endpoint. Fix the file and repeat the lookup. Some validation errors have no line hint.

### Trace a Java REST handler

In addition to Spring mappings, Tessera recognizes concrete classes directly extending `BaseRestHandler` or implementing `RestHandler` that return a literal `List.of(new Route(...))` from `routes()`. The full project scan can also follow up to eight abstract parents in the same service, using explicit imports or local package names. A registration can lead to a unique `prepareRequest` implementation or to a method implementing an abstract hook returned by the parent. The parent may handle some requests itself.

One handler may implement several methods, including GET and HEAD. Check each separately. The full scan can join short path expressions made from literals and uppercase `static final String` fields in the same class or an explicitly imported class. Check a registration’s `route_constants` in `tessera_impact`. Trace a listed field line to find the operations that use it. Look for `matched_by` containing `route_constant`.

Tessera only looks for imported constants in uniquely named Java files already seen in the service. It reads up to 8 MiB of those files per service. Method calls, object conversions, ambiguous declarations and wildcard imports can leave gaps. Single-file history checks can miss inherited registrations or path constants. Replay a specific commit for a full scan.

When a pinned discovery snapshot exceeds 512 MiB, Tessera retries without common media, font and archive extensions. The same size and entry limits apply. Use the relevant source subtree if the remaining inputs are still too large.

### Find a client to test

Search `tessera_context` by operation or client method. If a service ships matching client code under `sdk/` or `sdks/`, a registration can include `possible_sdk_requests.sites`. Pass a site's `file` and `line` to `tessera_preflight`. Check `definition_line` for the method and, when present, `transport_line` for the helper sending the request. The overview omits these sites. A focused result shows up to four, prioritizing your query.

Use this evidence to select an SDK version for a test. Confirm the configured destination and exercise the method against both server versions. Inspect an unaffected operation and check authorization separately. The location match `possible_sdk_request` adds no callers, usage counts or release obligations.

When a registration disappears, `tessera_review` keeps matching SDK methods from the base revision even if the same change removed them. Follow `REGISTRATION_MISSING` with its `finding_id` to page through `possible_sdk_request` evidence. Call `tessera_repair` with that ID and `tests: true` for up to four `possible_base_sdk_requests.sites`. Check out the base SDK separately and point it at the proposed server. Check both the status and the returned values.

The lookup covers exported Go client methods with extracted relative requests and simple Python and TypeScript client helpers forwarding a path to an HTTP library. The method and path must match one registration in the same service. Dynamic dispatch, base path rewrites and other client layouts may be missing. An invalid API description still requires repair.

### Trace a generated Python SDK method

When coverage includes `generated_sdk_methods`, search `tessera_context` for an operation or a Python method such as `Books.get_book`. The overview omits per-method details. A match can include up to four entries in `generated_sdk.methods`. Pass either the definition or the serializer location to `tessera_impact` to trace the corresponding operation. Check `omitted` for additional methods.

This lookup recognizes OpenAPI Generator classes with literal `param_serialize` calls and direct forwarding from the primary method. It requires a unique validated contract for the same service and operation. Generated bindings show what the client can request. Check imports, method calls and real assertions separately. A generated test with only a docstring and `pass` exercises nothing.

### Follow a Java message to its codec

For a native protocol, try `tessera_context` with `{"query":"opcode 7"}`, the enum constant or a codec symbol. An exact decimal opcode lookup keeps 1 separate from 10. The scanner recognizes Java enum tables with literal opcode, request or response direction and a static codec member, in files assigned to a service. It retains up to 4,096 declarations. A build file alone does not establish a service.

Check the returned `declaration` and, when available, `message.codec_declaration`. The latter requires a unique static field in the same package or an explicitly imported class within that service. A placeholder codec may reject every message. Verify encoding, decoding and support for both deployed versions separately. These declarations do not create HTTP registrations, callers, compatibility verdicts or watches.

### Interpret source coordinates

The tool uses physical source coordinates. It recognizes direct call and registration lines, supported same-package Go handlers, decorated Python endpoints, explicit OpenAPI path and method declarations, Protobuf RPCs and GraphQL root fields. A shared Protobuf file can declare methods on different services. Each result uses the original file’s physical lines and the fully qualified method name. A matching method and path establish a route link only. Shared schemas, helpers, aliases, generated code and dynamic calls can be missed. A spec-only file lookup also works for other supported protocols. Each operation shows up to five locations of each kind, prioritizing the requested caller and distinct consumers. Search the operation in `tessera_context` for more call sites.

Literal status codes in rejected documents are diagnostic clues. A repeated path can hide an entire method, shown by an absent `method_line`. Tessera keeps the contract invalid and withholds watch arguments for the conflicting operation. It never chooses a winning definition. A pinned `--head` reuses the source index in the same session. Working files are read again on every lookup.

### Follow a client read back to the request

In the [bookshop](../getting-started/first-review.md), call `tessera_impact` with `{"file":"services/storefront/client.ts","line":4}`. The match includes `response_read` in `matched_by`. A call site can now include a `possible_read` object.

```json
{
  "consumer": "storefront",
  "location": "services/storefront/client.ts:2",
  "possible_read": {
    "field": "title",
    "body": "services/storefront/client.ts:3",
    "location": "services/storefront/client.ts:4"
  }
}
```

The three locations identify the request, response body and property access. Trace any of them. Tessera recognizes a narrow set of JavaScript and TypeScript patterns, including an awaited `fetch` followed by `response.json()` and a direct return, or an imported Axios method with a direct `response.data` access. It can also follow an inline React Query function that returns that body. Aliases, transformations, dynamically selected keys and multiple calls on one line can leave gaps.

In `tessera_review`, look for `possible_read` on the caller evidence for an affected top-level property of a documented JSON success response. These locations refer to the **base revision**. Check the caller with a complete response where the property is absent or null. The hint cannot establish runtime usage, change `field_usage` or narrow the gate.

For JavaScript and TypeScript calls, Tessera also follows one same-file helper that passes the URL straight to global `fetch`. A literal method, a simple options factory and certain forwarded option spreads can identify the verb. A rewritten URL or an unknown method can leave the call unresolved. Verify the client actually reads a field before claiming that a change breaks it.

### Follow an imported HTTP client

In the Tessera checkout, trace the line containing `usePendingReviews(detail?.service.id)` in `frontend/src/pages/ServiceDetailPage.tsx`. The service page imports `api`, passes a callback to TanStack Query and reads a property on the result. Follow the coordinates in the trace.

| Evidence | What to check |
|---|---|
| `call_sites[].location` | The HTTP request in the client module |
| `possible_read.client_call` | The component's call or query function reference |
| `possible_read.body` | The result variable or destructured query data |
| `possible_read.location` | The top-level property access, here `service` |
| `response_keys` | A matching Go response key, its declaration or literal, and its encoder, when available |

Try the adjacent `detail?.interfaces?.length` line. It uses the same HTTP operation and a different field. Removing only `service` produces an advisory for the first read. On the second read it counts under `other_findings` when the field is unambiguous. A freeze still fails for the repository. A property read is a lead for a test. It does not prove how the client behaves when the property disappears.

A shared request may have multiple readers. The requested line takes priority. Inspect `additional_reads` and `omitted_reads` on a call site for the rest of the sample. Impact uses the selected source tree. Review uses the base revision for caller evidence. A watch labels the revision with `evidence_from`. These hints do not change the watch rule or its signal.

After a direct `const book = await response.json()`, Tessera can follow consecutive bindings such as `const id = book.id` and a final `return book.title`. It stops at a transformation, mutation or branch.

When a page calls an imported client, trace `client_calls` to the HTTP request at `call_sites[].location`. A `client_call` match can lead from a Vue component or JavaScript or TypeScript function through one imported method to a handler. A call alone cannot establish which response fields the page uses. Follow `possible_read` separately for field evidence. An impact result shows up to four client calls per HTTP site, with the queried one first. Use `omitted_client_calls` to check for more.

This works with named imports and default exports of simple objects, including shorthand methods that call Axios. For Vue, Tessera checks one inline script block. Template expressions, external scripts and multiple script blocks are outside this check. Imports must resolve within one service using a relative path or a literal wildcard mapping in `jsconfig.json` or `tsconfig.json`. Dynamic bundler aliases and conflicting mappings can leave gaps.

The scanner follows one named import within a service. It supports relative paths and simple wildcard paths from a literal JSON `tsconfig.json`. It recognizes an exported async function returning a fetch response's JSON, or an exported arrow function or object method forwarding a JSON helper. Consumers can await the call or destructure `data` from a simple TanStack `useQuery`. Transformations, dynamic keys, re-exports, conflicting bindings, nested callbacks, generated clients and ambiguous paths can leave gaps. The search inspects up to 512 tokens from a binding, collects up to 16 reads per binding and retains up to 64 per HTTP call. The displayed sample shows up to four per site.

### Verify a changed refusal

A service can start refusing a request while preserving its URL, response types and documented status codes. A review with route checks can show `GO_ERROR_BRANCH_ADDED`, `GO_ERROR_STATUS_CHANGED` or `GO_ERROR_BRANCH_NOT_FOUND`. These are source advisories and never block publication or a freeze on their own.

For example, an order handler might start passing `409` to `writeError` when `errors.Is(err, stock.ErrLow)`. Verify the status and response on a disposable service. Assert that the refused request did not reserve inventory. Check that an allowed order still works. A stubbed handler test can establish the HTTP mapping while leaving the inventory change untested.

The comparison checks named Go HTTP handlers in edited packages and simple factories returning a handler. It recognizes a direct `errors.Is` branch followed by one `http.Error`, `WriteHeader` or `writeError` call and a return. Helpers, nested conditions, additional statements and unresolved registrations can hide branches. Review `go_handlers_compared` and the cited lines. A refactor can remove the recognized pattern without changing behavior.

For a tracked test with `httptest.NewRequest` and adjacent `SetPathValue` calls on the same request, `basis: "path_value"` links explicit path bindings to a route template. Repeated or ambiguous segment values are skipped. Verify which service and assertions the test actually covers.

### Check a Go response map

Trace the literal keys or declared fields of a Go JSON response in `response_keys`. Start with `location` and `encode`. For a struct, `declared: true` identifies a field declaration. A separate `writer` points to the call to a helper when available. An `optional` field may be absent. A declaration cannot establish what a particular request returned.

Tessera follows a top-level `json.NewEncoder(w).Encode` in a `net/http` handler or one same-package writer helper, including a forwarded HTTP 200 status. It recognizes literal string-keyed maps, struct literals, and simple results from methods on the handler or a concrete field of its receiver. A single-use local variable can connect the result to the writer. The check covers up to 128 top-level keys. Custom encoders, ambiguous embedding, interface dispatch, dynamic keys and complex control flow can leave gaps.

For Gin, start from a direct method such as `r.GET` on an engine created by `gin.New` or `gin.Default`, or on a `*gin.Engine` parameter. Tessera joins literal group prefixes, including nested groups, before matching clients. An unknown group prefix leaves a coverage gap. For example, `api := r.Group("/api")` followed by `api.GET("/books", list)` registers `GET /api/books`. Trace one named or inline handler that writes a direct HTTP 200 with `c.JSON`. Literal `gin.H`, string-keyed maps and supported structs can supply keys. Multiple handlers, competing writers or an escaped context can prevent a match. A `HEAD` operation never inherits JSON body fields from a shared `GET` handler.

* `GO_RESPONSE_KEY_REMOVED` means the old response had a key the new one lacks. Read the base and target locations. A matching `possible_read` can help select a test. Run the old client against a complete response from the new handler and check an unchanged operation.
* `GO_RESPONSE_TYPE_CHANGED` means a key survived but its JSON value changed type. For example, an old integer reader can reject `"42"` even when the request succeeds. Check `evidence[].base_type` and `target_type`, then exercise both rollout orders with complete responses. Verify the decoded value even if the decoder accepts `null`. Try [Return a list](../bookshop.html?case=array) in the offline demo. The key survives, but the storefront calls a string method on an array.
* `GO_RESPONSE_KEY_MADE_OPTIONAL` means a previously unconditional key gained `omitempty` or `omitzero`. Test both an empty value and a populated one. Try **Omit empty title** in the [offline demo](../bookshop.html). Both requests return HTTP 200, yet the old storefront fails when the server leaves out the key.
* `GO_RESPONSE_MAP_UNRESOLVED` and `GO_RESPONSE_TYPE_UNRESOLVED` mean the route remains but its previous response can no longer be compared. Inspect both versions before judging compatibility.

For literal values in `map[string]any`, `map[string]interface{}` and `gin.H`, `json_type` describes the outer JSON value. Byte slices encode as strings. Integers and floats both count as numbers. Nested edits, variables, conversions, shadowed built-ins and custom encoders can leave gaps. An unknown type on either side skips the type check for that key.

The coverage counters `response_maps_compared` and `response_maps_unresolved` include structs. Check `removed_response_keys`, `response_keys_made_optional` and `changed_response_types` for field counts. Only previously recognized responses on surviving routes qualify. Each of these findings blocks a freeze. An `any` watch returns `source_hint` for a key change and `incomplete` for a lost comparison. A breaking-only watch checks contracts.

### Check a call to a new route

A client can switch to a new route while its old route still works. For example, a search page can switch from `GET /search` to `GET /search/page`. The old client may work with both servers, yet deploying the new client first can return a 404.

`NEW_ROUTE_CALL` links an edited client line to a newly registered route on a known provider without a matching contract. Both `evidence[].candidate_call.call` and `registration` point to the updated revision. Tessera checks the changed lines on the target side of the Git diff and samples one call per consumer and operation. A parameter rename, a line number shift or a new registration alone is insufficient. Dynamic routes can still serve the request.

Run the new client against the old server and assert the response body. Keep one unrelated operation as a control. Try `watch_arguments` in an `any` watch. Look for `new_registration`, candidate call sites and the new registration location. The rollout advisory alone passes a freeze. Check `new_route_calls` in coverage and history. History checks selected pairs and can miss new files and client languages. Replay a specific commit for a full comparison.

A `NEW_SDK_ROUTE` advisory groups changed SDK requests for a newly registered operation on an existing service. Both the registration and request lines must change in different tracked files. A new OpenAPI operation can be compatible while the new SDK still needs a server update. Verify the configured destination and try the updated method against the previous server. Assert the status, object ID and the returned fields the application uses.

Look for `new_sdk_routes` in coverage and history. Use `tessera_repair` with `tests: true` to get up to four `possible_target_sdk_requests.sites`. Page through `tessera_review` with the finding ID for the rest. SDK matches alone add no application callers and never block a release.

### Test a new client against the previous server

`GO_RESPONSE_READER_FIRST` links a newly detected JavaScript or TypeScript read to a top-level key added to a Go response in the same comparison. Trace `evidence[].candidate_read` from `call` through `possible_read` to `key`. These locations all refer to the updated code. The outer `base` points to the previous response. `new_response_reads` counts distinct client services and fields per route. Tessera samples one read for each pair. Check fallback behavior explicitly.

A compatible addition can pass both gates while this advisory still warrants a rollout test. An `any` watch includes up to five `candidate_reads`, separate from its original call sites. A simultaneous contract change takes priority over the source hint in `signal`. History looks for new Go keys alongside client edits in selected commits. Replay a specific commit to check it directly.

Choose **book.name** in the [rollout test](../bookshop.html#rollout) or run the same check with Go, Git and Node 22 from a built checkout.

```sh
shop=$(node scripts/bookshop-demo.mjs --example reader)
./bin/tessera preflight --local "$shop" -f text --freeze services/storefront/client.ts:4
node --experimental-strip-types "$shop/try.mjs"
node --experimental-strip-types "$shop/try.mjs" --base
```

The updated client renders the book when both keys are present. With the previous server, it receives HTTP 200 and throws `TypeError`. Try a fallback to the old field before shipping the client first.

### Check a response key before deleting it

A route match establishes the HTTP method and path. A caller may also use a field the contract never names. Trace the exact line of a Python dictionary assignment such as `result["progress"] = progress`. On a matched route with a supported OpenAPI success schema, `handler_write` compares the literal key with explicitly named top-level response properties.

If `named_in_success_response` is false, follow the assigned object to the return statement and check the clients. When the schema allows extra keys, the spec can stay unchanged while a UI loses data. Try a complete fixture with the key present, omitted and null. An assignment alone proves neither return flow nor client usage. The same key may also occur in an unrelated dictionary.

This optional check uses simple JSON success objects. It skips ambiguous ownership, unsupported response shapes and dynamic keys. A missing check means coverage is unknown. A named key can be optional or specific to one success variant.

### Read a large review

When paging through a committed comparison, keep the same local MCP session, revision pair and `freeze` value. Tessera can reuse the most recent comparison to open evidence without scanning both revisions again. An unsupported Go encoding still leaves the result incomplete even when Tessera reuses its evidence. Failed package reads and failed route scans are retried. A change of revision or freeze mode starts a fresh comparison. Working-tree reviews always read current tracked files, even when the baseline is frozen.

When more than five breaking changes are detected, `breaking_rules` summarizes the most frequent rules across all pages. Each entry gives the `rule`, its full `count` and a `finding_id` for one ranked example. Use that ID in `tessera_review` with the same comparison and freeze settings. A change to the same field across several operations can produce multiple findings. Use the caller evidence separately to assess impact.

The summary lists up to five rules. `other_breaking_rules` counts additional rule types. Follow `next_offset` on the original list for the full set. Single-finding requests omit the summary. In **Review changes**, choose a rule to narrow the files and search within a file by operation, field or rule. The gate and the copied brief still describe the whole comparison.

### Verify a missing route

A `REGISTRATION_MISSING` finding may include `possible_move` when one named handler has a single registration in each version and its method or path changed. The handler name and source file must match in the same service. Compare `base_handler` and `target_handler` and follow the updated `registration`. Run a request from the original client and one from a migrated client. Check the method, request body, permissions and returned values. A matching name cannot prove equivalent behavior. The finding ID, caller evidence and watch still describe the original registration. Its removal still blocks a freeze.

On a `REGISTRATION_MISSING` finding, look for `test_reference` in `evidence`. Its `target` names a line in a changed test file on the candidate side. Read the assertion before deciding whether the removal was intentional. For example, a test might explicitly expect 404. A test mention is separate from a caller, and it cannot make a freeze pass. [See how test references are sampled](ci-cd.md#review-changes-in-http-handlers).

### Review a file with duplicate paths or missing schemas {#review-a-file-with-duplicate-paths}

An `INVALID_CONTRACT` finding fails the gate. When the same file keeps failing, use `tessera_history` to find entries with `partial_hint_count`. This counts displayable leads across all pages. Pass the entry’s `head_commit` as `commit` to `tessera_review`.

For an empty range, the brief names the conflicting keywords. Check that at least one value of the declared type fits the combined limits. Include exclusive endpoints and `multipleOf` in that check.

For unresolved references and duplicate paths, look for two kinds of evidence.

- **Missing local schema**. For a simple unresolved `#/components/schemas/…` pointer used directly under `paths`, `unresolved_reference.side` identifies the failing baseline or candidate. Read `lines` in that revision to locate up to five literal references. `omitted` counts additional lines. Check the spelling and the schema definition there. The brief leaves out raw reference values.
- **Possible changes elsewhere**. Look for `partial_review`. Tessera can compare copies that exclude every occurrence of a duplicate path, or every path using the same unresolved pointer in either version (`reason: unresolved_schema`). It removes those paths from both copies and leaves your files untouched. If the remaining comparison fails, it returns no hints.

Use `partial_review.next_offset` to retrieve more than the first five hints. Repeat `tessera_review` with the original revision and freeze mode, the finding’s `id` as `finding_id` and the returned offset as `offset`. Continue while `next_offset` is present. Filtered coordinates stay hidden.

For example, a broken reference in billing could hide a new 128-character name limit on another endpoint. Search `tessera_context` for the hinted operation. For common string and array bounds, `suggested_test` gives adjacent sizes to compare locally. Here, try a 129-character name from the older client with 128 as a control.

Hints never count as confirmed breaks. Their absence gives no assurance of compatibility. Repair the contract and rerun the complete comparison before shipping.

### Check the next fix

Run `tessera repair -f text` in a Git checkout or call `tessera_repair` in a local MCP session. Both read the same tracked comparison as review. Neither edits the project or runs tests. The first three tasks include a source lead and a test to try. If the answer is long, request `limit: 1`. The gate and delta always cover all findings.

1. Check the baseline and gate. Follow the first `finding_id` into `tessera_review` with the same commit and freeze policy, and supply `review_id` as `expected_review`. Use a finding’s `watch_arguments` to test the operation with a control.
2. Exercise both orders. For `consumer_first`, keep the existing provider behavior while readers learn both shapes. For `provider_first`, first add support to the provider while preserving older clients. Test rollback too. These are proposed sequences. Confirm the deployed versions separately.
3. Change the code. Submit the returned `recheck_arguments` directly to `tessera_repair`. The session retains the two most recent distinct repair comparisons. It stores identifiers in memory. A new session requires a fresh comparison. Use the same baseline and policy.

Look for the operation in `watch_arguments.operation` or the task’s own `operation`. A shared warning can show several `example_operations`. Page through its review evidence to check the rest. Test search skips groups with no single operation.

If many blocked contracts reference the same sibling file, the short plan shows one example per revision and delta state. `other_blocked_contracts` counts the other files in that group. Check `unresolved_reference.side` and `lines` in the example. The full review and delta retain every finding, and a focused `finding_id` still works for each file. Resolving one reference can reveal further blockers.

To find existing tests, pass `{"tests":true}` to `tessera_repair` or run `tessera repair --tests -f text`. The optional search reads tracked Go, Python, JavaScript, TypeScript and conventional Java test files from the candidate revision. For an MCP reply with several tasks, each shows at most one candidate. Check `other_test_candidates`. Repeat the request with `tests: true`, the task's `finding_id` and the current `review_id` as `expected_review` for up to three sites and any selectors. Keep the same commit and freeze settings. A literal may belong to a fixture or a different service. Dynamic URLs and concrete IDs in place of path parameters can be missed.

Check each candidate’s `basis`. A JavaScript `suite_title` or `test_title` and a standalone `route_literal` can help locate tests. Within each file Tessera prefers a `method_call` such as `client.get("/books")` or an adjacent `method_and_path` pair. A Java `new Request` carries `role: request_constructor`. A recognized Mock Service Worker handler carries `role: mock_handler`. Neither establishes that a request ran. Read the assertion and run the test before claiming coverage.

For an OpenAPI response enum expansion, `tests: true` can also return
`base_decoder_candidates`. Open these locations at **`base_commit`**,
even if the same PR already regenerated the SDK. Follow `model_line` to
the old response class, `field_line` to the nested field and `enum_line`
to the permitted strings. Run the old reader on complete responses with
an old value and the new one. A passing producer test can coexist with
an old client that rejects the response.

This search requires a named JSON success response, the same model name,
the exact field path including arrays, and the same set of old strings.
It covers simple Pydantic classes and literal string enums in one Python
file. Generated types can be unused or shared across endpoints. Check
the actual client and its installed version independently. No caller or
release condition is inferred. The base search screens up to 8,192 Python
files outside recognized tests, 1 MiB each and 64 MiB total, and parses
up to 4 MiB of candidate files. Check `base_decoder_search.skipped_files`
and `other_base_decoders`. A focused request returns up to three matches.

For Python, `pytest_base_url` combines a request path with a FastAPI or Starlette test client's base URL. Inspect `fixture.file` at `client_line` and `prefix_line`. Supported prefixes include literal URLs and simple directory maps in local or inherited fixtures. A `pytest_template` matches a simple formatted segment such as `{book.id}` to one path parameter among the selected routes. Verify its actual value.

`asserted_status` gives an expected status from an equality check on the request result. `assertion_line` points to the new response enum literal in an assertion that names that result or a direct JSON binding. Check what the assertion means and whether the server can actually send the value on that operation. A generated model can reject a payload the server never emits.

Check `test_search` for skipped files. When there are more than 128 eligible files, a literal prefilter screens up to 8,192 files or 64 MiB to prioritize likely matches. The parser then reads up to 128 eligible files, 256 KiB each and 4 MiB total, and returns at most three sites per route. `screened_files` can overlap `scanned_files`. A screened file that was never parsed counts as skipped. The search also reads up to 64 ancestor `conftest.py` files within 2 MiB. Check `skipped_fixtures`. In a trusted checkout at the same revision, use a Go or pytest candidate’s `cwd` and `argv` as separate arguments without shell interpolation. Verify that the named test actually ran and asserted the affected behavior. Test matches never change the gate.

For a shell workflow, save a JSON snapshot outside the checkout. The first command can return a failing exit status and still write the complete comparison.

```sh
before=$(mktemp)
tessera repair --freeze --snapshot > "$before"
# After editing the tracked files
tessera repair --freeze --since "$before" -f text
```

Use the same `--base` for both calls. To compare two proposed commits, specify that base explicitly and change `--head`. When present, `tracking_key` keeps a new reader or call identifiable across line shifts. Other tasks use `finding_id`. A resolved finding means the scanner no longer reports it. A new coverage gap can hide a problem, so missing findings are counted as unverified when the current scan is incomplete. After an incomplete scan, newly visible findings are also unverified.

A `possible_read` can include a recognized method, a nullish fallback (`??`) or a destructuring default. A default applies to undefined values only. Optional chaining on a method receiver cannot protect a caller from a value of the wrong type. Synthetic fields illustrate the JSON shapes with invented values. Repeat the test with complete responses and assert what each reader actually receives.

### Check one operation

If `tessera_review` returns `findings[i].watch_arguments`, pass that object to `tessera_watch`. For deleted handlers the service and operation come from the baseline. A newly registered operation uses the candidate. Keep `spec_path` when present. It can distinguish two versions of the same API.

- Keep the entire object. For history it includes the selected `commit`. For a configured range it includes `expected_head` so a different target with the same base is rejected. Use the same session. A standalone `tessera_impact` trace has no review comparison to carry over.
- Compare `base_commit` and `head_commit` in both replies. Working files are read again on each request. A working-tree freeze can pin an older baseline after a new commit. To reproduce that range, start a session with the original `--base`.
- Several findings can concern one operation. Check each distinct set of arguments once per comparison. A missing `watch_arguments` means Tessera could not offer a single target for that finding. Inspect the evidence for shared types, other operations and coverage gaps.

You can also start with the producer and exact API key from `tessera_context` or the `watch_arguments` from `tessera_impact`. For example, an agent testing a change to a shopping cart might use this request.

```json
{
  "service": "cartservice",
  "operation": "hipstershop.CartService/EmptyCart",
  "control_operation": "hipstershop.CartService/GetCart",
  "mode": "breaking",
  "destination": "checkout"
}
```

The optional control tests whether the impact extends to an operation expected to stay unchanged. Only the target appears in `watch_file` and `notification_preview`. If a control changes, investigate shared schema or routing changes before claiming isolated impact.

Read `target.status`, `target.signal` and `target.reasons` together. For example, removing the RPC above can yield `changed` and `breaking_contract` with `GRPC_METHOD_REMOVED`. A `source_hint` warrants a test. It cannot establish a break. A `missing_registration` warrants checking the route in the running app. An `unchanged` target means the selected checks found no signal. Treat `incomplete` as unresolved.

Each check identifies which revision supplied its evidence, with up to five static call sites. Inspect `omitted_sites` and `unknown` when present. The baseline takes priority so a deletion can still name the original callers. Newly discovered operations can use candidate evidence. If a service exposes the same key in several contracts, pass the exact scanned `spec_path` to select the target. The tool withholds ambiguous callers. A control needs a unique key on the same producer.

The optional `commit` selects a pair from `tessera_history` in this session. By default the tool checks the configured Git comparison. Choose `breaking`, `any` (default), or `source` using the [watch policies](ci-cd.md#watch-an-operation). Without a destination the draft uses `preview`. Pick a team destination before adopting the rule. The tool never writes a file, registers a listener, reads webhook secrets or sends a notification.

For a quick check, read the recommended `next_action` and run the smallest relevant test. For a merge decision, follow with `tessera_review` to inspect the entire comparison. Check for affected operations outside the watch.

### Try it without an MCP client

Run this from a project directory. Each request is one line. Read `result.structuredContent` or parse the equivalent JSON in `result.content[0].text`. A protocol error or `isError` means the request failed. A successful call can report a breaking change.

```sh
tessera mcp --local . <<'EOF'
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"trial","version":"1"},"capabilities":{}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tessera_context","arguments":{"limit":2}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tessera_review","arguments":{}}}
EOF
```

## Read the brief

Start with `coverage.contracts_compared`. It counts contract files for
which both versions were compared, even if there were no differences.
`contracts` also counts additions, removals and invalid inputs. Inspect
`contracts_added`, `contracts_removed` and `invalid_contracts` to tell those
apart. With zero comparisons a passing gate can still report source checks.
Older clients may omit the count. Treat missing coverage as unknown.

`tessera review --format brief` returns the same versioned JSON as the local review tool for the same comparison. In `tessera explore`, choose **Review changes** and **Copy brief for agent**. The browser includes HTTP registration checks after you choose **Check HTTP routes**. Check `coverage.route_check` on a pasted brief.

| Status | What to do |
|---|---|
| `breaking` | Identify the incompatible operation or field. Confirm affected readers, migration order and owners. Check for any additional gaps. |
| `incomplete` | Inspect the missing comparison or caller evidence. Fix the input, choose a narrower scope, or request the specific information needed. |
| `needs_review` | Verify the advisory against the linked source. Test old payloads against new readers and new payloads against old readers. Assert decoded values. |
| `no_findings` | Check scope and coverage before reporting the result. If there were no tracked edits, inspect history or select the intended baseline. |

**Read `gate` independently.** It mirrors the CLI exit policy across the whole comparison. A Go JSON rename or a missing registration can warrant review even when the gate passes. `--fail-on-wire` is an opt-in CLI policy for Go JSON findings and gaps. A missing caller is inconclusive. Static evidence cannot establish which versions run in production.

A finding includes a rule, finding ID, summary, suggested action and up to three initial evidence items. A `response` links a decoder to a request. A `handler` places a decoder inside a registered function. Verify it reads the request body. Locations for `call`, `registration` and `decode` refer to the base. `target` refers to the candidate. Use `other_evidence` to decide whether to retrieve more. Use the full `tessera review --routes -f json` for raw diagnostics and all findings.

If a history summary names a changed JSON key, pass its `example.finding_id` and `head_commit` as `finding_id` and `commit` to `tessera_review`. The detailed review can rank a decoder above the first declaration while keeping the same finding ID.

A new optional key can still fail during rollout. For `JSON_STRICT_ADDITION`, look up `strict_at` in the base revision and follow the same Go decoder to `decode`. If `helper` is present, `decode` marks the typed call and `helper` marks the actual decode inside a local helper. Check what the caller sends. A call to the route alone gives no evidence that the new key is present.

In the [shipping exercise](../getting-started/express.md), the same
field reaches two readers. The old label handler returns 400 and gets
an advisory. The old quote handler returns 200 with the wrong delivery
time. Use the operation list to find the second test.

Send the complete new message to the old reader twice, first omitting the key and then setting a nonzero value. Assert both the returned error and the resulting value. Try the previous message with the new reader too. The synthetic `strict_unknown_key` example checks one key with Go’s standard decoder. Verify the application’s handling of errors before deciding rollout order.

History checks strict readers in the changed Go package. Replay the pair with `tessera_review` to search importing packages. The check follows a straight-line `DisallowUnknownFields` call before the first decode and up to one local forwarding helper. Conditional settings, other JSON libraries and dynamic type selection can escape detection. These findings are advisory by default. Freeze mode and `--fail-on-wire` stop for review.

A Go struct can embed a type from another package and add its own fields. Tessera can compare those direct fields when both revisions embed the same simple struct from the same tracked module. For example, if `Order` embeds `model.Page`, changing `Order.ID` from `id` to `number` is a potential rename when `Page` supplies neither key. The defining file must be unchanged, with no conflicting keys, competing embeddings or custom codecs in either package. Tessera checks tracked siblings for methods. Test the actual reader even when the inferred keys look compatible.

For a generic page such as `Results[T]` with an embedded `model.Page`,
Tessera compares direct metadata keys if the type parameters and fields
using them stay the same. Try the next page token with an actual client.
The first page may decode successfully while a lost token silently ends
iteration. Check each concrete payload separately. For example, Go writes
`[]byte` as a base64 string and `[]int` as an array.

For a `GO_JSON_GAP` with `custom_codec` evidence, inspect the method at `base` and `target`. A changed Go JSON or text method can alter the wire format even when all tags stay the same. Tessera lists edited methods first and flags ambiguous declarations. It compares the methods directly on tagged models, including local alias receivers. Changes confined to helpers or dependencies can escape this check. Exercise the full request in both rollout orders and assert decoded values. A successful HTTP status can hide a zero value.

A `removed_json_tag` on a coverage gap points to a previously declared JSON key and its Go field in the base revision. Inspect the embedded types and custom methods before treating it as a removal. They can still supply the same key. This evidence leaves the comparison incomplete and does not generate a synthetic field test.

With route scanning enabled, look for `embedded` on the removed tag. Start at `embedding` on the updated struct and follow `declaration` to the matching tag. Both locations refer to the tracked target. For example, an old `Book.Title` tag can reappear on `details.Info.Title` after `Book` embeds `*details.Info`. Test a populated pointer and a nil pointer with the previous reader. Confirm whether the field is promoted and what value the client receives.

This lookup follows one anonymous imported field into the same Go module. It checks up to eight imports and 32 MiB of package source. It skips competing embeddings, named nesting, ambiguous matches and custom codecs. Missing evidence cannot prove that a field disappeared.

For a multiline JavaScript or TypeScript request, `location` marks the call. An optional `url_line` points to a separate URL literal in the same file. Pass either line to `tessera_preflight`. The literal and its query values stay out of the report.

For a Go request type, check `handler_decode` in the impact result. Follow `location` to the decoder and `strict_at` to the unknown-field setting when present. An `input` of `body` means the reader uses the request’s body directly. For `buffered_body`, inspect `body_read` to see where the bytes were read. For `helper`, start at `call` and follow the request and destination arguments into the local function. For `wrapper`, verify the wrapper actually returns the request data. A missing `strict_at` leaves the reader’s policy unknown.

The lookup can find unexported request structs when the type declaration and decoder are unambiguous. Check a neighboring operation as a control. Compare head locations in impact with base locations in review, especially when edits moved the handler.

When an HTTP handler encodes the first result of an imported Go function, a `wire_type` match on the struct or a `wire_result` match on the function signature can include `http_result`. Follow `result` to the signature, `call` to the assignment, and `encode` to the JSON writer. Check which callers depend on the field and try an unaffected operation. These lines identify one possible response. They cannot tell you which code path ran or which fields a client read.

A `wire_codec` match connects a method on an exported Go struct to operations that reference its type. Check the exact handler and call sites. A `type_reference` on the gap points to a candidate registration. A watch can report `incomplete` when this link crosses Go packages. The link cannot establish that the method runs for a particular payload or build variant.

A source call establishes the operation only. For response field changes, read `evidence[].field_usage`. The value `declared` requires an exact `used_fields` entry for that consumer, producer and operation in the base revision’s `tessera.yaml`. Otherwise the read remains `unverified`. Check the reader and test it against a response without the field. Neither label changes the contract verdict.

When asking a human for a decision, lead with the most consequential verified issue, its consumer, one source reference and the smallest useful next check. Include unknowns that could change that decision. Keep routine findings available for follow-up.

## Connect a shared Tessera server

A server with published contracts, consumer declarations and optional traces answers questions a checkout cannot. Use an HTTP JSON-RPC client with `POST /mcp` and a read-scoped API key when authentication is enabled. For a local exercise, start `tessera demo` and use its printed loopback address.

```sh
curl -sS http://127.0.0.1:9440/mcp -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_inspect_service","arguments":{"service":"orders-api","section":"summary"}}}'
```

The same server tools are available over stdio with `tessera mcp --db sqlite:///absolute/path/to/tessera.db`. Without `--local` or `--db`, the process uses `DATABASE_URL` or `sqlite://./tessera.db`. Opening the store can create a database and run migrations. Prefer the server endpoint for a shared deployment. An empty database has no imported topology.

### Available MCP tools

| Tool | Use |
|---|---|
| `tessera_service_map` | Start with `section: "services"` for IDs and caller counts. Switch to `section: "edges"` for links from consumer to producer. |
| `tessera_inspect_service` | Start with `service` and `section: "summary"` for consumers and evidence counts. Omit `section` for a combined view with sample operations. |
| `tessera_preview_operation` | Compare who would need to review a breaking or compatible edit to one active operation. Use the exact `operation` key and `interface_id`. |
| `tessera_blast_radius` | Pass `service` and optionally `operation`. Use `max_depth: 1` for direct consumers. Later hops indicate possible propagation. |
| `tessera_check_contract` | Dry-run one `service`, `interface_name`, `protocol` and complete `raw_spec`. Use `openapi`, `grpc` or `graphql`. For edits, pass `require_baseline: true` and the inspection's `active_contract_id` as `expected_contract_id`. Reinspect on `CHECK_STALE`. |
| `tessera_drift_report` | Compare observations with expectations across the fleet or one `service`. Check instrumentation coverage before acting on inactivity. |
| `tessera_pending_changesets` | Start with `summary_only: true`. For one `service`, set `include_consumer: true` to include proposals where it is downstream. |
| `tessera_release` | Explain a publication by `contract_id` or `changeset_id`. Pass `phase: "proposed"` with a ChangeSet ID for its original snapshot. Use `receipt_id` to replay a specific record. |
| `tessera_get_changeset` | Pass `changeset_id` and `action_only: true` for the current question and verification step. Omit the flag to inspect responses, migration steps and conflicts. |

### Find the right service

```json
{"section":"services","kind":"service","environment":"production"}
```

Start with the six highest ranked entries. Services with more callers
linked to named operations come first. `consumer_count` includes general
service links, while `operation_callers` counts consumers linked to at
least one named operation. All neighbor counts reflect the selected graph.
Remove `kind` to include queues, databases and external services. Set
`service` to focus on that service and its direct neighbors.

Use the same filters and copy `map_id` to `expected_map` when switching
sections. Follow `next_arguments` for the next page. Start again on
`MAP_CHANGED`. The pin tracks the returned topology, independent of traffic
volume. Omit `section` for the combined map.

Each edge counts a distinct operation key once, even with several sources.
The first three `scoped_samples` preserve interface IDs and flag unscoped
evidence. A declared wildcard covers every operation in its scope. A
`service_only` edge carries no operation identity. Check the exact
interface and operation before judging the impact of an edit.

### Inspect one dependency at a time

Use the `service_id` from the summary as `service` and copy `inspection_id` to
`expected_inspection` on follow-ups. Each section returns eight items by
default. Follow `next_arguments` unchanged until it disappears. Restart from
the summary on `INSPECTION_CHANGED`. The pin covers the producer, baselines,
dependency records and rules. Live call counts can move between pages.

| Section | What to check |
|---|---|
| `summary` | Counts by source and distinct consumers, with those holding release conditions first. A single caller can have several links. |
| `agreements` | Find active operations with known callers and missing declarations or conditions. Narrow by `consumer_id`, `interface_id` or `operation_filter`. |
| `interfaces` | Active contract ID and compatibility mode per interface. Missing baselines limit what a comparison can establish. |
| `operations` | Narrow by `interface_id` and optional `operation_filter` substring. Preserve both interface ID and exact key. |
| `dependencies` | Narrow by `consumer_id` or `operation_filter`. Check status, source, site and declared fields. Unknown operations and wildcards stay visible under filtering. |
| `conditions` | Check every rule for an `interface_id` or `consumer_id`. A rule on a different operation can cover the entire interface. |
| `fields` | Use the declaration's `dependency_id` to read all declared fields when `omitted_fields` is positive. |

For example, start with a single link from the service inventory.

```json
{"service":"orders-api","section":"agreements","limit":1}
```

Compare `operations_with_callers` with `active_operations`. Two clients of
one operation give two `specific_links` and one covered operation. A client
seen in code and traces still counts once. The service totals include all
active interfaces even when filters narrow the page. Each item gives the
number of distinct callers for its operation. Undeclared links come first,
then declarations lacking a condition. Within each group the most shared
operations come first. Follow `next_arguments` to see more.

Ambiguous matches, wildcards and missing keys stay out of the specific
links. Check `dependencies` for these rows and `conditions` for broader
rules. A condition recorded here may have a trigger that does not apply to
your edit. Use `tessera_preview_operation` for a proposed edit and
`tessera_release` for a particular transition. Missing callers can reflect
missing coverage.

A declared `*` covers all operations in scope. A static link with no operation
only identifies the service. An observed link reports the resolved contract
key when available and omits the original span path. A `declaration_id` links
an observation to the declaration that covers it. None of these links alone
proves a client read a field or approved a proposal.

Shared MCP map, inspection, blast radius and drift results use active
contract keys for observed calls. When a span cannot be resolved to one
key, look for `*` on an observed link or a missing operation in a detail
row. Check the original observation in a trusted environment. Tessera
keeps the traffic and caller evidence, including shadow operation counts.
These responses cannot identify which customer made a request.

For a new interface-wide review, an unmatched observation produces a
usage check tied to its `unresolved_dependency_id`. Replacing that link
requires review even if the number of calls stays the same. These display
rules leave persisted telemetry and earlier review records intact. Older
proposals may still contain observed paths. Check those records before
sharing them.

### Preview a change before editing

Suppose you plan to remove `currency` from an order response. Start with
the exact key from `tessera_inspect_service` and run `tessera_preview_operation`.

```json
{"service":"orders-api","operation":"GET /orders/{id}","section":"response_fields"}
```

Confirm the path appears in the active OpenAPI field list. Keep the returned
`interface_id` and pass `active_contract_id` as `expected_contract_id`. Ask
about that exact `response_field`, or omit it to model an operation removal.
An empty catalog cannot establish that no clients read a field.

```json
{"service":"orders-api","operation":"GET /orders/{id}","response_field":"currency"}
```

Compare `active_specific_callers` with `reviews_if_breaking`. A consumer can
require review because of a wildcard or a condition on the interface.
Stale links, unverified dependencies and observations with no calls also
stay outside the active count. Check `verify_usage` before relying on a site.

The first page compares two scenarios using the server's review logic.

- `if_breaking` includes possible callers, except when a valid declaration
  rules out the field. An imprecise service link may require a usage check.
  Read `scope`. Only `operation` ties that consumer to a specific key.
  `possible_operation` signals ambiguity. `service_only` signals an unknown
  operation. `declared_wildcard` covers the full declared scope.
- `if_compatible` identifies consumers whose release conditions would
  still apply. Inspect `section: "conditions"` to find signed checks and
  rules covering the entire interface. Such a consumer might never call
  this operation. Look for `condition_only`.
- `section: "evidence"` shows links for the selected operation, including
  exclusions. Check `match` for ambiguous routes and wildcards. Server and
  client counts can overlap. Keep anonymous traffic separate.
- `observed` can come from a client naming its peer. `trace_linked` means
  at least one server span for this operation matched that client's span
  in the same trace. If `server_calls` is 20 and `linked_server_spans` is
  3, the remaining 17 `unconfirmed_server_spans` still need investigation.
  Check trace propagation and sampling before looking for new consumers.
  A link cannot establish which fields a client reads or who authorized it.

Copy `preview_id` into `expected_preview` when switching sections for the
same scenario. Follow `next_arguments` for more rows. Restart after
`PREVIEW_CHANGED`. A preview assumes the edit affects only this operation.
It cannot classify the real diff, approve publication or exclude changes
to other operations through shared schemas. Run `tessera_check_contract`
with the complete proposed contract and the pinned baseline before deciding.

For a dry run, add `include_evidence: true` to `tessera_check_contract` for up to ten decision rows. Check `omitted_rows`. For recorded decisions, start with `tessera_release`. It pages through five rows at a time. Filter evidence with exact `operation`, `interface_id` or `consumer_id`. Switch `section` to `obligations` for approvals, `interfaces` for versions and source hashes, or `coverage_gaps` for unmatched traffic on broken operations. Only `obligations` also accepts a consumer filter. Replay `next_arguments` unchanged to keep the receipt ID and digest pinned. The `required` and `unmet` counts always cover the entire decision, even on an empty filtered page.

A proposal records the initial state. Use `tessera_get_changeset` for current work. A historical approval cannot authorize a later change. Preserve `overridden` as an override and distinguish recorded approvals without credentials. Multiple evidence rows can refer to the same call. Never sum them or identify callers from anonymous server traffic. [How to read release evidence](../concepts/changesets.md#release-evidence)

Before rollout, call `tessera_release` with `{"section":"current","contract_id":"CONTRACT_ID","expected_sha256":"RECEIPT_SHA256"}`. Supply the exact saved digest if available. This checks the whole publication, including sibling versions and current consumer obligations. Inspect `holds` and follow `next_arguments`. If the status changes between pages, restart from the beginning. Each consumer hold may show one example. When `reassessed` is false, the live impact counts are unavailable. A clear snapshot cannot authorize deployment. Use [the deploy job's independent checks](ci-cd.md#recheck-the-registry-at-rollout).

If the protected [deployment policy](ci-cd.md#pin-a-deployment-policy)
has `agreements`, pass that array as `require_agreements` on `current` or
`rollout`. This checks even operations untouched by the change. Confirm
`checked_agreements` equals the number you sent. An omitted count means
the tool did not confirm the pins. On `AGREEMENT_CHANGED`, call
`tessera_inspect_service` with the producer ID, `section: "terms"` and the
reported `dependency_id`. Keep the approved digest unchanged until the
consumer reviews the difference. An unavailable declaration also blocks
the check. The protected job must repeat the check before deployment.

For this check, supply `"from_contract_ids":["DEPLOYED_ID"]` from the last successful deployment for each changed interface and `"initial_interfaces":["NAME"]` for each first publication. Omit unused arrays. Cover the entire publication once. If `deployment_baselines_checked` is false, the result only describes registry state. On `RELEASE_BASELINE_MISMATCH`, stop and compare the actual deployed version with the target. Never substitute the candidate's recorded baseline to make a check pass.

Check `caller_changes` in `section: "current"` or on the first page of `section: "rollout"`. A compatible change may have a new caller even when no approval is outstanding. `new_links` counts specific consumer, interface and operation combinations. `increased_unconfirmed` counts operations with more unpaired server spans. Use the deploy job's [caller freeze](ci-cd.md#hold-for-callers-discovered-after-review) to enforce those checks.

For the full list, use `section: "callers"` with `contract_id`, `expected_sha256` and the same deployment baselines. Tessera selects the direct review if one exists. Check `proposal` and `review_sha256` before using its results. Each `new_link` names the consumer and operation. `unconfirmed_increased` compares server counts on one operation. `missing_span_split` means the receipt lacks comparable counts. Follow `next_arguments` unchanged and restart after `CALLER_COMPARISON_CHANGED`. An empty page cannot establish that a rollout was approved.

#### Find callers without a condition

Use `tessera_release` with `section: "agreements"`, `contract_id`, `expected_sha256` and the actual deployment baselines. This includes existing active links as well as new ones for operations in scope. Check the least protected links first.

1. A missing `declaration_id` means the registry found no matching active declaration on that specific link. Check the evidence in `sources` and confirm usage with the consumer.
2. A declaration without a `condition_id` records a dependency. A compatible change can proceed without this consumer's approval under the default policy.
3. A `condition_id` identifies an applicable requirement. Check the live review for its outcome. The same consumer's condition on a different link cannot fill this gap.

`trace_linked` indicates a confirmed server span. Multiple sources for one link count once. Missing instrumentation, unknown operations and ambiguous routes can leave consumers outside this list. Follow `next_arguments` to page through links. Use `release gate --require-caller-conditions` for enforcement.

#### Diagnose a skipped release

Suppose production runs A, the registry published B without a field, and C
only adds an optional field. A check of B → C misses what the consumer
loses in A → C. After a baseline mismatch, pass the same pins to
`tessera_release` with `section: "transition"`.

```json
{"section":"transition","contract_id":"C_ID","from_contract_ids":["A_ID"],"expected_sha256":"C_RECEIPT_SHA256"}
```

Compare `from_contract_id` with `reviewed_from_contract_id` on each
interface. Inspect `findings`, `consumers`, `coverage_gaps` and
`evidence.rows`. Each list is paged at the same offset. Counts cover
the whole comparison. Follow `next_arguments` unchanged. Restart at
the first page if the evidence changes. Only interfaces published
together are compared. The comparison uses today's dependency records
and the supplied deployment IDs. It cannot recover unrecorded clients
or establish which builds are running.

Keep the release on hold when the baselines differ, even with zero
breaks. `publication_decision` records the earlier decision.
`blocking_consumers` counts consumers whose review the direct step
would require. This diagnostic grants no approval and never changes
the receipt or the deployment gate.

For an active publication the producer can [open a separate rollout
review](ci-cd.md#review-a-direct-rollout) for the same bytes. Give the
producer the proposed step, evidence and `scope_sha256` from the preview.
After a review opens, check its decisions with the same deployment pins.

```json
{"section":"rollout","contract_id":"C_ID","from_contract_ids":["A_ID"],"expected_sha256":"C_RECEIPT_SHA256"}
```

Inspect `scope_current`, `outstanding` and each consumer's response.
If scope changed, repeat the preview. Follow `next_arguments` for the
remaining decisions. Distinguish the immutable proposal checksum used for
signing from `review_sha256`, which also covers the latest responses.
Even a complete set of decisions requires a live gate with independent
deployment pins. MCP cannot grant approval.

If `next_action.signed_check` is present, retain the exact consumer ID, `proposal` reference, `previous_response_id` and `verification_keys`. Check scope and identify the consumer tests. For `verify_signed_check`, collect the signed outputs from the consumer's test job. The owner can [verify them offline](ci-cd.md#require-signed-consumer-checks) before deciding. Never put private keys in tool arguments or messages. A signed assertion says what the signer reported. It cannot establish the adequacy of the tests or grant approval.

### Which deployed builds lack a signed check?

Take the producer baselines and **all** active commits for one consumer
from the deployment system. Include both revisions during a rolling update.
Ask `tessera_release` for up to 32 distinct full Git hashes per call.

```json
{
  "section": "readers",
  "contract_id": "C_ID",
  "from_contract_ids": ["A_ID"],
  "consumer_id": "CHECKOUT_ID",
  "consumer_commits": [
    "1111111111111111111111111111111111111111",
    "2222222222222222222222222222222222222222"
  ]
}
```

Check `status` first. For `missing_commits`, compare each build's
`signed_checks` with `required_checks`. Each distinct required public key
must cover each commit. `example_missing_key` identifies one job to check.
An absent commit means the result is unknown. A block, pending response,
stale review or held publication gets no credit. An unsigned approval or
absence of an obligation gives no build evidence.

For a rebuilt API, pass `producer_artifacts` alongside or in place of
`consumer_commits`. Use the entire set from the deployment inventory,
such as `["api=sha256:1111111111111111111111111111111111111111111111111111111111111111"]`.
Every required signer must list that exact set. If `status` is
`artifact_mismatch` or `missing_commits`, compare
`producer_artifacts.matching_checks` to `required_checks`. The first
mismatch can include `example_missing` and `example_unexpected`.
Use [independent artifact pins](ci-cd.md#check-the-tested-producer-artifacts)
in the deployment job. A digest supplied by the report itself is not an
independent check.

These counts reflect the signed claims. MCP cannot inspect the consumer’s
local report. To check for a distinct passing test per deployed build,
verify the original report with [`--junit-per-commit`](ci-cd.md#require-a-passing-case-per-deployed-build)
and independently supplied consumer commit pins.

Once a rollout review opens, this lookup uses its latest decisions. The
`obligations` section always describes the original receipt. To detect
a change between calls, pin `expected_sha256` to the publication digest
and `expected_status` to the rollout's `review_sha256` or `"none"` if
there should be no rollout review.

`all_recorded` applies only to the supplied builds and the keys in the
registry. Other consumers can still block deployment. Independently
[check keys, reports and deployed versions](ci-cd.md#check-the-consumer-versions-in-production)
in the deployment gate.

### Keep proposal bodies out of routine checks

Contract checks and both ChangeSet tools now default to `compact: true`.
They return an empty `raw_spec` while preserving the diff, requirements
and migration steps. Clients that read the original text must pass
`compact: false` on a full response. The check still takes a complete
candidate as input.

For a smaller `tessera_check_contract` response, pass `summary_only: true`.

When a route disappears, check `breaking_coverage` even if `safe_to_ship` is true.
A caller on another operation can leave a breaking edit without a reviewer.
Set `require_breaking_callers: true` to hold the dry run for any operation
without a specific active link or any unscoped break. `requires_proposal`
still reports the registry's decision. A missing caller can require more
investigation even when there is nobody to ask for approval.

For a published version, request `tessera_release` with `section: "missing_callers"`,
the contract ID and the actual deployment baselines. Follow `next_arguments`.
Each row identifies a breaking operation without a specific link or a finding
without a resolved operation. A declared wildcard can trigger review across
the interface while leaving this list unchanged. Use
`release gate --require-breaking-callers` to enforce the same coverage at
deployment time. A single known caller cannot establish complete coverage.
To require traffic as well, set `require_breaking_traces: true` on
`tessera_check_contract`. Compare `breaking_coverage.trace_linked_operations`
with `operations`. Each operation needs a linked OTLP client and server
span. Inspect `trace_example` for the first gap. For a published version,
use the same release arguments with
`section: "missing_traces"`. Look at `trace_gap` to choose a next step.
The [trace exercise](otel-setup.md#see-the-difference-in-one-command)
shows the same removal with a declaration, a server span, a mismatched
client and a delayed parent.

| Gap | What to check |
| --- | --- |
| `no_server_span` | Verify instrumentation, routing and the service name in the producer export. |
| `ambiguous_route` | Compare matching templates and interfaces before attributing the request. |
| `no_linked_caller` | Check client export and parent propagation across the call. |
| `unknown_scope` | Inspect the finding and determine which operations it changes. |
| `unknown_trace_time` | Obtain a matched request with a reported server end time. Legacy links may lack timestamps. |
| `stale_trace` | Compare `last_linked_at` with the release window. Verify traffic on that operation. |
| `future_trace_time` | Check clock synchronization between the collector, registry and gate. |

Pass `max_breaking_trace_age: "24h"` on the dry run or the
`missing_traces` section to request a time window. Follow
`next_arguments` exactly. If the evidence changes or a trace expires,
restart from page one. Use the same duration with
`release gate --max-breaking-trace-age 24h`. A later `last_seen_at` can
come from a peer hint and cannot refresh a linked timestamp.

Use `release gate --require-breaking-traces` to repeat this check at
deployment. One pair is enough. Confirm the affected consumer, builds and
payload in a separate test. Telemetry alone cannot establish those facts.

Read `interfaces` for every baseline ID and candidate SHA-256. The first
five findings prioritize breaks. The first five consumers prioritize
blockers and signed conditions. With `include_evidence: true` the evidence
sample also stops at five. Check `omitted_findings`, `omitted_consumers` and
`evidence.omitted_rows`. Repeat without `summary_only` for details and
compare `check_token` to ensure the decision still matches. To keep a
large local file out of the conversation, use [`tessera check -f brief`](ci-cd.md#publish-the-exact-reviewed-change)
from the checkout. Both checks upload the full candidate to the server.
For one tracked spec, pass the preflight's `base_commit` and `head_commit`
to [`check --base … --head …`](ci-cd.md#carry-a-git-comparison-into-the-registry).
The CLI compares `baseline_source_sha256` with the Git base and reads the
candidate at the selected commit. A different active source means the
local review and server decision cover different inputs. Resolve the
discrepancy before submitting.

For pending work, request `summary_only: true` and follow `next_arguments`
unchanged. Each page returns eight headers by default. The cursor works
even when the previous item has since closed. Restart at the first page
to see newer proposals. Read `tessera_get_changeset` with `changeset_id`
and `action_only: true` for the current decision. Without `summary_only`,
the pending tool returns a list with `limit` and `offset` pagination.

Use an exact service ID, or add `environment` when a name is ambiguous. Check `missing_baselines`, `coverage_gaps`, affected services and policy together before reporting `safe_to_ship`. An explicit consumer release condition can require approval even for a compatible edit. Read `requires_proposal` and `affected_services[].requirements` before advising a release. These tools inspect and simulate. Publication and approvals use the [review workflow](../concepts/changesets.md).


### Decide whether a person needs to act

Read `next_action.attention` on a shared review. The coordinator rechecks baselines, current consumers and responses before choosing the next action.

- `mechanical` means the agent can gather evidence. For example, inspect a changed baseline or verify an inferred caller. A rebase preview can still reveal an overlap that needs judgment.
- `owner_judgment` names a decision for the responsible service. Bring the owner the question, verification result and `path` to the review. The first step is a starting point. Inspect all migration steps before responding.
- `none` means the review is closed. No decision is requested.

A stale proposal takes precedence over its historical consumer list. An approved consumer drops out of the outstanding list. Re-read the review if the evidence changes. The action is advisory and never grants permission to mutate state.
