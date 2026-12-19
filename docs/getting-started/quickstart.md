# Quickstart

[Install Tessera](installation.md) and choose a starting point.

| You have | Start here |
|---|---|
| A checkout or directory of specs | Run `tessera init .` for a read-only setup preview (or `--ci`, `--agents`, `--docker`), or [map your project](#start-with-your-repository) with `tessera explore .` |
| A coding agent | Run `tessera init .` (or `tessera mcp --local . --print-config`) in the checkout, then [connect over MCP](../guides/mcp-agents.md#connect-a-checkout) |
| No project handy | [Find a breaking change](first-review.md) with a small local example or [review a sample proposal](#try-a-complete-review-without-a-project) with `tessera demo` |

## Start with your repository

From the directory you want to map, run the following command.

```bash
tessera explore .
```

Open the URL printed by that process on the same computer. It uses a free port, so use the new address each time. Keep the terminal open.

If you know a source location, open **API map → Trace code**. You can trace a folder before its first Git commit. Paste a project-relative path and optional line number, for example `src/orders.py:42`. Select **Trace impact**. Inspect the registration, API description and possible callers. Choose **Copy for agent** to share the request and the evidence on this page.

If there’s a **Follow** link on the service map, try it. The caller’s dependency list opens with one operation selected. Select **Find operation** to inspect the provider’s handler and response fields. When Tessera finds a registration without a matching contract, it shows the source location separately.

To find a place to start, open **Contracts**. Select **Outside OpenAPI**
and **With source callers**. Pick a route and check the registration and
caller before editing the contract. If the comparison is **Unverified**,
[check the document and its owner](auto-discovery.md#check-http-routes-against-openapi).

If there’s no suggested call, open **View scan report** to see the source files, service names and warnings behind the map. An unknown operation means the scan found a dependency without enough evidence to name an operation. [Try the same flow with Apache Airflow](airflow.md) for a known example.

Press Ctrl+C to discard the in-memory session. The checkout and your configured database stay untouched. The service map is a snapshot. Restart the preview to refresh it. If the new preview reuses the same address, reload the tab before reviewing changes. A new working-tree trace reads current files.

In a Git checkout, choose **Review changes** from either map to compare tracked contract edits with `HEAD`. The review covers the repository even when you start from a single trace. Press Escape to return to your trace. Stage new files first. To include commits on your branch, start with `tessera explore . --base origin/main`. After fixing an issue, choose **Check again**. Reviews read the working tree and leave the initial map and incoming traces untouched.

To hand off a review, choose **Check HTTP routes** and then **Copy brief for agent**. This includes the same route check as `tessera review -f brief` and `tessera_review`. Copying before that check leaves `coverage.route_check` set to `not_requested`.

**Starting with a clean checkout?** Choose **Recent changes** on the map to look back through up to 100 first-parent commits. Open a result to see what changed and which code to check. To explore the architecture at that exact revision, run `tessera explore . --head <commit>` and open **Review changes**. The map uses the selected commit. Your checkout stays untouched.

**Recent changes** shows warning counts separately from breaking changes. Where available, each entry shows one example. Search by the displayed rule, operation or field, then open **Review** for the complete comparison. A change can affect other operations beyond the example.

**Looking for a route that disappeared?** Open a row marked **missing registration**. Tessera checks HTTP routes again and shows the previous registration and any callers it can trace. History checks likely removals first. If you know which commit to check, use `tessera review . --head <commit> --format brief` even if history has no matching row.

If the same OpenAPI file keeps failing validation, look for **Only commits with provisional hints** in **Recent changes**. It isolates commits with possible changes outside duplicate paths or paths with a missing schema. In the review, search up to 100 hints per file by operation, rule or field. The comparison stays incomplete until you repair the file and check again. [Investigate an invalid contract](../guides/mcp-agents.md#review-a-file-with-duplicate-paths).

For a rendered Kubernetes chart, try `helm template shop ./chart | tessera explore --k8s - -n shop`. This previews the workloads locally without contacting a cluster.

## Map separate projects and API files

Try a client checkout alongside an API definition. From the Tessera source checkout, run

```bash
tessera explore testdata/storefront testdata/specs/catalog.yaml
```

Open the printed address. Choose **API map → Trace code** and try `storefront/client.ts:2`. Follow `GET /books` to `catalog/catalog.yaml`. Tessera prefixes the selected file with its filename stem. Choose **Copy for agent** to replay the trace in an [MCP workspace with the same inputs](../guides/mcp-agents.md#trace-across-projects). Tracing reads current files. Restart `explore` to refresh the map.

From **Service map**, choose **Follow** for `storefront`, then **Find operation** for `GET /books`. The catalog contract describes an array of books with a required `title`. A call in source tells you which operation to investigate. It cannot establish which fields the application reads or whether anyone has deployed it.

Replace the paths with up to 64 local checkouts, SDK directories or individual API files. A standalone file exposes only the selected file and can be up to 2 MiB. Use a directory for contracts with sibling files. Use distinct names for each directory and file stem. For example, if two files are both named `openapi.yaml`, select their separate project directories. Avoid nested inputs. If two projects claim the same service name, resolve the ambiguity before combining them.

Use **View scan report** to inspect callers, server registrations and bundled client specs. A client snapshot shows the operations that two documents share and any gaps between their lists. Generated methods alone cannot tell you which of those operations an application calls. [Compare an actual SDK with its server](airflow.md#add-a-separately-released-sdk).

For SDKs generated by OpenAPI Generator for Python, include both the SDK checkout and either the server project or its API file. Tessera looks for generated request serializers with literal methods and paths, matching document titles, compatible server identities and substantial operation overlap. It requires a unique match and at least two shared non-probe operations. Without enough evidence, a bundled document can still appear under **Server contracts**. Check its ownership before publishing it.

Run `tessera scan` with the same paths and `--format json` to inspect the evidence programmatically. Use one repository at a time for Git review, a remote Git URL or a persistent `scan --import`.

## Work from the terminal

```bash
tessera scan .
tessera review -f brief
# In a clean checkout with at least two commits
tessera review --head HEAD -f brief
```

**Scan** lists services, owners, routes and inferred dependencies. It works on a local directory without a server or manifest. Inferred routes are a starting point. Check them against your real API.

**Review** defaults to comparing tracked edits against `HEAD`. Stage new files first. With `--head HEAD`, it compares the latest commit with its first parent and ignores working edits. A brief includes callers and HTTP route checks. Read [the brief](../guides/mcp-agents.md#read-the-brief) for both the gate outcome and any unknowns. Use `--base origin/main` to include committed branch changes or `--format json` for CI. A nonzero exit means a break or a check failure. This offline review checks OpenAPI and GraphQL schemas as well as Protobuf services and their local imports.

When tracked Go source changes, **Review** also checks JSON fields on matching structs. For instance, changing a key from `currency` to `currency_code` can leave an older reader with an empty value after successful decoding. Inspect the example payload, then follow the base references to the specific functions that read or write the message. Use `--fail-on-wire` to require review of these findings and incomplete comparisons in CI.

Add `--callers` to find possible HTTP and gRPC callers of breaking operations. Try `tessera review --base origin/main --callers` from the repository root. Source locations refer to the base commit, so the report can still point to calls you have removed on your branch. Check other repositories and live traffic for callers outside the scan.

If you changed a handler without editing its contract, choose **Check HTTP routes** inside the review or run `tessera review --routes`. Tessera looks for registrations that disappeared from tracked source, with the previous handler location and any matching callers. Verify these findings before removing a route from a published contract.

To check an edit against a local baseline, run `tessera explore . --port 9440` **before** changing the spec. Leave it running and edit the spec in another terminal. Run `tessera check --server http://127.0.0.1:9440 --require-baseline --service NAME --interface INTERFACE --spec PATH` using the names from the scan. This checks against the in-memory contracts and available consumer evidence.

## Try a complete review without a project

```bash
tessera demo
```

Open the printed URL. The demo runs on loopback with sample traffic and a temporary SQLite database. If port 9440 is busy, run `tessera demo --addr 127.0.0.1:0` and use its printed address.

1. Select **Review impact** or open **ChangeSets** and choose **Drop currency field & retire legacy-export**.
2. Inspect Billing’s migration plan. Billing depends on `currency`. Checkout calls the same endpoint but declares only `id`, `status` and `total_cents`.
3. Enter a migration plan and choose **Migrating**. The proposal stays pending. Select **Approve** to simulate a completed migration. Look for version `2.0.0` and its audit event.

### Review the same proposal from a terminal

Restart the demo if you already approved the proposal. In a second terminal, set `TESSERA_URL` to the address printed by the demo and list the pending proposals.

```sh
export TESSERA_URL=http://127.0.0.1:9440
tessera changeset list --query currency
```

Copy the ID from the first column. Run the following commands **only against the temporary demo**. In a shared deployment the last required approval can publish real contracts.

```sh
ID=replace-with-the-printed-id
tessera changeset show "$ID"
tessera changeset ack "$ID" --consumer billing-svc --response migrating --notes "Updating currency handling"
tessera changeset ack "$ID" --consumer billing-svc --response approved --notes "Tested without currency"
tessera changeset show "$ID"
unset TESSERA_URL
```

The final result starts with `[published] orders-api`. Stop the demo with Ctrl+C to discard the session.

## Next steps

- [Trace a real service in Apache Airflow](airflow.md) and compare its code with a rendered chart.
- [Test a compatibility freeze](../guides/ci-cd.md#test-a-contract-freeze) or [watch one operation](../guides/ci-cd.md#watch-an-operation).
- [Check and publish a proposed contract](../guides/ci-cd.md) on a shared server.
- [Send OpenTelemetry traces](../guides/otel-setup.md) to see observed traffic.
