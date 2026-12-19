# REST v1 API Reference

Tessera v2 serves its REST v1 API, interactive API documentation (`/docs`), OpenAPI specification (`/openapi.yaml`), OTLP/HTTP trace receiver (`/v1/traces`), MCP server (`POST /mcp`), and embedded Web UI (`/`) on port **`:9440`** by default.

## Base URL & Authentication

- **Base URL**: `http://localhost:9440`
- **Content Type**: `application/json`
- **Service Lookup**: Endpoints accepting `{id}` for a service (e.g., `/api/v1/services/{id}`, `/api/v1/topology/blast-radius/{id}`) resolve by **UUID**, **service name** (e.g., `orders-api`), or **`otel_service_name`**.
- **Authentication**: Disabled by default (`AUTH_DISABLED=true`) for local development. When `AUTH_DISABLED=false`, send an API key on `/mcp` and all `/api/*` routes via either:
  - `X-API-Key: tsr_<token>`
  - `Authorization: Bearer tsr_<token>`
- **Error Format**: Errors return JSON `{"code": "NOT_FOUND", "error": "..."}` with standard HTTP status codes (`400`, `401`, `403`, `404`, `409`, `500`).

The authenticated key determines the actor on a release decision.
A request's `actor` field cannot select a different identity. The current
consumer team controls its response. Only the producer team can confirm
a review containing `ready`. See [who decides](../concepts/changesets.md#who-decides).
Restrict the [trace receivers](../guides/otel-setup.md#connect-a-collector)
separately from API key authentication.

---

## Health, Stats & Docs

The binary embeds `internal/api/openapi.yaml` and serves that file at
`/openapi.yaml`. The document covers the normal server. Temporary
`tessera explore` sessions also install local inspection routes under
`/api/v1/explore/` when a scan is available.

| Method | Path | Description |
|---|---|---|
| `GET` | `/healthz` | Also available at `/health`. The health check returns `status`, `version`, and `dialect` (`sqlite` or `postgres`). |
| `GET` | `/api/v1/stats` | High-level counts across teams, services, interfaces, `active_contracts`, historical and current versions combined (`contracts`), dependencies, pending ChangeSets, and drift findings. |
| `GET` | `/docs` | Interactive API documentation UI. |
| `GET` | `/openapi.yaml` | Machine-readable OpenAPI 3.x specification for the Tessera REST v1 API. |
| `POST` | `/v1/traces` | OTLP/HTTP trace ingestion (protobuf `application/x-protobuf` or JSON `application/json`). |
| `POST` | `/mcp` | Embedded JSON-RPC 2.0 MCP endpoint for AI coding agents. |

```bash
curl -s http://localhost:9440/healthz | jq
curl -s http://localhost:9440/api/v1/stats | jq
```

---

## Teams

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/teams` | List all teams. |
| `POST` | `/api/v1/teams` | Create a team (`name` required; optional `slug`, `slack_channel`, `slack_webhook_url`, `metadata`). |
| `GET` | `/api/v1/teams/{id}` | Fetch a team by ID. |
| `PATCH` | `/api/v1/teams/{id}` | Update `name`, `slack_channel`, `slack_webhook_url`, or `metadata`. |

```bash
curl -s -X POST http://localhost:9440/api/v1/teams \
  -H "Content-Type: application/json" \
  -d '{
    "name": "Commerce Core",
    "slug": "commerce",
    "slack_channel": "#commerce-eng",
    "slack_webhook_url": "https://hooks.slack.com/services/T00/B00/XXXX"
  }' | jq
```

---

## Services & Interfaces

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/services` | List services. Query params: `team_id`, `environment`, `q`, `limit`, `offset`. |
| `POST` | `/api/v1/services` | Create a service (`name` and `owner_team_id` required). |
| `GET` | `/api/v1/services/{id}` | Get service details including `interfaces` (with `active_contract`), `upstream`, `downstream`, and `observed_operations`. |
| `PATCH` | `/api/v1/services/{id}` | Update `display_name`, `description`, `owner_team_id`, `repo_url`, `repo_path`, `otel_service_name`, `tier`, `tags`. |
| `DELETE` | `/api/v1/services/{id}` | Soft-delete a service (`admin` scope). |
| `GET` | `/api/v1/services/{id}/interfaces` | List protocol-typed interfaces exposed by a service. |
| `POST` | `/api/v1/services/{id}/interfaces` | Create an interface (`name`, `protocol`: `openapi`\|`grpc`\|`graphql`, optional `compatibility_mode`, `semver_mode`, `base_path`). |

```bash
# Create a service
curl -s -X POST http://localhost:9440/api/v1/services \
  -H "Content-Type: application/json" \
  -d '{
    "name": "orders-api",
    "display_name": "Orders API",
    "owner_team_id": "<team-id>",
    "environment": "production",
    "tier": "critical",
    "otel_service_name": "orders-api",
    "repo_url": "https://github.com/acme/orders-api",
    "tags": ["core", "pci"]
  }' | jq

# Create an interface on orders-api
curl -s -X POST http://localhost:9440/api/v1/services/orders-api/interfaces \
  -H "Content-Type: application/json" \
  -d '{
    "name": "orders-http",
    "protocol": "openapi",
    "compatibility_mode": "backward",
    "semver_mode": "auto"
  }' | jq
```

---

## Contracts, PR Checks, Publishing & Stateless Diff

| Method | Path | Description |
|---|---|---|
| `POST` | `/api/v1/services/{id}/check` | Dry-run compatibility diff + live consumer blast-radius check across one or more interfaces (does not mutate state). |
| `POST` | `/api/v1/services/{id}/publish` | Publish interfaces atomically. Returns `201` (`published` / `force_published`), `202` (`proposal_created` with `changeset`), or `200` (`no_change` or `proposal_existing` on an identical retry). |
| `GET` | `/api/v1/interfaces/{id}/contracts` | List immutable contract version history for an interface. |
| `GET` | `/api/v1/contracts/{id}` | Fetch a specific contract version including `raw_spec`, `operations`, and `guarantees`. |
| `GET` | `/api/v1/contracts/{id}/release` | Read the recorded publication for one exact contract version. Several contracts can share one receipt. |
| `GET` | `/api/v1/contracts/{id}/release-status` | [Recheck the entire publication](../guides/release-gates.md#6-live-pre-deployment-gate-release-gate). HTTP 200 can report holds. Read `current` and `holds`. Older contracts may lack a receipt (404). |
| `GET` | `/api/v1/contracts/{id}/transition` | Compare a published contract directly against a deployed baseline (`?from_contract_id=...`) for skipped-version diagnosis. |
| `GET` | `/api/v1/contracts/{id}/rollout` | Inspect the current direct rollout review for a published contract (pass `?at_event=<id>` or use the event endpoint for historical archives). |
| `GET` | `/api/v1/contracts/{id}/rollout/events/{event}` | Fetch a point-in-time historical direct rollout snapshot for offline audit verification. |
| `POST` | `/api/v1/contracts/{id}/rollout` | Open or replace a direct rollout review for an active publication (producer team or admin). |
| `POST` | `/api/v1/contracts/{id}/rollout/respond` | Submit a consumer response (`approved`\|`blocked`, optional signed `attestations`) to an active direct rollout review. |
| `GET` | `/api/v1/changesets/{id}/release` | Read the published decision. Request `?phase=proposed` for the original proposal. A pending or withdrawn review has no publication. |
| `GET` | `/api/v1/releases/{id}` | Read a receipt by its audit event ID. See [verification](../guides/release-gates.md#5-offline-receipt-verification-release-verify). |
| `POST` | `/api/v1/diff` | Stateless protocol-native + SLO diff between `old_spec`/`new_spec` and optional `old_guarantees`/`new_guarantees`. |

Pass `"include_evidence": true` on a check to include links, observations and field exclusions. The extra output leaves the check token unchanged. A new proposal or publication returns a `receipt` reference with `id` and `sha256`. A ChangeSet detail response can contain `proposal_receipt` and `publication_receipt`. Each receipt records the decision in the same transaction as its audit event. A lookup returns 404 if that phase has no record, including historical releases made before receipts. Never substitute today's topology. A checksum mismatch returns 409 `RECEIPT_INVALID`.

Specify `?environment=staging` on check or publish to resolve a service ID or name within staging. A missing match returns 404. The CLI sends the manifest environment when supplied. Use `--environment` to select it explicitly for `check`, `publish` or `changeset ack`.

Each version belongs to a single revision of an interface. If an edit requests a version already published on that interface, check and publish return HTTP 409 `CONTRACT_VERSION_EXISTS` before opening a review. This includes deprecated versions. Choose an unused version and recheck. A checked submission whose version was taken after the check returns `CHECK_STALE`. An ordinary retry of the unchanged active contract remains a no-op. A different implementation can be [reviewed explicitly](#review-a-producer-build).

To protect a draft, include the active contract's ID as `expected_contract_id` on the interface submission. Use the returned `check_token` on the publish request with the same submission. If you receive `CHECK_STALE`, fetch the current contract and reconcile edits before checking again. Submitting `guarantees` replaces the entire object, including `custom`. Use `preserve_guarantees: true` without a `guarantees` object when changing only the specification.

In the browser, **Recheck latest** keeps the newest values for fields you did not edit. If both publishers changed the same field, choose which value to keep. The specification is one field. To combine two source edits, copy the changes into your draft before rechecking. Review the updated diff and impact before publishing.

Provide `source_ref` for a PR or branch and `commit_sha` for the Git revision containing the submitted contracts. The CLI accepts both with `tessera publish --ref "$PR_URL" --commit-sha "$(git rev-parse HEAD)"`. The revision follows the proposal through approval or an impact refresh. A rebase produces a merged document, so its replacement keeps the source reference and leaves the commit blank. Earlier reviews without a recorded revision also leave it blank.

### Check a Proposed Contract Change (`POST /api/v1/services/{id}/check`)

```bash
curl -s -X POST http://localhost:9440/api/v1/services/orders-api/check \
  -H "Content-Type: application/json" \
  -d '{
    "interfaces": [
      {
        "interface_name": "orders-grpc",
        "protocol": "grpc",
        "raw_spec": "syntax = \"proto3\";\npackage orders.v1;\nmessage GetOrderRequest { string order_id = 1; }\nmessage Order { string order_id = 1; sint64 total_cents = 3; }\nservice OrderService { rpc GetOrder(GetOrderRequest) returns (Order); }",
        "guarantees": {
          "latency_p99_ms": 120,
          "availability_pct": 99.95
        }
      }
    ]
  }' | jq
```

Response:

```json
{
  "service_id": "svc-orders",
  "service_name": "orders-api",
  "safe_to_ship": false,
  "requires_proposal": true,
  "change_type": "major",
  "summary": "Breaking change on orders-api impacts 1 downstream service(s) — requires atomic ChangeSet approval",
  "changes": [
    {
      "interface_name": "orders-grpc",
      "protocol": "grpc",
      "current_version": "1.0.0",
      "proposed_version": "2.0.0",
      "diff": {
        "protocol": "grpc",
        "is_breaking": true,
        "change_type": "major",
        "breaking_count": 1
      }
    }
  ],
  "affected_services": [
    {
      "service_name": "fulfillment-worker",
      "owner_team_name": "Commerce Core",
      "affected_operations": ["orders.v1.OrderService/GetOrder"],
      "observed_calls": 1890,
      "blocking": true
    }
  ]
}
```

### Review a producer build

Use this when the application behavior may change under an unchanged
specification. The three clients express the same intent differently.

| Client | How to request review |
| --- | --- |
| CLI | `tessera check --review-build --head "$REVISION"` with the service and spec arguments |
| MCP | `tessera_check_contract` with `review_commit` and the complete candidate |
| REST | `review_build: true` and `commit_sha` on both the check and publication requests |

Use a full lowercase Git commit ID. Supply the spec from that revision.
The server cannot inspect the producer checkout. Each submitted interface
requires an active baseline. The [build review rules](../concepts/changesets.md#when-only-the-implementation-changes)
describe which conditions apply.

In this example, the caller has a protected producer credential, an exact
service ID, the deployed contract ID for the `orders` interface and an
`orders.json` spec at the repository root. Set `TESSERA_URL` to the
trusted registry origin. Use a private working directory for the request
and response files. The commands below assume Bash and jq.

```bash
review_dir=$(mktemp -d)
git show "$REVISION:orders.json" >"$review_dir/orders.json"
jq -n --arg revision "$REVISION" --arg baseline "$DEPLOYED_CONTRACT" \
  --rawfile spec "$review_dir/orders.json" '{
    review_build: true,
    commit_sha: $revision,
    interfaces: [{
      interface_name: "orders", protocol: "openapi",
      expected_contract_id: $baseline,
      preserve_guarantees: true, raw_spec: $spec
    }]
  }' >"$review_dir/submission.json"

endpoint="${TESSERA_URL%/}/api/v1/services/$SERVICE_ID"
printf 'X-API-Key: %s\n' "$PRODUCER_KEY" |
  curl -fsS --header @- -H 'Content-Type: application/json' \
    --data-binary "@$review_dir/submission.json" "$endpoint/check?view=compact" \
    >"$review_dir/check.json"
jq -e --arg revision "$REVISION" 'select(.reviewed_commit == $revision) |
  {reviewed_commit, requires_proposal, safe_to_ship, coverage_gaps,
   required: [.affected_services[]? | select(.blocking) | .service_name]}' \
  "$review_dir/check.json"
```

Stop if a command fails or `reviewed_commit` is absent or different.
Verify the baseline and required consumers independently. In particular,
an older server may ignore unknown fields. A `commit_sha` on its own
only records provenance.

### Publish Contracts (`POST /api/v1/services/{id}/publish`)

The next call **can publish immediately**. Run it only after reviewing
the check and obtaining publication authority. To try a full release
without writing to a shared registry, use the
[disposable example](../getting-started/missing-orders.md).

```bash
jq -e --arg revision "$REVISION" --slurpfile check "$review_dir/check.json" '
  select(.commit_sha == $revision and $check[0].reviewed_commit == $revision) |
  ($check[0].check_token | select(type == "string" and length > 0)) as $token |
  . + {check_token: $token}' "$review_dir/submission.json" \
  >"$review_dir/publish.json" &&
printf 'X-API-Key: %s\n' "$PRODUCER_KEY" |
  curl -fsS --header @- -H 'Content-Type: application/json' \
    --data-binary "@$review_dir/publish.json" "$endpoint/publish?view=brief"
```

Inspect `action` and the returned IDs. A new proposal returns HTTP 202.
A new publication returns HTTP 201. An identical active submission or a
reused pending proposal can return HTTP 200. On `CHECK_STALE`, fetch the
latest state and review the change again. Keep `review_build` and the
checked inputs intact on publication.

---

## Topology, Blast Radius, Drift & Dependencies

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/topology` | Full service topology graph (`nodes` + aggregated `edges`). Query params: `team_id`, `environment`. |
| `GET` | `/api/v1/topology/blast-radius/{id}` | Direct & transitive downstream BFS blast radius. Query params: `operation`, `depth` (default `5`). |
| `GET` | `/api/v1/topology/drift` | Reconcile contracts vs. live OTLP traffic (`shadow_operation`, `zombie_operation`, `undeclared_consumer`, `stale_dependency`, `slo_breach`). Query param: `service_id`. |
| `GET` | `/api/v1/dependencies` | List dependency edges. Query params: `consumer_service_id`, `producer_service_id`. |
| `POST` | `/api/v1/dependencies` | Upsert a dependency by consumer, producer, interface, operation and source. Omitting `used_fields` keeps the previous projection. Send `[]` to include all fields. Returns the stored edge with its stable ID. |
| `GET` | `/api/v1/dependencies/{id}/agreement` | Read `terms` and `sha256` for a [standing declaration](../guides/release-gates.md#caller-trace-standing-agreement-checks). Use the exact declaration ID. Inferred links and retired operations cannot supply a pin. |
| `POST` | `/api/v1/dependencies/{id}/release-condition` | Consumer team only. Send `expected_updated_at` and a [trigger](../concepts/changesets.md#consumer-release-conditions). Signed triggers also require `verification_key`, the 32-byte Ed25519 public key in padded standard base64. To change or remove a signed condition, include `expected_condition_id`. A stale ID returns HTTP 409 `CONDITION_STALE`. |
| `DELETE` | `/api/v1/dependencies/{id}` | Delete a dependency edge (`write` scope for the consumer team's own `declared` dependencies; `admin` scope for `otlp` or `static` edges). Pass the row's URL-encoded `updated_at` as the `expected_updated_at` query parameter to reject a stale deletion. |

Scanned services can include `runtime_needs.route_locations`, a map from registered HTTP operations to repository-relative source locations such as `src/orders/routes.py:42`. A source registration can exist without an active contract. The service page shows these separately.

Use the producer's `interface_id` when two interfaces expose the same operation. For instance, a caller can depend on `price` in the public API and only `id` in the internal API. Omitting the ID creates or updates a separate declaration covering every matching interface. Keep the same interface ID when editing. List responses include `consumer_service_name`, `producer_service_name` and the `interface_name` for a known interface. When an observed path matches an active contract, `contract_operation_key` identifies the operation. For example, the observed `GET /items/42` can link to `GET /items/{id}` without putting the item ID in a dashboard URL.

Observed dependencies include `declaration_id` when an active declaration covers the call. An interface-specific declaration covers traffic attributed to that interface, including an operation with only one possible owner. If the operation is shared and the trace supplies no interface, Tessera leaves the call unscoped. A service-wide declaration can cover it. Review the caller before widening the scope.

The graph reports `undeclared` on each operation and on any connection containing an undeclared call. Drift findings retain the observed interface when available. When Tessera cannot safely promote a call, the optional `promotion_issue` explains what to check. For example, a request matching two equally specific templates needs an explicit route selection.

For declarations, send `expected_updated_at` with the timestamp from the current row to guard an edit, or an empty string to create only. A conflicting edit returns HTTP 409 with `DECLARATION_STALE`. Reload the declaration and reconcile your changes before saving.

The REST API records successful declaration writes, promotions and removals as `dependency.declared`, `dependency.promoted` and `dependency.deleted`. Each event and its change commit together. Use `GET /api/v1/audit?entity_type=dependency&entity_id=<id>` to see the history, including the fields at deletion.

When upgrading a database with the older four-column dependency key, back it up and stop older writers before starting the new binary. The upgrade preserves existing IDs and discovery origins. Earlier writes may already have replaced a declaration for another interface. Check those operations and restore any missing declarations.

```bash
# Register a field-aware consumer dependency
curl -s -X POST http://localhost:9440/api/v1/dependencies \
  -H "Content-Type: application/json" \
  -d '{
    "consumer_service_id": "checkout-svc",
    "producer_service_id": "orders-api",
    "operation_key": "GET /orders/{id}",
    "used_fields": ["id", "status", "total_cents"],
    "source": "declared"
  }' | jq

# Query blast radius & drift
curl -s "http://localhost:9440/api/v1/topology/blast-radius/orders-api?depth=4" | jq
curl -s "http://localhost:9440/api/v1/topology/drift?service_id=orders-api" | jq
```

---

## Auto-Discovery & Git Repository Sync

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/repos` | List registered Git repositories and their sync status. |
| `POST` | `/api/v1/repos` | Register a Git repository for background polling & discovery. |
| `GET` | `/api/v1/repos/{id}` | Fetch details of a connected repository. |
| `PATCH` | `/api/v1/repos/{id}` | Update branch, polling interval, credentials, or enabled flag. |
| `DELETE` | `/api/v1/repos/{id}` | Disconnect a repository (`admin` scope). |
| `POST` | `/api/v1/repos/{id}/sync` | Trigger an immediate Git clone/pull and discovery sync. |
| `POST` | `/api/v1/discover/scan` | Scan a local directory path for `tessera.yaml`, Docker Compose, K8s manifests, API specs, and `CODEOWNERS`. |
| `POST` | `/api/v1/discover/relink` | Rebuild cross-repository links from stored outbound calls and remove stale links. Requires an administrator. |
| `POST` | `/api/v1/discover/docker` | Inspect running containers with the server’s Docker CLI. Set `auto_import` to true to save the topology. Requires an administrator. |
| `POST` | `/api/v1/discover/k8s` | Use the server’s kubectl to inspect workloads and Services. Defaults to the current `context` and all namespaces. Supply `namespace` to narrow the scan and `auto_import` to persist results. Requires an administrator. |
| `POST` | `/api/v1/discover/k8s/snapshot` | Replace the derived Kubernetes map for one namespace using `tessera discover k8s --import-local`. Requires an administrator. |
| `POST` | `/api/v1/discover/promote-edge` | Create a declaration from an observed or inferred call. Include `interface_id` to limit the scope. A duplicate returns HTTP 409 and preserves existing fields. |
| `POST` | `/api/v1/discover/simulate-trace` | Emit synthetic OTLP spans into Tessera to test live topology & drift workflows. |

```bash
# Register and sync a Git repository
curl -s -X POST http://localhost:9440/api/v1/repos \
  -H "Content-Type: application/json" \
  -d '{
    "name": "acme-microservices",
    "url": "https://github.com/acme/microservices.git",
    "branch": "main",
    "sync_interval_seconds": 300
  }' | jq

curl -s -X POST http://localhost:9440/api/v1/repos/<repo-id>/sync | jq

# Promote an observed OTLP edge to declared
curl -s -X POST http://localhost:9440/api/v1/discover/promote-edge \
  -H "Content-Type: application/json" \
  -d '{
    "consumer_service_id": "fulfillment-worker",
    "producer_service_id": "orders-api",
    "operation_key": "GET /orders/{id}"
  }' | jq
```

Promotion uses the producer's active operations. A request such as `GET /orders/42` is stored under `GET /orders/{id}` when that is the unique best match. If routes tie, select an interface or supply its template explicitly. If no active operation matches, check the producer's contract for a missing route. Before a producer publishes any operations you can declare a key directly. To revise a declaration, use `POST /api/v1/dependencies` with its current timestamp.

---

## Atomic ChangeSets & Consumer Acknowledgments

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/changesets` | Filter by `participant_id` for an exact producer or affected consumer ID, or `service_id` for the producer alone. Combine with `q` to search metadata, interfaces, consumers and migration steps, and `status` (`pending`\|`published`\|`withdrawn`). Filters apply before `limit` and `offset`. |
| `GET` | `/api/v1/changesets/{id}` | Get a ChangeSet, recorded `acknowledgments` and an optional `conflict` with `code` and `message`. A stale proposal returns 409 on approval or force publication. |
| `GET` | `/api/v1/services/{id}/pending-reviews` | List pending proposals that named this exact consumer ID when opened. Each item includes `consumer.required_at_proposal` and the latest response if present. Pass `limit` (1–200, default 10) and continue with `after_id` set to `next_after_id`. Newly discovered callers may be absent. |
| `GET` | `/api/v1/changesets/{id}/consumers/{consumerID}` | Reassess a proposal for one exact consumer ID. Check `state`, `next_action` and `impact`. Only current assignments include `previous_response_id`. An approval can publish immediately if `approval_can_publish` is true. Other responses can change that result after the read. The browser requests `?view=editor` for the selected consumer’s `saved_response`, including notes. |
| `POST` | `/api/v1/changesets/{id}/acknowledge` | Submit a consumer response (`approved`\|`ready`\|`migrating`\|`blocked`). A required consumer can reserve publication for the producer with `ready`. To send or replace `ready`, include `expected_acknowledgment_id` with the current response ID or `none`. Ordinary approvals can publish immediately. |
| `POST` | `/api/v1/changesets/{id}/approve-with-evidence` | Submit the acknowledgment fields with `approved` or `ready` and `attestations`, an array of JSON statements from `tessera release attest`. Use this endpoint for signed approvals so older servers reject the request. Never fall back to unsigned approval. |
| `POST` | `/api/v1/changesets/{id}/finalize` | Publish as the producer team. Send `{"finalization_token":"…"}` using the value from `next_action` after reviewing all responses. Requires every blocking consumer's consent, at least one `ready` and no unresolved traffic gaps. On 409 review the new state. Use `?view=brief` for contract IDs and the publication receipt reference. |
| `POST` | `/api/v1/changesets/{id}/force-publish` | Bypass remaining pending acknowledgments (`reason` required, audit-logged). |
| `POST` | `/api/v1/changesets/{id}/withdraw` | Cancel a pending ChangeSet as the producer team or an administrator. |
| `POST` | `/api/v1/changesets/{id}/refresh` | Replace a review after a change in consumer impact. The producer team or an administrator can request a refresh. On authenticated requests the key identifies the actor. Returns `201` with `{"changeset": ...}` and a new ID. |
| `POST` | `/api/v1/changesets/{id}/rebase/preview` | Preview a three-way OpenAPI merge for a stale ChangeSet (`CHANGESET_STALE`), returning merged specs, overlap conflicts, and a `rebase_token` when ready. |
| `POST` | `/api/v1/changesets/{id}/rebase` | Apply a checked rebase (`rebase_token` required), withdrawing the stale ChangeSet and opening a fresh pending replacement in one transaction. |

Checks and pending review details list any observed operations with missing consumer identities in `coverage_gaps`. Each affected service can include `migration_steps` with `interface_name`, `operation`, `code`, `path`, optional `field_path`, `message` and `action`. Review detail can include `conflict.details` with `kind` (`added`, `removed`, `changed` or `baseline`), `name` and `summary`.

Only `CHANGESET_IMPACT_CHANGED` can be refreshed. Refresh returns `409` for unchanged scope (`CHANGESET_CURRENT`), a newer contract (`CHANGESET_STALE`), a closed review (`CHANGESET_NOT_PENDING`) or an existing replacement (`CHANGESET_ALREADY_PENDING`). A successful refresh withdraws the old review and keeps its approvals on the old ID. [Review lifecycle](../concepts/changesets.md#when-a-review-stalls)

Before responding, read the review and find the acknowledgment for your consumer. Send its `id` as `expected_acknowledgment_id`, or `"none"` if the consumer has yet to respond. Every accepted response gets a new ID, returned as `acknowledgment_id`. A concurrent response from that consumer causes HTTP 409 `ACKNOWLEDGMENT_STALE`. Read the new notes and decision before trying again. Other consumers can respond independently. Consumers with release conditions must include this field. Older clients can omit it for ordinary responses.

For [signed checks](../guides/release-gates.md#2-require-signed-consumer-checks), submit exactly one proof per distinct required key. The server checks each signature against the original proposal, the current consumer and the previous response. An invalid signature returns HTTP 400. A mismatched revision can return HTTP 409 `ATTESTATION_STALE`. The server records the statements in the acknowledgment event and publication receipt. Keep private keys and report contents outside Tessera.

The CLI shows the current value in `tessera changeset show <id>`. Pass it to `tessera changeset ack <id> --consumer checkout-svc --response approved --if-response <ID-or-none>`.

For an **unsigned** condition, this example records `ready` for the first
time. Set `CONSUMER_ID` and `CHANGESET_ID` from the current assignment.
Check that `previous_response_id` is `none`. Run with the consumer's
credential only after it has reviewed the proposal. A producer credential
cannot act on another team's behalf.

```bash
response_dir=$(mktemp -d)
review_url="${TESSERA_URL%/}/api/v1/changesets/$CHANGESET_ID"
jq -n --arg consumer "$CONSUMER_ID" '{
  consumer_service_id: $consumer,
  expected_acknowledgment_id: "none", response: "ready"
}' >"$response_dir/ready.json"
printf 'X-API-Key: %s\n' "$CONSUMER_KEY" |
  curl -fsS --header @- -H 'Content-Type: application/json' \
    --data-binary "@$response_dir/ready.json" "$review_url/acknowledge?view=brief"
```

Save `acknowledgment_id`. If readiness changes while the review is
pending, the consumer can submit `blocked` with that ID and an explanation
in `notes`. Any replacement invalidates a previously issued producer
confirmation token. For signed conditions use `approve-with-evidence` and
bind the proof to the expected response ID. See
[how to withdraw readiness](../getting-started/missing-orders.md#put-the-decision-in-the-hands-of-the-consumer).

An administrator may use `force-publish` with a nonempty `reason`.
The override remains distinguishable in the publication and audit log.
It cannot satisfy the ordinary release verifier.

---

## Audit Log, API Keys & Webhooks

Team responses expose `has_slack_webhook`. Webhook responses return only the URL origin and omit signing secrets. Use the full URL when creating a webhook.

| Method | Path | Description |
|---|---|---|
| `GET` | `/api/v1/audit` | Query append-only audit events. Query params: `entity_type`, `entity_id`, `action`, `limit`, `offset`. |
| `GET` | `/api/v1/api-keys` | List API keys (prefix & metadata only; hashes are never exposed). Scoped to the caller's team for non-admin keys; admins may pass `?team_id=`. |
| `POST` | `/api/v1/api-keys` | Create an API key (admin only, `name` and `team_id` required; optional `scopes`, `agent_name`, `agent_framework`, `expires_at`). Returns plaintext `token` (`tsr_...`) **once**. |
| `DELETE` | `/api/v1/api-keys/{id}` | Revoke an API key (`admin` scope). |
| `GET` | `/api/v1/webhooks` | List configured webhooks and Slack targets. Query param: `team_id`. |
| `POST` | `/api/v1/webhooks` | Register an HMAC-signed webhook (`kind: "webhook"`) or Slack Block Kit endpoint (`kind: "slack"`). |
| `DELETE` | `/api/v1/webhooks/{id}` | Delete a webhook (`admin` scope). |

```bash
# Create a scoped CI / agent API key
curl -s -X POST http://localhost:9440/api/v1/api-keys \
  -H "Content-Type: application/json" \
  -d '{
    "name": "orders-ci",
    "team_id": "<team-id>",
    "scopes": ["read", "write"],
    "agent_name": "github-actions",
    "agent_framework": "ci"
  }' | jq

# Register an HMAC-SHA256 signed webhook
curl -s -X POST http://localhost:9440/api/v1/webhooks \
  -H "Content-Type: application/json" \
  -d '{
    "kind": "webhook",
    "url": "https://hooks.example.com/tessera",
    "secret": "whsec_super_secret",
    "events": ["changeset.created", "changeset.resolved", "contract.force_published"]
  }' | jq
```

### Webhook Signature Verification

Every generic webhook request includes:

- `X-Tessera-Event`: Event type (`changeset.created`, `changeset.resolved`, `contract.published`, `contract.force_published`)
- `X-Tessera-Signature`: `sha256=<hex-encoded HMAC-SHA256 of raw request body>`
- `User-Agent`: `Tessera/2.0`
