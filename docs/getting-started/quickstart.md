# Quickstart

[Install Tessera](installation.md) and pick the fastest path for what you have in front of you:

| You have | Run this |
|---|---|
| A local repository | `tessera explore .` (browser map) or `tessera preflight` (terminal report) |
| A coding agent (Claude Code, Cursor, Codex) | `tessera init .` or `tessera mcp --local . --print-config` |
| No project handy | `tessera demo` (sample approval flow) or [try an interactive browser demo](../walkthroughs/index.md) |

---

## 1. Explore a Repository in Your Browser

From any project directory (even before the first Git commit):

```sh
tessera explore .
```

Open the printed loopback URL (it picks a free port each run; keep the terminal open).

- **Trace a line of code**: Open **API map → Trace code**, enter a relative path and line (e.g. `src/orders.py:42`), and click **Trace impact** to see the handler, API spec, and possible callers. Click **Copy for agent** to share the exact query and evidence.
- **Find undocumented routes**: Open **Contracts**, filter to **Outside OpenAPI** + **With source callers**, and inspect the handler and call site.
- **Review tracked edits**: Click **Review changes** to compare tracked edits against `HEAD` (stage new files first; pass `--base origin/main` to compare a branch). Click **Check HTTP routes** before **Copy brief for agent** to include missing-route checks.
- **Inspect recent history**: On a clean checkout, click **Recent changes** to scan up to 100 first-parent commits without switching branches, or launch `tessera explore . --head <commit>` to inspect a specific revision.

Press Ctrl+C to discard the in-memory session. Your checkout and any configured database remain untouched.

> **Kubernetes charts?** Preview a rendered Helm chart locally with zero cluster access:
> ```sh
> helm template shop ./chart | tessera explore --k8s - -n shop
> ```

---

## 2. Combine Separate Repos or Spec Files

Pass up to 64 local checkouts, SDK directories, or standalone API files (up to 2 MiB each) to trace calls across project boundaries. From the Tessera source checkout, try the bundled fixtures:

```sh
tessera explore testdata/storefront testdata/specs/catalog.yaml
```

Open **API map → Trace code**, enter `storefront/client.ts:2`, and follow `GET /books` to `catalog/catalog.yaml`.

For recurring multi-repo layouts or colliding directory names, save a [`tessera-workspace.yaml`](configuration.md#tessera-workspaceyaml-multi-repo-workspace) and pass `--workspace ./tessera-workspace.yaml` to `explore`, `scan`, or `mcp`.

---

## 3. Work From the Terminal

```sh
# One-call preflight: review tracked edits (or recent history on a clean tree)
tessera preflight -f text

# Trace one or more specific source locations (up to 8)
tessera preflight -f text src/client.ts:42 src/routes.go:18

# Review tracked edits or the latest commit as a bounded JSON brief
tessera review -f brief
tessera review --head HEAD -f brief

# Prioritize fixes and rollout order
tessera repair -f text

# Print discovered services, routes, owners, and inferred links
tessera scan .
```

- **Contract diff + Go wire checks**: `tessera review` checks OpenAPI, Protobuf (including local imports), GraphQL, Go JSON struct changes, and (with `--routes` or `-f brief`) missing HTTP handlers.
- **Exit codes**: Breaking contract changes and invalid specs exit nonzero. Pass `--fail-on-wire` to also fail on Go JSON advisories, or `--freeze` for a strict compatibility freeze.

---

## 4. Try a Team Approval Flow (`tessera demo`)

See how a shared Tessera server coordinates a breaking change across teams without setting up a database:

```sh
tessera demo
```

*(If port 9440 is busy, run `tessera demo --addr 127.0.0.1:0`.)*

1. Open the printed URL and select **ChangeSets → Drop currency field & retire legacy-export**.
2. Notice **Checkout** is not blocked because it declares `used_fields: [id, status, total_cents]`, while **Billing** depends on `currency` and receives a specific migration plan.
3. Submit **Migrating** (the proposal stays pending), then **Approve** to watch the contract auto-publish as `2.0.0` with an immutable audit event.

### Repeat the Same Approval From the CLI

Restart `tessera demo`, then run these commands in a second terminal against the temporary demo server:

```sh
export TESSERA_URL=http://127.0.0.1:9440
tessera changeset list --query currency

ID=<id-from-first-column>
tessera changeset show "$ID"
tessera changeset ack "$ID" --consumer billing-svc --response migrating --notes "Updating currency handling"
tessera changeset ack "$ID" --consumer billing-svc --response approved --notes "Tested without currency"
tessera changeset show "$ID"
unset TESSERA_URL
```

Press Ctrl+C to stop the demo and discard its in-memory SQLite database.

---

## Next Steps

- [Walkthroughs & interactive browser demos](../walkthroughs/index.md) — Investigate real failure modes in Bookshop, Apache Airflow, Shipping, and Missing Orders.
- [MCP for AI Agents](../guides/mcp-agents.md) — Connect Claude Code, Cursor, Antigravity, or Codex.
- [CI/CD & PR Gates](../guides/ci-cd.md) — Add the zero-server GitHub Action, operation watches, or server-backed publishing.
- [OpenTelemetry Setup](../guides/otel-setup.md) — Combine static maps with live production traffic.
