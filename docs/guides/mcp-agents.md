# MCP for AI Agents

Give your coding agent (Claude Code, Cursor, Antigravity, Codex, etc.) direct access to Tessera so it can answer **"If I change this field or route, who could break?"** before editing code, verify the diff afterward, and hand you a concise review with source evidence.

Tessera runs MCP in two modes:

- **Local mode (`stdio`)** — Runs offline against a Git checkout or multi-repo workspace. No database, server, or running app required.
- **Shared registry mode (`POST /mcp`)** — Connects to a persistent Tessera server for cross-repo consumers, live OpenTelemetry traffic, pending ChangeSets, and release receipts.

Every MCP tool is strictly read-only. Agents can trace calls, dry-run checks, and gather evidence, but cannot approve ChangeSets, publish contracts, or send notifications.

---

## 1. Quick Setup (Local Mode)

[Install Tessera](../getting-started/installation.md) once on the machine running your agent, then generate the client configuration:

=== "Per-Project Checkout (Recommended)"

    Run this inside the repository you want the agent to inspect:

    ```sh
    tessera mcp --local . --print-config
    ```

    This prints a ready-to-paste JSON block with absolute paths:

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

=== "Auto-Follow Each Git Repo"

    If your client launches a fresh stdio MCP process inside each project directory, configure one user-wide entry:

    ```sh
    tessera mcp --git-root --print-config
    ```

    Tessera resolves the enclosing Git worktree once at startup. Restart the MCP connection when switching repositories.

=== "Docker (No Host Binary)"

    Wrap local MCP in a read-only Docker container:

    ```sh
    tessera mcp --local . --print-config --docker tessera:local
    ```

    Add `"-e", "TESSERA_API_KEY"` before the image name if also passing `--server` to an authenticated server. On macOS/Windows Docker Desktop, point `--server` at `http://host.docker.internal:<port>`.

Merge the `tessera` entry into your client's `mcpServers` settings (or copy `command` and `args` into its stdio settings), restart the client, and verify `tessera_preflight` appears in the tool list.

> **Tip:** Run `tessera init . --agents` inside any repository to inspect the repo, print the MCP config, and optionally add Tessera workflow instructions to `AGENTS.md` or `CLAUDE.md`.

### Pinning Revisions & Multi-Repo Workspaces

