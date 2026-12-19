# Release Governance & Signed Checks

Schema diffs catch structural regressions, but teams often need stronger guarantees before deploying:

- **Additive changes** (like a new optional field or enum value) can still break strict consumers.
- **Implementation-only changes** (like pagination cursors or rounding rules) leave the OpenAPI file untouched.
- **Skipped versions** can deploy `C` straight over `A` even though `B` broke compatibility in between.
- **Rolling deployments** serve old and new builds side by side.

Tessera's shared registry lets consumer teams attach **release conditions**, sign **Ed25519 test attestations**, pin **deployment policies**, and verify **live rollout gates** right before deploy.

| Stage | Goal | Key Command |
|---|---|---|
| **1. Consumer terms** | Require review (or a signed test) for changes to an operation or interface | `tessera dependency condition` |
| **2. Signed check** | Cryptographically bind passing JUnit tests, commits, and artifacts to a proposal | `tessera release attest` / `verify-check` |
| **3. Publication** | Publish only the exact checked revision (including unchanged-spec build reviews) | `tessera check --review-build` / `publish --check-token` |
| **4. Pre-deploy gate** | Recheck live registry state, deployed baselines, policy digest, and current holds | `tessera release policy` / `plan` / `gate` |
| **5. Direct rollout** | Review a skipped version or post-publication condition without republishing | `tessera release rollout preview` / `propose` / `respond` |

