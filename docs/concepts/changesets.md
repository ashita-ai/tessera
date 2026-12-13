# Atomic ChangeSets & Acknowledgments

When a pull request modifies both `orders-http` (OpenAPI) and `orders-grpc` (Protobuf) on `orders-api`, coordinating two separate proposals creates partial-approval chaos. Tessera v2 solves this with **Consumer-Aware Atomic ChangeSets**.

## Lifecycle Overview

```mermaid
stateDiagram-v2
  [*] --> Check: tessera check / publish
  Check --> AutoPublished: Compatible OR 0 blocking consumers
  Check --> Pending: Breaking change impacts >= 1 consumer
  Pending --> Pending: Consumer acks (migrating / blocked / partial approved)
  Pending --> Published: All blocking consumers approved (auto-publish)
  Pending --> ForcePublished: Admin force-publish (reason required, audit-logged)
  Pending --> Withdrawn: Producer withdraws proposal
```

1. **Dry-run in CI (`POST /api/v1/services/{id}/check` or `tessera check`)** — Diffs every submitted interface in the PR against its active contract (schema + SLO guarantees) and computes the exact set of impacted downstream services without mutating state.
2. **Publish (`POST /api/v1/services/{id}/publish` or `tessera publish`)**:
   - **No changes**: returns `action: "no_change"`.
   - **Compatible update (or 0 blocking consumers)**: immediately deprecates prior active contracts, publishes new immutable versions with computed semver (`patch`/`minor`/`major`), records an audit event, and returns HTTP `201` (`action: "published"`).
   - **Breaking change with blocking consumers**: opens **one atomic `ChangeSet`** containing all modified interfaces and all impacted consumers, notifies owning teams via signed webhooks and Slack Block Kit, and returns HTTP `202` (`action: "proposal_created"`).
3. **Consumer Acknowledgments (`POST /api/v1/changesets/{id}/acknowledge`)** — Each impacted downstream service responds with:
   - `approved` — Ready for the producer to ship.
   - `migrating` — Actively updating client code (can attach a `migration_deadline` timestamp and `notes`).
   - `blocked` — Cannot migrate yet; explains blocker in `notes`.
4. **Automatic Atomic Publishing** — The instant the last blocking consumer service submits `approved`, Tessera atomically publishes **every interface contract** inside the ChangeSet, marks the ChangeSet `published`, appends an audit event, and emits `changeset.resolved` notifications.

## Consumer Field-Level Impact Filtering (`used_fields`)

False-positive blocks kill developer trust in contract gates. If `GET /orders/{id}` returns 30 fields and `fulfillment-worker` only reads `["id", "status", "shipping_address"]`, removing an unused `legacy_discount_code` field should **not** block `orders-api` waiting on `fulfillment-worker`.

When a consumer declares `used_fields` (via `tessera.yaml` or `POST /api/v1/dependencies`):

- For **response field removals/changes**, Tessera checks whether any breaking `field_path` matches (or is an ancestor/descendant prefix of) a field in `used_fields` (e.g., removing `shipping_address` still catches a consumer using `shipping_address.zip`).
- If none of the consumer's `used_fields` are touched, that consumer is **filtered out** and does not block the ChangeSet.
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

Incidents happen. If a security hotfix requires shipping a breaking change before every consumer can approve, an administrator can force-publish a pending ChangeSet (or pass `--force --force-reason "..."` to `tessera publish`):

```bash
curl -s -X POST http://localhost:9440/api/v1/changesets/<changeset-id>/force-publish \
  -H "Content-Type: application/json" \
  -d '{
    "actor": "alice",
    "reason": "CVE-2026-1042 emergency auth enforcement"
  }' | jq
```

A non-empty `reason` is **mandatory**. Tessera marks `force_published: true`, records the actor and reason in the append-only audit log (`changeset.force_published`), and broadcasts a `:warning:` alert to every affected team's Slack channel and webhook.

## Semantic Versioning Modes

Each `ServiceInterface` supports three `semver_mode` settings:

- `auto` *(default)* — Tessera automatically increments `major` (breaking), `minor` (additive/new ops), or `patch` (compatible refinement) starting from `1.0.0`.
- `suggest` — Computes the recommended next version while allowing explicit overrides.
- `enforce` — Rejects any explicit `version` submission whose bump is smaller than the computed `change_type` (e.g., trying to ship a breaking change as a `minor` bump fails validation).
