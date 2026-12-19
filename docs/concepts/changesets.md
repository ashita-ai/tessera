# Atomic ChangeSets & Acknowledgments

A ChangeSet groups a producer's proposed contract revisions. The registry
publishes the group together or leaves the current versions in place.
A downstream team can require review even when the schema remains
compatible.

[Follow an export that loses three orders](../getting-started/missing-orders.md).
Billing blocks the build, tests a fix, withdraws readiness and submits a
new signed decision. Orders must confirm the final version of the review.

## Who decides?

With authentication enabled, Tessera checks the current owning team
when a write takes effect. The authenticated key identifies the actor.
A name in the request cannot grant authority.

| Participant | What it controls | What to verify |
| --- | --- | --- |
| Producer team | Proposed revisions and final confirmation | Compare the active baseline, proposed build and latest decisions. |
| Consumer team | Its declaration, condition and response | Check the specific operation, test report, revision and previous response ID. |
| Consumer signing job | A signed statement about a test result | Keep the signing key independent of the producer. A signature alone cannot submit a response. |
| Administrator | An exceptional override with a recorded reason | Inspect unmet obligations. An override does not count as another team's consent. |
| Deployment job | Whether to roll out the published version | Check the actual running baseline, exact tested outputs and current release policy. |

A local agent can trace the interaction and prepare evidence. The
read-only MCP tools cannot approve or publish. A developer demo with
authentication disabled cannot establish independent authority.

## Consumer release conditions

Suppose billing depends on `GET /orders`. An optional discount field passes a backward compatibility check. Billing may still need to test its invoice calculation before accepting the release. Its team can require approval on a specific published interface and operation.

1. As the consumer, open **Services → Dependencies** on the calling service. Under **Upstream Dependencies**, select **Add**. Choose the producer, one interface and an exact operation. Save the declaration. An existing exact declaration works too.
2. Select **Set release condition**. Choose **Changes to this operation** or **Any change to this interface**. Both include compatible edits.
3. As the producer, submit a dry run. Check `requires_proposal`, `affected_services[].requirements` and `safe_to_ship`. A compatible diff can still require a ChangeSet. Test an unrelated operation as a control.
4. As the consumer, check the proposed revision and test the interaction before responding. An approval covers the whole ChangeSet for that service, including all of its listed conditions. An administrative override requires a reason and leaves approvals outstanding in the historical record.