- **Pin a fixed Git comparison**: Add `"--base", "origin/main", "--head", "HEAD"` to `args` (explicit revisions are resolved at startup). Without `--head`, Tessera rereads working files on each call and tracks local `HEAD`.
- **Trace across separate repositories or specs**: Repeat `--local` for each directory or standalone API file, or save a [`tessera-workspace.yaml`](../getting-started/configuration.md#tessera-workspaceyaml-multi-repo-workspace) and pass `--workspace ./tessera-workspace.yaml --print-config`.
  ```sh
  tessera mcp --local testdata/storefront --local testdata/specs/catalog.yaml --print-config
  ```
  Multi-input workspaces enable `tessera_preflight`, `tessera_context`, `tessera_impact`, and `tessera_plan`. Start a single-repo session for Git comparisons (`tessera_review`, `tessera_history`, `tessera_watch`).
- **Enrich local traces with cross-repo server consumers (optional, read-only)**: Add `--server https://tessera.internal --environment production` (with `TESSERA_API_KEY` set in the MCP client environment). Lookups are read-only (`GET`), fail open if unreachable, and label each consumer by provenance (`local_static`, `server_declared`, `server_observed`, `server_static`).

---

## 2. Recommended Agent Workflow

Try asking your agent:

> Trace this request from the caller to the handler. Which fields does the client actually use? Show me one failing input, one unaffected control operation, and anything the static scan couldn't verify.

### The 5-Step Tool Sequence

1. **Start with `tessera_preflight`** — Pass a `file` and optional `line` (or up to 8 `locations` for a caller, handler, and unaffected control in one scan) to combine impact tracing with any matching diff findings and ready-to-use `watch_targets`. Omit `file` to review tracked edits (or inspect recent breaking commits on a clean checkout).
2. **Plan before editing with `tessera_plan`** — Ask for callers, possible field reads, server conditions (if connected), and candidate tests for a planned change (`remove_operation`, `rename_response_field`, `require_request_field`, `change_message_field`, etc.).
3. **Drill down with `tessera_impact` or `tessera_context`** —
   - Use `tessera_impact` on a file/line to trace handlers, contracts, and JS/TS/Go/Python field reads.
   - Use `tessera_context` to search operations, find undocumented HTTP routes (`{"route_coverage":"unmatched","caller_check":"present"}`), trace SQL column lineage (`{"relation":"orders","column":"status"}`), or compare grouped HTTP request logs against local registrations.
4. **Verify after editing with `tessera_review` and `tessera_repair`** —
   - `tessera_review` returns a paged JSON brief (`gate`, `status`, `coverage`, `breaking_rules`, `unknowns`). Pass a finding's `id` as `finding_id` to page through callers and evidence.
   - `tessera_repair` ranks fixes, suggests rollout order (`consumer_first`, `provider_first`, `staged`), finds candidate tests (`{"tests":true}`), and compares remaining work after edits (`recheck_arguments`).
5. **Isolate one operation with `tessera_watch`** — Pass `watch_targets[i]` from preflight (plus an unaffected `control_operation` on the same producer) to confirm the change stays scoped and generate a `tessera-watches.json` preview.

For full parameter schemas across all 8 local tools and 9 shared tools, see the [MCP Tools Reference](../reference/mcp-tools.md).

---

## 3. Reading the Review Brief

`tessera_review` and `tessera review -f brief` produce the same versioned JSON brief. Always check **`gate`**, **`status`**, and **`coverage`** together:

| Status | Meaning & Next Step |
|---|---|
| `breaking` | Confirmed compatibility break. Check affected readers, rollout order, and owners. |
| `incomplete` | Invalid contract, missing reference, or scan gap. Repair the input and rerun before judging compatibility. |
| `needs_review` | Advisory finding (e.g., Go JSON rename, `JSON_STRICT_ADDITION`, missing HTTP route, SQL migration risk). Test both rollout orders with complete payloads. |
| `no_findings` | No issues detected in the compared scope. Verify `coverage.contracts_compared` and the Git baseline before concluding it is safe. |

> **Important:** A passing `gate` can still carry `needs_review` advisories or `coverage.contracts_compared: 0` (for example, when only handler code changed). Use `freeze: true` (or `--freeze` / `--fail-on-wire`) when you want advisories and missing registrations to fail the gate.

### Using Preflight & Repair From a Shell

Agents with shell access get the exact same JSON reports without an MCP client:

```sh
# Trace a caller, handler, and unaffected control together
tessera preflight -f text services/storefront/client.ts:4 services/catalog/main.py:4 services/catalog/main.py:8

# Prioritize fixes and track progress after editing
before=$(mktemp)
tessera repair --freeze --snapshot > "$before"
# ...edit tracked files...
tessera repair --freeze --since "$before" -f text
```

To test stdio MCP directly without a client:

```sh
tessera mcp --local . <<'EOF'
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"trial","version":"1"},"capabilities":{}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{}}}
EOF
```

---

## 4. Connect a Shared Tessera Server

When teams run a persistent Tessera server (`tessera serve`), connect your MCP client to `POST /mcp` with a `read`-scoped API key (`X-API-Key` or `Authorization: Bearer`) when `AUTH_DISABLED=false`:

```sh
curl -sS http://127.0.0.1:9440/mcp \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_inspect_service","arguments":{"service":"orders-api","section":"summary"}}}'
```

*(You can also run the shared tools over stdio against a local database with `tessera mcp --db sqlite:///abs/path/to/tessera.db`, though `POST /mcp` is recommended for shared deployments.)*

### Common Shared-Registry Flows

- **Inspect a service & its consumers**: Start with `tessera_service_map` (`section: "services"`), then `tessera_inspect_service` (`section: "summary"`, `"agreements"`, `"conditions"`, or `"terms"`).
- **Preview an operation edit**: Call `tessera_preview_operation` with `service`, `operation`, and optional `response_field` to compare `if_breaking` vs. `if_compatible` reviewers, then run `tessera_check_contract` with the complete candidate spec and `expected_contract_id`.
- **Check what a team owes**: Call `tessera_pending_changesets` with `consumer_id` and `summary_only: true`, then pass the returned `review_arguments` with `action_only: true` to `tessera_get_changeset`. Check `next_action.attention`:
  - `mechanical` — the agent can gather missing evidence or inspect a stale baseline.
  - `owner_judgment` — surface the specific question, evidence, and UI link to the owning team.
  - `none` — the review is already closed.
- **Inspect a release before rollout**: Call `tessera_release` with `contract_id`, `expected_sha256`, `from_contract_ids`, and `section: "current"` (or `"transition"`, `"rollout"`, `"readers"`, `"missing_callers"`, `"missing_traces"`).

---

## 5. Measure Local MCP Usage (Optional)

Track local stdio tool latency, outcomes, and explicit ratings without uploading any repo data:

```sh
# Enable recording in your stdio MCP config
tessera mcp --git-root --record-usage --print-config

# Inspect summaries, rate a call (useful|incorrect|missed|unclear), or export offline HTML
tessera usage --days 7 --recent 10
tessera usage rate <CALL_ID> useful
tessera usage --days 7 --format html > usage.html
tessera usage clear --yes
```

Usage data is stored locally in `<user-config-dir>/tessera-usage/calls.sqlite` (pruned after 30 days or 10,000 calls) and excludes repo names, file paths, commit SHAs, prompts, and response payloads.

---

## Related Documentation

- [MCP Tools Reference](../reference/mcp-tools.md) — Complete parameter and section reference for all 17 tools.
- [Static Analysis Coverage & Limits](../reference/analysis-limits.md) — Exact Go, JS/TS/Vue, Python, Rust, Java, SQL, Kafka, OpenAPI, and log-comparison heuristics and caps.
- [Bookshop Walkthrough](../getting-started/first-review.md) — Try local MCP end to end on a broken client.
- [CI/CD & PR Gates](ci-cd.md) — Automate reviews, watches, and contract checks in GitHub Actions.
