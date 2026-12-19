# CI/CD & PR Gates

Tessera fits into CI at whatever level your team is ready for—from a zero-server GitHub Action on pull requests to a shared registry coordinating cross-repo ChangeSets and cryptographic deployment gates.

| Stage | Server Needed? | What It Checks | Jump To |
|---|---|---|---|
| **Pull request diff** | No | Contract breaks, Go JSON wire changes, missing HTTP routes, and local callers | [GitHub Action](#github-action-no-server-required) / [Local review](#local-git-review-no-server-required) |
| **Operation alerts** | No | Targeted Slack notifications when watched operations change on `main` | [Watch an operation](#watch-an-operation) |
| **Cross-repo PR gate** | Yes | Live blast radius, consumer `used_fields`, and atomic ChangeSets | [Server-backed PR gate](#check-and-publish-on-a-shared-server) |
| **Signed checks & rollout gate** | Yes | Ed25519 consumer test proofs, deployment policies, and live holds | [Release Governance Guide](release-gates.md) |

---

## GitHub Action (No Server Required)

Gate pull requests with zero infrastructure. `ashita-ai/tessera@v2` runs `tessera review --format markdown` against the PR base and head commits, writes the job summary, maintains one sticky PR comment (`<!-- tessera-review -->`), and fails when the gate fails.

```yaml
name: Tessera Review

on:
  pull_request:

permissions:
  contents: read
  pull-requests: write

jobs:
  contract-review:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: ashita-ai/tessera@v2
```

On fork PRs where `github.token` is read-only, the action warns instead of failing on the comment step, writes the report to the job summary, and still enforces the review gate. Preview the exact comment locally with `tessera review --base origin/main --head HEAD -f markdown`.

### Action Inputs

| Input | Default | Description |
|---|---|---|
| `base` | PR base SHA or `head^1` | Local Git base revision to compare against. |
| `head` | PR head SHA or `HEAD` | Local Git head revision to compare. |
| `working-directory` | `.` | Repository or project directory to review. |
| `routes` | `'true'` | Check for missing HTTP route registrations in tracked source. |
| `freeze` | `'false'` | Enable contract freeze mode (also blocks Go JSON findings, missing routes, and incomplete checks). |
| `fail-on-breaking` | `'true'` | Fail the workflow step when the review gate fails. |
| `fail-on-wire` | `'false'` | Fail on Go JSON field advisories or incomplete wire comparisons. |
| `comment` | `'true'` | Post or update a sticky PR comment on `pull_request` events. |
| `server` | `''` | Optional Tessera server URL for read-only cross-repo consumer enrichment. |
| `api-key` | `''` | Optional Tessera API key (passed via `TESSERA_API_KEY` env var when `server` is set). |
| `environment` | `''` | Optional Tessera environment filter when `server` is set. |
| `version` | `'latest'` | Tessera v2 release tag (e.g. `v2.1.0`), `'latest'`, or a 40-char commit SHA to build from source. |
| `binary` | `''` | Path to a pre-installed `tessera` binary (skips download/build). |
| `github-token` | `${{ github.token }}` | Token used for PR comments and GitHub Releases lookups. |

### Action Outputs

| Output | Description |
|---|---|
| `gate` | Review gate verdict (`pass` or `fail`). |
| `status` | Review status (`no_findings`, `needs_review`, `incomplete`, or `breaking`). |
| `breaking-changes` | Count of breaking contract changes detected. |
| `contracts-compared` | Count of contract files compared across both revisions (`0` can still include source/route checks). |
| `markdown-file` | Path to the generated Markdown report file. |

---

## Local Git Review (No Server Required)

Run `tessera review` directly in any CI system using a checkout with both base and head commits fetched:

```sh
# Bounded JSON brief (includes callers and HTTP route checks by default)
tessera review --base origin/main --head HEAD -f brief --limit 5

# GitHub-Flavored Markdown (capped at 24 KiB for PR comments)
tessera review --base origin/main --head HEAD -f markdown

# Full JSON report with callers and missing HTTP routes
tessera review --base origin/main --head HEAD --routes -f json
```

- **Working tree vs. commit**: Omit `--head` to compare tracked working-tree edits (stage new files first) against `--base` (default `HEAD`). Pass `--head HEAD` to compare a commit cleanly against its first parent.
- **Cross-repo server enrichment (optional)**: Pass `--server https://tessera.internal --environment production` with `TESSERA_API_KEY` set to enrich breaking operations with read-only server consumers (`local_static`, `server_declared`, `server_observed`, `server_static`). Clean diffs make zero network calls, and server outages fail open with a recorded coverage gap.
- **Single-file offline diff**: Compare any two OpenAPI, `.proto`, or `.graphql` files directly with `tessera diff old.yaml new.yaml --mode backward` (exits `1` on breaking changes).

### Go JSON Compatibility (`--fail-on-wire`)

When tracked Go source changes, `tessera review` checks tagged structs for silent wire-format breaks (renamed JSON keys, narrowed integer ranges, `DisallowUnknownFields` rejections, fixed-array truncation, `[]byte` base64 changes). By default these are advisory (`needs_review`); pass `--fail-on-wire` to fail CI on Go JSON findings or comparison gaps. See the [Shipping lab](../getting-started/express.md) and [Static Analysis Limits](../reference/analysis-limits.md#go-http-json-structs-error-branches).

### Missing HTTP Handlers & Callers (`--routes` / `--callers`)

- `--callers` traces possible HTTP and gRPC callers of breaking operations at the base commit.
- `--routes` (implies `--callers`) flags HTTP handlers that disappeared from tracked source—even if the OpenAPI file was never edited—along with matching Kubernetes HTTP probes and updated test references.

### Test a Contract Freeze

Use `--freeze` to enforce a stricter compatibility freeze against a pinned baseline SHA:

```sh
tessera review --freeze --base "${BASELINE_SHA:?Set baseline commit}" --head HEAD -f brief
```

Freeze mode allows compatible additions, and fails on:
- Breaking contract changes and invalid/incomplete comparisons
- Missing HTTP registrations
- Removed, newly optional, or type-changed Go response keys and Go JSON advisories
- Changed shared OpenAPI component fragments (`SHARED_COMPONENT_CHANGED`)

In the browser (`tessera explore . --head HEAD`), choose **Contracts → Test contract freeze**.

---

## Watch an Operation

Use `tessera watch` to notify specific teams on Slack when particular operations change—without running a Tessera server.

1. Run `tessera explore .`, open **API map**, and select **Watch** beside an operation (or author `tessera-watches.json` directly).
2. Choose a mode:
   - `breaking` — contract breaks or missing HTTP registrations
   - `any` — breaking changes, compatible API edits, new registrations, linked Go JSON changes, and client/route hints
   - `source` — any edit to the registration file
3. Commit `tessera-watches.json` to the repository root (up to 100 watches):

```json
{
  "version": 1,
  "watches": [
    {
      "service": "catalog",
      "operation": "GET /books/{id}",
      "spec_path": "services/catalog/openapi.yaml",
      "registration_file": "services/catalog/routes.ts",
      "mode": "any",
      "destination": "book-team"
    }
  ]
}
```

Preview locally without sending anything:

```sh
tessera watch --base "$BASE_SHA" --head "$HEAD_SHA" --baseline-rules
```

To deliver Slack alerts in a trusted push-to-`main` job (never on untrusted PRs), store the incoming webhook (`https://hooks.slack.com/services/...`) in a secret named `TESSERA_SLACK_<DESTINATION>` (uppercased, hyphens replaced with underscores, e.g., `TESSERA_SLACK_BOOK_TEAM`) and pass `--notify`:

```sh
tessera watch --base "${BASE_SHA:?}" --head "${HEAD_SHA:?}" --notify
```

`--notify` always reads rules from the trusted base commit so proposed edits cannot redirect notifications.

---

## Check and Publish on a Shared Server

When using a persistent Tessera server (`TESSERA_URL` + `TESSERA_API_KEY`), split CI into two jobs:

- **`tessera check`** (on PRs) — Dry-run compatibility diff + live consumer blast radius. Exits `0` if `safe_to_ship: true`, or `1` if consumer review is needed or a required baseline is missing (`--require-baseline`).
- **`tessera publish`** (on merge to `main`) — Auto-publishes compatible updates or opens one atomic ChangeSet for breaking changes.

### Publish the Exact Reviewed Change (`--check-token`)

Save the check verdict and pass its `check_token` to `publish` so the server re-verifies the exact baseline, payload, and consumer impact under lock:

```sh
# 1. Dry-run check (use -f brief for compact output, or --base/--head to verify Git bytes)
tessera check --require-baseline --format json > verdict.json

# 2. Publish the exact checked submission
token=$(jq -er '.check_token' verdict.json) || exit 1
tessera publish --format brief --check-token "$token"
```

If another contract shipped or consumer impact changed before publish, Tessera returns `CHECK_STALE` (HTTP 409) on stderr JSON so your job can re-run `check` instead of blindly shipping.

Without a `tessera.yaml` manifest, target a single spec directly:

```sh
tessera check \
  --server https://tessera.internal \
  --service orders-api \
  --interface orders-http \
  --spec api/openapi.yaml \
  --require-baseline -f markdown
```

### Example GitHub Actions Workflow (Shared Server)

```yaml
name: Tessera Contract Gate

on:
  pull_request:
    paths: ["tessera.yaml", "api/**", "proto/**", "schema/**"]
  push:
    branches: [main]
    paths: ["tessera.yaml", "api/**", "proto/**", "schema/**"]

permissions:
  contents: read

jobs:
  contract-check:
    if: github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository
    permissions:
      contents: read
      pull-requests: write
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          persist-credentials: false
      - name: Run Tessera contract & blast-radius check
        env:
          TESSERA_URL: ${{ vars.TESSERA_URL }}
          TESSERA_API_KEY: ${{ secrets.TESSERA_API_KEY }}
        run: |
          tessera check --require-baseline --format markdown > tessera-report.md
          cat tessera-report.md >> "$GITHUB_STEP_SUMMARY"

  contract-publish:
    if: github.event_name == 'push' && github.ref == 'refs/heads/main'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          persist-credentials: false
      - name: Publish contracts to Tessera
        env:
          TESSERA_URL: ${{ vars.TESSERA_URL }}
          TESSERA_API_KEY: ${{ secrets.TESSERA_API_KEY }}
        run: |
          tessera publish --ref "$GITHUB_SHA" --commit-sha "$GITHUB_SHA" --actor "$GITHUB_ACTOR"
```

*(Install `tessera` in the job from a verified [GitHub Release](../getting-started/installation.md#run-a-downloaded-binary) or build from a pinned Go v2 commit SHA.)*

### Merge a Stale Proposal (`changeset rebase`)

If a newer contract ships while a ChangeSet is pending (`CHANGESET_STALE`), preview a three-way OpenAPI merge and replace the pending review:

```sh
# Preview merged specs and any overlapping key conflicts
tessera changeset rebase "$CHANGESET_ID" --format json > preview.json

# If status == "ready", apply the replacement review (starts with fresh approvals)
token=$(jq -er 'select(.status == "ready") | .rebase_token' preview.json) || exit 1
tessera changeset rebase "$CHANGESET_ID" --apply "$token"
```

When two edits touch the same JSON pointer, pass `--choices choices.json` selecting `"active"` or `"proposed"` per path. For changed consumer impact without a newer baseline (`CHANGESET_IMPACT_CHANGED`), run `tessera changeset refresh "$CHANGESET_ID"`.

---

## Need Stronger Release Guarantees?

See [Release Governance & Signed Checks](release-gates.md) for:

- Consumer release conditions (requiring review on compatible or implementation-only builds)
- Ed25519 signed JUnit attestations covering deployed consumer commits and producer artifacts
- Reusable deployment policies (`release policy` / `release plan`), live pre-deploy gates (`release gate`), standing agreements, and direct rollout reviews
- [Offline receipt verification](verify-receipt.md)