The [CLI walkthrough](../guides/release-gates.md#1-require-consumer-review) covers the same flow. On an authenticated server the current consumer team controls the condition. The local demo trusts its users. For a protected review pass `--if-response none` on the first response or `--if-response RESPONSE_ID` when replacing one. The matching API field is `expected_acknowledgment_id`.

| Trigger | When a review is required |
|---|---|
| `operation_change` | The protocol comparison names the protected operation, lists it as a user of a shared type or reports an edit without operation scope. |
| `interface_change` | Any edit that would publish a new revision of this interface, including changes scoped to sibling operations. |
| `signed_operation_change` | Same scope as `operation_change`. Approval also requires the consumer's signed check. |
| `signed_interface_change` | Same scope as `interface_change`. Approval also requires the consumer's signed check. |
| `off` | Only the ordinary compatibility and coverage rules apply. |

Field projections can narrow ordinary breaking-change impact. Explicit
conditions still apply. If operation attribution is incomplete, prefer
interface review.

### When only the implementation changes

An ordinary submission of an identical contract returns `no_change`.
A pagination loop, authorization check or rounding rule can still change
under that contract. To review a new build, submit the active interfaces
with `--review-build --head` and the full producer revision. In MCP,
pass `review_commit` to `tessera_check_contract`. The
[REST fields](../api/reference.md#review-a-producer-build) differ.

Every submitted interface needs an active contract. On a new build,
Tessera applies **all** existing operation and interface conditions on
those interfaces. The schema cannot identify which code paths changed.
An unchanged specification advances the patch version at publication.
Repeating the active revision with identical inputs is a no-op.

A compatible build with no applicable condition can still publish
automatically. To require independent consent, enforce
[build review at deployment](../guides/release-gates.md#4-review-a-build-with-an-unchanged-spec).
It requires an approved condition from another team for every published
interface. Pin the expected consumer agreements and outputs separately.

For example, billing can require its CI job to sign a report before its owner approves an invoice change. The signing job needs no server access. The owner needs the consumer's API credential and the signed result. The server requires both for approval. A block or migration needs only the owner response. Keep control of the signing job separate from control of the producer. [Set up signed consumer checks](../guides/release-gates.md#2-require-signed-consumer-checks).

Releases are enforced by the Tessera server. Use the server check in CI and require publication before deployment if the deployment depends on consumer consent. A purely local Git review has no authority over the shared release state. Deploy the upgraded server on all writers before enabling conditions. Older writers cannot enforce them.

## Release evidence

Open **Release evidence** on a ChangeSet to inspect a recorded decision. The proposal preserves the evidence when review opened. The publication takes a separate snapshot under the producer lock. Compare the two, especially after new callers or traces appear. For **current** decisions read the live review. Refreshing or rebasing creates a separate proposal with a new ID.

Suppose the orders service removes `currency`. Billing declares that it reads `currency` and needs review. A second client declares only `id`. When the baseline confirms that projection, the record shows the excluded field and the exact declaration used to narrow the second client's impact. An explicit release condition can still require approval. A missing or unrecognized projection cannot justify excluding the client.

| Recorded evidence | Interpretation |
|---|---|
| `declared` | The consumer specified its scope. A declared wildcard covers every operation in scope. |
| `static` | A code or configuration link. A call site can support a candidate dependency. A scanner wildcard leaves operation usage unknown. |
| `otlp` | A caller-side observation. A route template can match multiple interfaces. |
| `server` | Traffic at a contract operation. Even with candidate callers, the individual requests have no verified caller identity here. |

For example, ten client requests and ten server requests could be entirely unrelated. Tessera counts a `linked_server_spans` match only when the server supplies an operation and its parent ID identifies a client span in the same trace. Each linked span appears in both the consumer's `otlp` row and the operation's `server` total. The server row reports the remainder as `unconfirmed_server_spans`. Missing counts in older receipts mean the split was unavailable.

Counts accumulate over time. Earlier observations remain unconfirmed after upgrade. Sampling, incomplete IDs, ambiguous route or interface matches, and exports arriving separately can all leave spans unconfirmed. A client hint already recorded before the server span arrived may stay unpaired. These counts describe the telemetry received. They do not establish a deployment version, prove caller identity, or change approval requirements.

Never sum traffic across rows. One observation can match more than one operation or overlap another source. A server observation without a known caller on a breaking operation can block publication. A service-only static or telemetry link cannot close that gap. Look at unmatched observations and unreadable baselines before drawing conclusions from a quiet report.

The receipt lists each required consumer, the team responsible at decision time, conditions, response ID, audit event and authenticated credential when available. A key identifies a credential. It cannot prove which person was using it or whether a test passed. An override remains visible as `overridden` and leaves unmet obligations intact. The audit event holds the override reason.

Use **Download receipt** to keep the original JSON. Treat the record as private. It contains operation keys, service and team IDs, field names, call sites, observations and key IDs. Specifications appear as hashes. [Try the offline verification exercise](../guides/verify-receipt.md).
A valid historical receipt can outlive a deployment decision. Recheck
the [live release gate](../guides/release-gates.md#6-live-pre-deployment-gate-release-gate)
before rollout.

## Lifecycle Overview

```mermaid
stateDiagram-v2
  [*] --> Submission: Producer submits
  Submission --> NoChange: Already active
  Submission --> Published: No review required and coverage clear
  Submission --> Pending: Consumer review or missing coverage
  Pending --> Pending: Consumer responses or coverage gaps
  Pending --> Published: All approved without ready and coverage clear
  Pending --> Published: Producer confirms after ready and all other checks pass
  Pending --> ForcePublished: Admin force-publish (reason required, audit-logged)
  Pending --> Withdrawn: Producer withdraws proposal
```

A dry run evaluates the submission against the current contracts and
known evidence. It writes no approval or publication. If you publish,
reuse the token for that specific check and verify the returned action.

| Consumer response | Effect on a required review |
| --- | --- |
| `approved` | Can publish immediately when the last requirement clears. |
| `ready` | Records consent and requires a separate producer confirmation. |
| `migrating` | Keeps the review open while the caller changes. Include notes and an optional deadline. |
| `blocked` | Withholds consent. Explain which condition is unmet. |

Publication commits every changed interface and the audit record together.
A teammate can approve between your read and response. Ask for a separate
producer decision if you cannot accept immediate publication.

## Reserve publication for the producer

Use `approved` only if immediate publication is acceptable. To let the
producer choose the publication time, select **Ready** or run `tessera changeset ack ID --consumer SERVICE_ID --response ready --if-response none`. Use your previous response ID in place of `none` when updating a decision. Attach the same signed checks required for approval. A consumer can still block the change before publication.
To retract readiness, submit `blocked` with the current response ID.
This replaces one consumer's response. The producer's `withdraw` action
closes the entire ChangeSet.

After all required consumers consent and coverage gaps clear, the producer can select **Review publication** or run `tessera changeset show ID`. Review the changes and each response. To publish, select **Confirm publication** or run `tessera changeset finalize ID --if-review TOKEN` with the token from that review. A replacement response invalidates the token even if it repeats the same decision. Re-read the review on conflict.

For deployment, `tessera release gate --require-producer-confirmation` requires an authenticated producer confirmation and authenticated approvals. An ordinary automatic publication, an administrator override and an unauthenticated demo all fail this policy. Use this flag with the other [deployment checks](../guides/release-gates.md#5-offline-receipt-verification-release-verify).

## When a review stalls

- **No caller data.** A breaking update waits for review by default. Register dependencies or ingest traces. If this identifies affected consumers, refresh the review. If you verify that all known consumers are unaffected, withdraw and resubmit for a new publication decision. An administrator can override the hold with a written reason. For isolated environments, `TESSERA_ZERO_TRAFFIC_AUTOPASS=true` permits publication when the service has no known consumers and no observed calls.
- **Traffic with no identified consumer.** A server span can show an operation is in use even when the caller is unknown. Check `coverage_gaps` in the review. An unrelated dependency cannot account for those calls. Tessera saves approvals and holds publication. Declare a consumer for the listed operation or supply correlated traces. Refresh if the affected work changed. Otherwise submit the final approval again. An administrator can override the hold with a written reason.
- **A retry.** The same actor resubmitting the same source, title, description, changes and reviewers reuses the pending proposal with HTTP 200 and `proposal_existing`. Approvals survive the retry.
- **Consumer impact changed.** `CHANGESET_IMPACT_CHANGED` identifies added or removed consumers, ownership changes and differences in migration work. Tessera rechecks pending drafts against current compatibility rules. New breaking findings after an upgrade require a fresh review even when the same consumers are involved. Call counts alone never reset a review. Check the preview with `tessera changeset show ID`, then choose **Refresh review** or run `tessera changeset refresh ID`. The producer team or an administrator can do this.
- **Draft no longer valid.** `CHANGESET_INVALID` shows why a fresh submission would fail. Withdraw the draft and submit a corrected version. Neither approval nor force publication can bypass this check.
- **A newer contract shipped.** `CHANGESET_STALE` shows what changed since the review began. Choose **Preview rebase** or run [`tessera changeset rebase ID`](../guides/ci-cd.md#merge-a-stale-proposal-changeset-rebase). A stale proposal cannot be refreshed, approved or force-published.
- **A failed publication.** Contract writes, final acknowledgment, status and audit events share one database transaction. A failure rolls back that transition. Notifications follow commit.

A refresh keeps the draft and source reference, withdraws the old ChangeSet and creates a pending replacement in one transaction. Its audit entries link both IDs. Prior approvals, deadlines and notes stay on the old review. The replacement starts with no responses, even if the consumer list is empty. Refresh never publishes a contract.

Follow **Open replacement review** from a withdrawn review to find its successor. Use **Open previous review** to read the original responses. These links also appear in `tessera changeset show ID`. The review API and MCP tool expose the adjacent IDs as `replacement_changeset_id` and `replaces_changeset_id` when available, including after a rebase.

## Resolve overlapping edits

Suppose a draft removes a field while a teammate publishes a description change. Both of you also edited `info.version`. Open the pending review and choose **Preview rebase**.

1. Tessera compares the original document, the current contract and the draft. It keeps both independent OpenAPI edits. At `/info/version`, choose **Keep active** or **Use proposed**. Lists are a single choice because changing their order can change the meaning.
2. Choose **Preview merged result**. Inspect the specification, compare it with the active contract and review the affected consumers. Copy the merged specification into the source repository and check its formatting and comments.
3. Choose **Replace review** to withdraw the old proposal and open a pending replacement in one transaction. This leaves the active contract unchanged. Ask consumers to review the new version. Previous responses remain on the withdrawn review.

If another edit lands before replacement, start a fresh preview. If Tessera cannot reconcile the documents, merge them in the repository, run `tessera check`, withdraw the obsolete proposal and submit the revised draft. If everything is already active, verify the active contract before withdrawing the obsolete proposal.

## Reading a migration plan

Use `tessera changeset list -q currency` to find pending reviews that touch a field, then `tessera changeset show ID` to inspect the work by consumer. Each step identifies the interface, operation, change and a suggested test. Copy a single consumer’s plan from the web UI to share it. The suggestions come from compatibility rules. Run the tests in the consumer’s repository before approving.

For example, if Billing reads `currency` and Checkout reads `total_cents`, removing both fields gives each team a different task on the same endpoint. If Billing changes its field declaration during review, Tessera rechecks the work even if both teams are still involved. Older reviews without migration steps retain operation-level checks.

For shared Protobuf and GraphQL types, Tessera follows the original schema from operation inputs and results through nested types. It keeps a broader scope when it cannot determine which operations use a type.

## Consumer Field-Level Impact Filtering (`used_fields`)

False-positive blocks kill developer trust in contract gates. If `GET /orders/{id}` returns 30 fields and `fulfillment-worker` only reads `["id", "status", "shipping_address"]`, removing an unused `legacy_discount_code` field should **not** block `orders-api` waiting on `fulfillment-worker`.

When a consumer declares `used_fields` (via `tessera.yaml` or `POST /api/v1/dependencies`):

- For **response field removals/changes**, Tessera checks whether any breaking `field_path` matches (or is an ancestor/descendant prefix of) a field in `used_fields` (e.g., removing `shipping_address` still catches a consumer using `shipping_address.zip`).
- A response change outside a verified projection can be excluded for that dependency. If a name is unrecognized, the baseline is insufficient or the operation is ambiguous, keep the consumer in scope. Other applicable breaks and explicit conditions can still require approval.
- **Operation-level, auth, SLO, and request-required breaks** always impact the consumer regardless of `used_fields`, because they affect every call to the operation.

```yaml
# In fulfillment-worker's tessera.yaml
dependencies:
  - service: orders-api
    operations:
      - "GET /orders/{id}"
    used_fields:
      - id
      - status
      - shipping_address
```

## Admin Escape Hatch (`force-publish`)

An administrator can override unmet conditions on a pending review.
Use `POST /api/v1/changesets/{id}/force-publish` with a nonempty
`reason`. The registry records the actor and reason in
`changeset.force_published`. It retains the outstanding obligations in
the publication record. The normal release verifier rejects an override.

## Semantic Versioning Modes

Each `ServiceInterface` supports three `semver_mode` settings:

- `auto` *(default)* — Tessera automatically increments `major` (breaking), `minor` (additive/new ops), or `patch` (compatible refinement) starting from `1.0.0`.
- `suggest` — Computes the recommended next version while allowing explicit overrides.
- `enforce` — Rejects any explicit `version` submission whose bump is smaller than the computed `change_type` (e.g., trying to ship a breaking change as a `minor` bump fails validation).
