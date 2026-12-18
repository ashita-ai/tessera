# What could break if I change this line?

Tessera connects the code you’re editing to its API contract and the services that call it. A coding agent can follow those connections before editing, then review the diff and propose a test. Start with local files. Add traffic and team approvals when you need to coordinate a rollout.

[Try the interactive bookshop](bookshop.html){ .md-button .md-button--primary }
[Install Tessera](getting-started/installation.md){ .md-button }

Rename a field and watch an old storefront fail. The interactive example runs in your browser. For a terminal walkthrough, [trace a broken client in a temporary checkout](getting-started/first-review.md).

[Try the release walkthrough](release.html) to see why a compatible addition can still break a consumer, how that team can require a signed test, and when to stop a deployment after approval.

[Find the three missing orders](last-page.html) in an export where every
request returned 200 and the OpenAPI file never changed. Switch builds
between pages. Then follow the consumer's decision from a failed test
through withdrawal and a fresh producer confirmation.

## Start in a checkout

```sh
tessera explore .
```

Open the printed URL on the same machine. In **API map → Trace code**, enter a source file and line. With a clean Git checkout, **Recent changes** lets you investigate a past edit. The server runs in memory until you press Ctrl+C.

[Follow an Apache Airflow request](getting-started/airflow.md) from its TypeScript caller to a Python handler and the public API spec.

![Local Airflow map with a suggested GET /api/v2/version call](assets/airflow-map.png)

## Give the task to an agent

[Connect your client over MCP](guides/mcp-agents.md) and ask a concrete question.

> Trace this request from the caller to the handler. Which fields does the client actually use? Show me what to test before changing the response.

The agent gets source locations, a review of tracked changes and explicit gaps in what the scan could establish. The [bookshop walkthrough](getting-started/first-review.md) demonstrates how to confirm field use when a caller is known.

## Pick the evidence you need

| Question | Start with | What to verify |
|---|---|---|
| Where is this API used? | [Repository scan](getting-started/auto-discovery.md) | A call site shows a possible dependency. Confirm the client’s assumptions in code. |
| Is the API change compatible? | [Git review](guides/ci-cd.md#start-without-a-server) and [protocol rules](concepts/native-contracts.md) | Check coverage as well as the gate. Static analysis can miss changes in behavior. |
| Can the new client go first? | [Try two Go readers](getting-started/express.md) | Compare an omitted key with an explicit false value. Verify the response content. |
| Which database change goes first? | [Test a migration](guides/migrations.md) | Compare the old and new readers before and after the backfill. |
| Who is calling in production? | [OpenTelemetry](guides/otel-setup.md) | Check instrumentation, sampling and the observation window. |
| Who needs to act? | [Operation watches](guides/ci-cd.md#watch-an-operation) or [ChangeSets](concepts/changesets.md) | A watch can notify a team. A pending ChangeSet coordinates publication and required approvals. |

Tessera ships as one Go binary with a CLI, an embedded browser UI and an MCP server. Shared deployments support SQLite or PostgreSQL. See the [architecture](concepts/overview.md), [configuration](getting-started/configuration.md) and [REST reference](api/reference.md).