[Try five deployment scenarios in the interactive demo](../last-page.html#verify) or follow the [Missing Orders lab](../getting-started/missing-orders.md) end to end.

---

## 1. Require Consumer Review

A consumer team can require its own approval on a specific operation or interface—even for backward-compatible changes.

With `TESSERA_URL` set and `TESSERA_API_KEY` set to the **consumer team's write key**:

```sh
# 1. Inspect existing declarations or declare the dependency
tessera dependency list --consumer "$CONSUMER_ID" --producer "$PRODUCER_ID" -f json
tessera dependency declare --consumer "$CONSUMER_ID" --producer "$PRODUCER_ID" \
  --interface "$INTERFACE_ID" --operation 'GET /orders' -f json

# 2. Attach an unsigned release condition (use updated_at from above)
tessera dependency condition "$DECLARATION_ID" \
  --trigger operation_change \
  --if-updated-at "$UPDATED_AT"
```

- Use `--trigger interface_change` to require review on any edit to that interface.
- Use `--trigger off` before deleting the declaration.
- Stale timestamps return `DECLARATION_STALE`. Changing a condition invalidates any pending review whose requirements changed.

See [Consumer release conditions](../concepts/changesets.md#consumer-release-conditions) for the full trigger matrix.

---

## 2. Require Signed Consumer Checks

When a downstream CI test job and a consumer owner must both sign off, use a **signed trigger** (`signed_operation_change` or `signed_interface_change`) backed by an Ed25519 key pair controlled strictly by the consumer team.

### Set Up the Verification Key

Provision an Ed25519 private key (unencrypted PKCS#8 PEM) inside the consumer's protected CI job—never in source control, logs, or agent context. Register the matching public key (PKIX PEM) on the declaration:

```sh
tessera dependency condition "$DECLARATION_ID" \
  --if-updated-at "$UPDATED_AT" \
  --trigger signed_operation_change \
  --verification-key billing.pub.pem
```

To rotate a key, switch triggers, or remove a signed condition, also pass `--if-condition "$CONDITION_ID"` (from `tessera dependency list`). Keep all registry servers upgraded to a version supporting signed triggers while signed rules exist.

### Sign a Test Report (`release attest`)

1. Fetch the open proposal receipt and save its SHA-256 independently as `PROPOSAL_SHA256`:
   ```sh
   tessera release show --changeset "$REVIEW_ID" --proposed -f json > proposal.json
   ```
2. Run the consumer's tests against the producer's candidate revision and artifacts.
3. In the consumer's trusted signing job, sign the JUnit XML report:
   ```sh
   tessera release attest --file proposal.json --sha256 "$PROPOSAL_SHA256" \
     --consumer "$BILLING_ID" --if-response "$PREVIOUS_RESPONSE_ID" \
     --commit "$PRODUCER_GIT_SHA" --spec public=orders.yaml \
     --report invoices.xml --junit-test 'billing.orders#test_invoice' \
     --private-key "$SIGNING_KEY_FILE" > check.json
   ```

- `--if-response`: Pass `"none"` for the consumer's first response, or the previous `acknowledgment_id` when updating.
- `--spec NAME=FILE`: Optional; repeat for every submitted interface (including bundled `.proto` files) to bind exact spec bytes.
- `--junit-test 'classname#name'`: Requires each named case to appear **exactly once** and pass, rejecting failures, skips, errors, or retry markers anywhere in the report (max 64 MiB XML, depth ≤64). For non-JUnit formats, pass `--assert-passed` after external verification.

### Verify Offline and Approve

Before approving, the consumer owner verifies the signature and JUnit report offline:

```sh
tessera release verify-check --file proposal.json --sha256 "$PROPOSAL_SHA256" \
  --trusted-key "$BILLING_ID=billing.pub.pem" \
  --report invoices.xml --junit-test 'billing.orders#test_invoice' \
  --attestation check.json --if-response "$PREVIOUS_RESPONSE_ID"
```

Then submit the verified attestation with the consumer team's API key (`approved` can publish immediately; `ready` waits for [producer confirmation](../concepts/changesets.md#reserve-publication-for-the-producer)):

```sh
tessera changeset ack "$REVIEW_ID" --consumer "$BILLING_ID" \
  --response ready --if-response "$PREVIOUS_RESPONSE_ID" --attestation check.json
```

Only the signed statement and report digest travel to the server; keep the raw JUnit report with the consumer.

---

## 3. Cover Rolling Deployments & Build Artifacts

A passing test against one commit isn't enough when multiple builds serve live traffic or a commit is rebuilt into a new image.

### Pin Deployed Consumer Commits & Per-Build Test Cases

Have the consumer's test suite embed each tested reader's full lowercase Git SHA in its JUnit case name, then bind every active consumer commit at signing **and** at deployment:

```sh
# During signing (consumer CI) — only list commits actually tested in this report
tessera release attest ... \
  --consumer-commit "$OLD_BILLING_SHA" \
  --consumer-commit "$NEW_BILLING_SHA" \
  --junit-per-commit 'billing.orders#reads refunded [{commit}] from {producer}'

# During verification & deploy gate (independent deployment inventory)
tessera release gate ... \
  --require-consumer-commit "$BILLING_ID=$OLD_BILLING_SHA" \
  --require-consumer-commit "$BILLING_ID=$NEW_BILLING_SHA" \
  --junit-per-commit 'billing.orders#reads refunded [{commit}] from {producer}'
```

Tessera expands `{commit}` once per requested consumer build (up to 32) and `{producer}` from the receipt's producer commit. Every expanded case must appear once and pass.

### Check Overlapping Server Revisions

During a rolling upgrade or database migration, requests can hit both old and new producer instances. Add `--serving-commit "$LIVE_API_SHA"` (up to 32 revisions) and include `{serving}` in `--junit-per-commit`:

```sh
--serving-commit "$LIVE_API_SHA" \
--junit-per-commit 'jobs#retry after {producer} served by {serving} read by {commit}'
```

Tessera automatically includes the candidate alongside every `--serving-commit`, requiring a distinct passing case for every `(serving, consumer)` pair.

### Pin Tested Producer Artifacts

To guard against a commit being rebuilt into a different binary or container image, bind exact SHA-256 artifact digests (up to 16 named artifacts):

```sh
# At signing
--producer-artifact "api=sha256:$TESTED_IMAGE_SHA" \
--producer-artifact "migration=sha256:$TESTED_MIGRATION_SHA" \
--junit-test 'orders#invoice {artifact:api} {artifact:migration}'

# At verification & deploy gate (derived from deploy job's immutable inputs)
--require-producer-artifact "api=sha256:$IMAGE_TO_SHIP" \
--require-producer-artifact "migration=sha256:$MIGRATION_TO_RUN" \
--junit-test 'orders#invoice {artifact:api} {artifact:migration}'
```

---

## 4. Review a Build With an Unchanged Spec

When implementation behavior changes without editing the API spec, a normal `publish` returns `no_change`. Use `--review-build` with `--head` (full lowercase Git SHA) to apply all active consumer conditions on those interfaces:

```sh
tessera check --service jobs --spec api.yaml --interface rest \
  --base "$DEPLOYED_SHA" --head "$CANDIDATE_SHA" --review-build -f brief > verdict.json

tessera publish --service jobs --spec api.yaml --interface rest \
  --head "$CANDIDATE_SHA" --review-build \
  --check-token "$(jq -er '.check_token' verdict.json)" -f brief
```

Every submitted interface must have an active baseline. An unchanged spec advances the patch version on publication. At deployment, pass `--require-build-review --head "$CANDIDATE_SHA"` to require an approved condition from an independent consumer team on every published interface.

In MCP, pass `review_commit` to `tessera_check_contract`; in REST, send `review_build: true` and `commit_sha` (see [REST API: Review a producer build](../api/reference.md#review-a-producer-build)).

---

## 5. Offline Receipt Verification (`release verify`)

Save the contract ID and `receipt.sha256` from your trusted publication job—never trust a digest read out of the untrusted file itself. Then verify offline:

```sh
tessera release show --contract "$CONTRACT_ID" -f json > receipt.json

tessera release verify --file receipt.json \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --require-authenticated --require-baseline \
  --commit "$GIT_SHA" --spec orders.yaml --consumer "$BILLING_ID"
```

- For multi-interface atomic publications, repeat `--spec NAME=FILE` for **every** interface (add `--head "$GIT_SHA"` to read specs and `.proto` imports directly from Git).
- `--require-authenticated` rejects unauthenticated demos and requires recorded credentials for publisher and approvers.
- `--require-baseline` rejects initial publications and unreadable baselines.
- `--require-producer-confirmation` rejects automatic publication and admin overrides, requiring explicit `ready` + producer `finalize`.

See the hands-on [Verify a release offline](verify-receipt.md) lab.

---

## 6. Live Pre-Deployment Gate (`release gate`)

A historically valid receipt can go stale if another version shipped, a new consumer appeared, or a condition changed. Run `tessera release gate` in your protected deployment job right before rollout:

```sh
tessera release gate --service "$ORDERS_ID" --environment production \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --from-contract "$DEPLOYED_ORDERS_CONTRACT_ID" \
  --require-authenticated --require-baseline \
  --commit "$GIT_SHA" --spec orders.yaml \
  --trusted-key "$BILLING_ID=billing.pub.pem" --report invoices.xml \
  --junit-test 'billing.orders#test_invoice' \
  -f json
```

- **Pin what is actually running**: Supply one `--from-contract <id>` per updated interface and one `--initial-interface <name>` per newly added interface. If production is running `A` and you try to deploy `C` (reviewed from `B`), the gate stops on baseline mismatch.
- **Match every published source**: Repeat `--spec NAME=FILE` (plus `--head "$GIT_SHA"` when reading from Git) so all contracts in the atomic publication are verified.

### Pin a Reusable Deployment Policy (`release policy` & `release plan`)

Keep static requirements (keys, test selectors, required flags, standing agreements) in a reviewed JSON policy file (up to 256 KiB, max 32 checks) and store its SHA-256 (`policy_sha256`) in protected CI config:

```json
{
  "version": 1,
  "service_id": "orders",
  "environment": "production",
  "require": ["authenticated", "baseline", "git_source", "producer_confirmation"],
  "checks": [
    {
      "consumer_id": "billing",
      "verification_key": "Z+uaRJclgryValENarjuJBoHmZ+yEoUbaFon0GNmdTM=",
      "junit_per_commit": ["orders#paid receipt {commit} from {producer} {artifact:api}"]
    }
  ]
}
```

```sh
# 1. Inspect and hash the policy offline
tessera release policy orders.json -f json

# 2. Expand required JUnit case names before running tests (add --report to check XML)
tessera release plan orders.json --policy-sha256 "$APPROVED_POLICY" \
  --commit "$GIT_SHA" --require-consumer-commit "$BILLING_ID=$BILLING_SHA" \
  --require-producer-artifact "api=sha256:$IMAGE_DIGEST" -f json

# 3. Enforce at deployment
tessera release gate --policy orders.json --policy-sha256 "$APPROVED_POLICY" \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --from-contract "$DEPLOYED_CONTRACT" --head "$GIT_SHA" --spec orders.yaml \
  --report billing.xml --require-consumer-commit "$BILLING_ID=$BILLING_SHA" \
  --require-producer-artifact "api=sha256:$IMAGE_DIGEST" -f json
```

Supported `require` entries: `authenticated`, `baseline`, `producer_confirmation`, `build_review`, `spec`, `git_source`, `breaking_callers`, `breaking_traces`, `caller_conditions`, `freeze_callers`. Optional top-level fields: `max_breaking_trace_age` (e.g. `"24h"`) and `agreements` (`["DECLARATION_ID=SHA256"]`).

### Caller, Trace & Standing Agreement Checks

Add these flags to `release gate` (or include them in the policy file) for stricter runtime evidence:

| Flag | What It Enforces |
|---|---|
| `--freeze-callers` | Stops deployment if new specific consumers or increased unconfirmed server spans appeared since publication. |
| `--require-caller-conditions` | Requires every named active caller on changed operations to have its own release condition. |
| `--require-breaking-callers` | Requires at least one active, specific consumer link for every breaking operation (also works on `tessera check`). |
| `--require-breaking-traces` | Requires at least one linked OTLP client+server span per breaking operation (also works on `tessera check`). |
| `--max-breaking-trace-age 24h` | Implies `--require-breaking-traces` and checks the newest linked server span end time per breaking operation. |
| `--require-agreement ID=SHA256` | Verifies that a standing declaration (from `tessera dependency inspect ID`) and its terms/condition remain unchanged, even on untouched operations (up to 32). |

### Common Registry Holds

| Hold Code | What Happened / Next Step |
|---|---|
| `superseded` | A newer contract shipped on this interface. Check the active contract ID against your build record. |
| `rollout_required` | A direct rollout review is open or required. Verify with `--rollout-sha256`. |
| `new_consumer` / `impact_changed` | New caller or changed usage since publication. Inspect the caller and open a direct rollout review if needed. |
| `conditions_changed` / `scope_removed` | A consumer changed or removed its release condition after publication. Confirm with the consumer team before proceeding. |
| `producer_transferred` / `consumer_transferred` | Team ownership changed. Obtain a fresh decision from the new owner. |
| `unidentified_callers` | Observed server spans lack a linked caller. Investigate trace propagation or declare the consumer. |

---

## 7. Direct Rollout Reviews (Skipped Versions & Post-Publish Holds)

When production skipped a version (`A -> C`) or a consumer added a condition after publication, open a **direct rollout review** for the exact `(deployed -> active)` step without republishing contracts.

> **Important:** Opening a direct rollout review puts the entire atomic publication on hold (`rollout_required`) until the rollout review is approved and pinned via `--rollout-sha256`.

### Producer: Preview and Propose

```sh
tessera release rollout preview --contract "$CONTRACT_ID" \
  --from-contract "$DEPLOYED_ORDERS_CONTRACT_ID" -f json

tessera release rollout propose --contract "$CONTRACT_ID" \
  --from-contract "$DEPLOYED_ORDERS_CONTRACT_ID" \
  --sha256 "$RECEIPT_SHA256" --scope-sha256 "$SCOPE_SHA256" \
  --if-review none
```

(To supersede an existing rollout review, pass its `review_sha256` to `--if-review` instead of `none`.)

### Consumer: Inspect, Sign, and Respond

```sh
tessera release rollout show --contract "$CONTRACT_ID" --proposal > proposal.json

# Sign against this rollout proposal if a signed condition applies, then respond:
tessera release rollout respond approved --contract "$CONTRACT_ID" \
  --consumer "$BILLING_ID" --proposal-sha256 "$PROPOSAL_SHA256" \
  --if-response none --attestation proof.json
```

### Deployer: Pin the Review & Reconstruct History

Pass `--rollout-sha256 "$REVIEW_SHA256"` to `tessera release gate` alongside all original deployment pins. Record `rollout_event_id` and `review_sha256` from the passing gate in your deploy log.

To audit an earlier deployment offline—even after later blocks or new versions—archive the exact point-in-time snapshot and verify:

```sh
tessera release show --contract "$CONTRACT_ID" -f json > publication.json
tessera release rollout show --contract "$CONTRACT_ID" \
  --at-event "$ROLLOUT_EVENT_ID" > review.json

tessera release verify --file publication.json --rollout-file review.json \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --rollout-sha256 "$REVIEW_SHA256" \
  --from-contract "$DEPLOYED_ORDERS_CONTRACT_ID" \
  --trusted-key "$BILLING_ID=billing.pub.pem" --report invoices.xml \
  --junit-test 'billing.orders#test_invoice' -f json
```

Look for `historical: true` and `verified: true`.
