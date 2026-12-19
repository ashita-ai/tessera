# Can we ship this change?

An order export used to return five records. Now it returns two. Every request still succeeds and the API description hasn’t changed. How would you catch this before the rollout?

[Find the missing orders](last-page.html){ .md-button .md-button--primary }
[Install Tessera](getting-started/installation.md){ .md-button }

Switch servers halfway through an export. Follow Billing’s decision to block the release, test the fix and withdraw approval when an old worker returns. The walkthrough runs offline in your browser.

## Choose a starting point

| You have | Try | What you can learn |
| --- | --- | --- |
| A line of code | [Trace a book title](bookshop.html) | Which client reads a response field and what happens when it disappears |
| A pull request | [Review a diff](getting-started/first-review.md) | Which changes the gate compared and how to check an unaffected operation |
| A downstream team | [Test a rolling deployment](release.html) | How a consumer can require a signed check for an optional field |
| A release receipt | [Change one input](last-page.html#verify) | Why four passing tests and a valid signature can still leave deployment on hold |

## Start in a checkout

```sh
tessera explore .
```

Run this inside a project after installing Tessera. Open the printed URL on the same machine. In **API map → Trace code**, enter a source file and line. With a clean Git checkout, **Recent changes** lets you investigate a past edit. The server runs in memory until you press Ctrl+C.

[Follow an Apache Airflow request](getting-started/airflow.md) from its TypeScript caller to a Python handler and the public API spec.

![Local Airflow map with a suggested GET /api/v2/version call](assets/airflow-map.png)

## Give the task to an agent

[Connect your client over MCP](guides/mcp-agents.md) and ask a concrete question.

> Trace this request from the caller to the handler. Which fields does the client actually use? Show me what to test before changing the response.

Start with `tessera_preflight` for source locations, tracked changes and gaps. Connect a shared registry to check another team’s requirements. [Choose the next call](guides/mcp-agents.md#choose-the-next-question) based on the decision you need to make.

## Pick the evidence you need

| Question | Start with | What to verify |
|---|---|---|
| Where is this API used? | [Repository scan](getting-started/auto-discovery.md) | A call site shows a possible dependency. Confirm the client’s assumptions in code. |
| Which routes have callers but no matching contract? | [HTTP route coverage](getting-started/auto-discovery.md#check-http-routes-against-openapi) | Check whether a route falls outside the document or the comparison is inconclusive. |
| Is the API change compatible? | [Git review](guides/ci-cd.md#start-without-a-server) and [protocol rules](concepts/native-contracts.md) | Check coverage as well as the gate. Static analysis can miss changes in behavior. |
| Can the new client go first? | [Try two Go readers](getting-started/express.md) | Compare an omitted key with an explicit false value. Verify the response content. |
| Which database change goes first? | [Test a migration](guides/migrations.md) | Compare the old and new readers before and after the backfill. |
| Who is calling in production? | [OpenTelemetry](guides/otel-setup.md) | Check instrumentation, sampling and the observation window. |
| Who needs to act? | [Operation watches](guides/ci-cd.md#watch-an-operation) or [ChangeSets](concepts/changesets.md) | A watch can notify a team. A pending ChangeSet coordinates publication and required approvals. |

Tessera ships as one Go binary with a CLI, an embedded browser UI and an MCP server. Shared deployments support SQLite or PostgreSQL. See the [architecture](concepts/overview.md), [configuration](getting-started/configuration.md) and [REST reference](api/reference.md).
