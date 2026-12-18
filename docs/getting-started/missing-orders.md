# Find the missing orders

Orders pages through five records. Billing exports them, two at a time.
After a server update every request returns HTTP 200, the local contract
review passes, and the export contains only two orders.

[Open the offline example](../last-page.html){ .md-button .md-button--primary }

Choose **Original reader** and **Old → new**. Before you click, predict
how many orders Billing will export if the server changes after the first
response. Then inspect page two.

## Reproduce the failure without Tessera

From a Tessera source checkout with Node 22 and Git, run the HTTP tests.

```sh
node scripts/last-page.mjs --http
```

Look at `old.mixed.pages`. The original server sends `next`. The new one
sends `cursor`. Both keys are optional in the unchanged OpenAPI document.

| Request | Response body | What the old reader does |
| --- | --- | --- |
| `GET /orders` | `{"ids":[101,102],"next":"2"}` | Requests the second page |
| `GET /orders?after=2` | `{"ids":[103,104],"cursor":"4"}` | Reads `page.next` as undefined and stops |
| `GET /orders?after=4` | No request | Misses order 105 |

`GET /orders/count` still returns five. It is a useful control because it
reads the same snapshot without interpreting a continuation key. A test that
only checks the status or the first two records would pass.

Change to **Fixed reader**. It uses `page.cursor ?? page.next`.
The test compares the full ordered list with `[101, 102, 103, 104, 105]`.
Checking just the count could miss a duplicated order replacing another.

| Billing | Old server | New server | Old → new | New → old |
| --- | ---: | ---: | ---: | ---: |
| Original | 5 | 2 | 4 | 2 |
| Fixed | 5 | 5 | 5 | 5 |

The switch is scheduled after page one. In the last column the original
reader stops before the rollback can help. A rollback cannot repair an
export that has already been delivered.

## Put the decision in the hands of the consumer

With the [Go toolchain for this checkout](../contributing.md), run the
authenticated rehearsal. It builds two small Git histories, starts a
temporary SQLite registry on loopback and issues separate credentials for
Orders and Billing. It makes no changes to your running registry.

```sh
make build
node scripts/last-page.mjs --brief
```

Read the summary in order.

1. **Local review passes.** `tessera_preflight` reports
   `contracts_compared: 0`. The implementation changed. A green review
   says nothing about whether Billing will follow the token.
2. **Billing has a standing requirement.** Its owner declared
   `GET /orders` and registered a `signed_operation_change` condition.
   A connected `tessera_plan` finds it. The same call for
   `GET /orders/count` finds zero conditions.
3. **Orders requests a build review.** Ordinary submission returns
   `no_change`. A check with `review_commit` and publication with
   `--review-build --head` open a proposal for the implementation.
   That choice matters. A specification comparison alone never asks Billing.
4. **Billing blocks, then reports readiness.** The original reader's
   failing JUnit report cannot be signed as a pass. The fixed reader passes
   four cases. Orders receives HTTP 403 when it tries to answer for Billing.
   Billing chooses `ready` and the proposal stays pending.
5. **Billing withdraws readiness.** Assume an older worker is still serving.
   Its revision has four missing cases in the fixed reader's report.
   Billing replaces `ready` with `blocked` using the current response ID.
   Orders receives HTTP 409 when it tries to confirm the prior review.
6. **Both parties renew their decisions.** After the simulated drain, the
   earlier signature cannot clear the new block. Billing signs for the
   current response. The prior producer confirmation still fails. Orders
   inspects the new review and finalizes it with its fresh token.
7. **Deployment checks the tested bytes.** The job rejects a different
   output digest for the same commit. It accepts the tested module, serving
   revisions, consumer proof and independently pinned policy. No application
   is deployed.

Use `node scripts/last-page.mjs --json` to read the results by field.
Use `node scripts/last-page.mjs --check` to compare a fresh replay with
the [HTML capture](../last-page.html). A mismatch exits nonzero.
To see which checks catch a changed JUnit file, [verify the receipt
offline](../guides/verify-receipt.md) with `--evidence`.

## What could change after publication?

[Try the five deployment checks](../last-page.html#verify). Each row
changes one input from the tested rollout. Read across to find the
first check that can tell the difference.

| Change | Matching tests | Offline receipt | Live gate |
| --- | --- | --- | --- |
| None | 4 of 4 | Verified | Current |
| Append one newline to the report | 4 of 4 | Rejected | Stops |
| Bring back the old reader alongside the fix | 4 of 8 | Rejected | Stops |
| Rebuild the same commit with a different output | 0 of 4 | Rejected | Stops |
| Billing removes its condition | 4 of 4 | Verified | Stops with `scope_removed` |

In the last trial Billing changes its terms *after* Orders publishes.
The signed report and all four results still describe the tested build.
The protected policy requires the original agreement. Ask Billing why
the condition changed before updating the policy or trying again.

## What to ask an agent

Start with the connected local MCP tool. In another project, substitute
the exact producer and operation.

```json
{
  "service": "orders",
  "operation": "GET /orders",
  "change": "change_operation"
}
```

Pass those arguments to `tessera_plan`. Check `target.conditions` and the
baseline in `target.preview_arguments`. Ask the agent to identify the
specific reader, demonstrate a failure and run a control. When Billing has a
proposal, `tessera_pending_changesets` with the consumer ID returns
`review_arguments`. Pass those arguments with `action_only: true` to
`tessera_get_changeset`. Here the next action is `verify_signed_check`.

The agent can assemble evidence. The owner decides whether to accept it.
For this workflow, use `changeset ack --response blocked` to revoke
readiness on a pending proposal. The producer's `changeset withdraw`
closes the entire proposal. After publication, use a new review or stop
deployment while you investigate.

## Apply the pattern

Choose one behavior a downstream team can measure independently. Give that
team control over the test and signing key. For a rolling upgrade, include
the old producer, the candidate and the overlap. The example uses two
JUnit selectors, each expanded once for each first server revision.

```text
test#export steady reader {commit} build {producer} first {serving} {artifact:api}
test#export switch reader {commit} build {producer} first {serving} {artifact:api}
```

Here `{commit}` identifies the reader, `{producer}` the candidate,
`{serving}` the server on the first request and `{artifact:api}` the
measured candidate module. For two active readers this produces eight
requirements. [Preview the cases and enforce the policy](../guides/ci-cd.md)
before the rollout.

The demo creates its own trust inputs and simulates a worker draining. In a
real deployment, the protected job must obtain the approved policy digest,
the actual workload inventory and build outputs independently of the
candidate. A valid signature records what the signer asserted. It cannot
tell you whether a worker is gone, a runner is trustworthy or the test
covers every client.

### Source map

| File in the checkout | What to inspect |
| --- | --- |
| `testdata/last-page/orders.json` | Both continuation keys are optional |
| `testdata/last-page/orders.mjs` | How the server produces a page |
| `testdata/last-page/export.mjs` | The reader's stopping condition |
| `testdata/last-page/verify.mjs` | Actual HTTP exchange and exact ID comparison |
| `scripts/last-page.mjs` | Git revisions, MCP lookups, independent credentials, reports and negative controls |

The driver copies the test beside both local server versions. Run the driver
from the checkout root so the relative fixture imports resolve.
