# Walkthroughs & Labs

Learn Tessera by investigating concrete failures—from a renamed JSON field to a silent partial pagination export.

## Interactive Browser Demos (Zero Install)

These self-contained demos run completely offline in your browser using captured outputs from the real Tessera binary:

| Demo | Failure Mode | What You'll See |
|---|---|---|
| [**Bookshop**](../bookshop.html) | Renamed or omitted response field | Trace a TypeScript storefront to a Go handler, compare contract checks vs. source advisories, and test rollout orders. |
| [**Rolling Release**](../release.html) | Optional field breaks a strict reader | Watch an additive OpenAPI change pass diff review, then fail a strict consumer unless a signed check is required. |
| [**Missing Orders**](../last-page.html) | Silent data loss with HTTP 200 | Switch server builds mid-pagination, see 3 of 5 orders vanish, and test 5 deployment verification scenarios. |

---

## Hands-On Terminal Labs

Labs are grouped by whether they work with an installed `tessera` binary alone or run reproducible Node/Go drivers from a Tessera source checkout.

### Works With Any Installed Binary

- [**Bookshop: Find a breaking change**](../getting-started/first-review.md) — Generate a disposable checkout, trace a removed `title` field in `tessera explore`, verify the break with `tessera review`, and run the same investigation through MCP.
- [**Apache Airflow: Trace a real codebase**](../getting-started/airflow.md) — Map a pinned Apache Airflow revision, trace `GET /api/v2/version` from TypeScript to FastAPI and OpenAPI, compare the Python SDK, and preview the rendered Helm chart.

### Reproducible Source-Checkout Labs

Clone [ashita-ai/tessera](https://github.com/ashita-ai/tessera) and run `make build` (requires Go, Git, and Node.js 22+) to execute these live multi-version rehearsals on loopback:

- [**Shipping: Optional fields & strict Go readers**](../getting-started/express.md) — Compare two Go handlers (`DisallowUnknownFields` vs. silent discard) against 16 live HTTP payloads and `--fail-on-wire`.
- [**Missing Orders: Consumer consent & rollout gates**](../getting-started/missing-orders.md) — Reproduce silent pagination loss, require signed consumer approval for an unchanged spec, withdraw readiness, and test the live deployment gate.
- [**Rolling Database Migrations**](../guides/migrations.md) — Exercise a column backfill and state rename against real SQLite or PostgreSQL engines and verify why neither naive rollout order works without a bridge reader.
- [**Verify a Release Offline**](../guides/verify-receipt.md) — Inspect a saved publication receipt and JUnit report after shutdown, then append one newline to watch cryptographic verification fail while test counts still match.
