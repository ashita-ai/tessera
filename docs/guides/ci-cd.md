# CI/CD & PR Gates

Choose the decision your job needs to make. A green result at one stage can leave work open at the next.

| Stage | What the job checks | Start here |
| --- | --- | --- |
| Pull request | The tracked diff against the intended base and the limits of the comparison | [Local review](#start-without-a-server) or [GitHub Action](#github-action-no-server-required) |
| Consumer test | Each required test ran against the relevant consumer and producer builds | [Signed checks](#require-signed-consumer-checks) and [overlapping versions](#check-an-overlapping-deployment) |
| Publication | The current proposal has the required decisions on that exact revision | [Publish a reviewed change](#publish-the-exact-reviewed-change) or [review an unchanged spec](#review-a-build-with-an-unchanged-spec) |
| Deployment | The signed evidence, build outputs, live registry and protected policy still agree | [Pin a policy](#pin-a-deployment-policy) and [handle holds](#registry-holds) |

[Try five deployment scenarios](../last-page.html#verify) to see which check stops an edited report, a returning worker, a rebuilt output or a withdrawn condition.

## Start without a server

Run `tessera review --base origin/main --format json` in a checkout with the base revision available. The comparison includes all tracked changes in the working tree, including staged files. It checks schemas including tracked Protobuf imports, flags deletions and includes migration suggestions. Stage new files first. The command exits nonzero if checks fail or it finds a breaking change. Inspect `invalid_count` and `breaking_count` in the JSON report. This comparison uses the exact revision you provide.

### Give an agent a bounded review

```sh
tessera review --base origin/main --head HEAD -f brief --limit 3
```

The [brief](mcp-agents.md#read-the-brief) includes caller and route checks by default. Pass `--routes=false` to omit route checks or also set `--callers=false` to skip both scans. Use `--offset` with the returned `next_offset`. For a single finding, pass `--finding ID` to page through its evidence. Gate status and coverage always apply to the full comparison. Keep the JSON on stdout when the command exits nonzero. Diagnostics use stderr.

To render the same bounded summary as GitHub-Flavored Markdown (up to 10 findings by default, capped at 24 KiB for PR comments), pass `-f markdown`:

```sh
tessera review --base origin/main --head HEAD -f markdown
```

### Enrich reviews with cross-repo server consumers (optional)

When consumers live in other repositories, pass `--server` (and optional `--environment`) to `tessera review`. Authenticate via `TESSERA_API_KEY` (or `--api-key`):

```sh
TESSERA_API_KEY="$TESSERA_READ_KEY" tessera review \
  --base origin/main --head HEAD \
  --server https://tessera.internal --environment production \
  -f markdown
```

Tessera queries the server read-only (`GET /api/v1/services` and `GET /api/v1/dependencies`) only for producers with breaking contract changes or removed HTTP routes—clean diffs make zero network calls. Local static callers and server dependencies appear as separate rows labeled by provenance (`local_static`, `server_declared`, `server_observed`, `server_static`). Exact `server_declared` `used_fields` matches elevate priority without ever suppressing unmatched breaks. Server outages, timeouts, or 401/403/5xx responses fail open and record a sanitized coverage gap without failing the review gate.

### Watch an operation

Run `tessera explore .` in a Git checkout. Switch from **Service map** to **API map**. Select a service to see both its incoming and outgoing calls, or search by operation or file. The map shows the initial scan. A source reference identifies a potential caller. Only traces establish actual traffic. **Spec only** means there was no conclusive match to an HTTP handler in the scan.

1. Choose **Watch** beside the operation. Give the notification destination a name, such as `book-team`. Keep the webhook URL out of the file.
2. Choose **Breaking changes** for specification breaks or missing registrations. **Any API change** also covers compatible changes detected by the engine, new registrations, linked Go JSON changes and some joint edits to callers and route files. **Any change + file edits** also catches unrelated edits anywhere in the registration file. It requires a known file.
3. Choose **Add watch → Preview watches**. A preview compares tracked changes against the configured base. To replay an existing commit, start with `tessera explore . --head HEAD`. The browser never sends alerts.
4. Download `tessera-watches.json` into the project root and commit it. Drafts last until the tab reloads or the preview ends. Use **Manage watches → Import JSON** to resume editing.

For example, an agent can write this file for a catalog API with a matching source route. Use the exact operation key and repository-relative paths from your scan. Omit `registration_file` for a standalone contract, or omit `spec_path` for an undocumented registration.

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

Run once per comparison. The following previews contain the same grouped messages that CI could send.

```sh
# Use local rules and tracked edits, including staged files.
tessera watch
# Use rules from the trusted base. Fetch both commits first.
tessera watch --base "$BASE_SHA" --head "$HEAD_SHA" --baseline-rules
```

Each notification lists confirmed contract breaks first, then missing registrations, other API changes and source hints. Within each group the watch file determines the order. If the message fills up, the last line counts omitted watches and flags any remaining breaks or missing registrations. Read `results` for every rule in its original order. A source hint alone cannot establish a contract break.

For Slack, configure a separate incoming webhook for each destination. Put it in a protected CI secret named `TESSERA_SLACK_BOOK_TEAM` for `book-team`. Uppercase the name and replace hyphens with underscores. Only `https://hooks.slack.com/services/…` URLs are accepted. Choose a channel allowed to see the service, file, field and operation names in the report.

In a trusted push job, pass the previous and current commit IDs as `BASE_SHA` and `HEAD_SHA`. Use a trusted Tessera binary and workflow. Keep the secret out of jobs running pull request code. Run this step only after the rules have landed in the baseline.

```sh
tessera watch --base "${BASE_SHA:?}" --head "${HEAD_SHA:?}" --notify
```

Delivery always reads rules from the base commit. Proposed edits cannot redirect that comparison. Changes appear in JSON on stdout and return success. Unverifiable targets, invalid input and delivery failures return nonzero. An incomplete target stops the entire batch before any delivery. Inspect `results` and `notifications[].delivered` before retrying, since other destinations may already have received messages. Replaying the command can send the same alert again.

The watch covers one Git project per comparison, with up to 100 watches per file. A name or path change may require updating the rule. An unchanged result only covers supported evidence. A change to pagination or authorization inside a handler may leave the API description and registration intact. Use a freeze for an independent compatibility gate.

### Test a contract freeze

Run `tessera explore . --head HEAD`, choose **Explore contracts** and select **Test contract freeze**. The catalog separates API files, inferred drafts and HTTP routes found in source. A route outside OpenAPI can be intentional. Filter to **With source callers** to see who depends on it.

A freeze checks compatibility across the selected project. It allows compatible additions. If the updated client may read an added key, [test a server rollback](mcp-agents.md#test-a-new-client-against-the-previous-server) before shipping it. This advisory alone leaves both gates open. In addition to the ordinary gate, it fails on missing HTTP registrations, [removed, newly optional or unresolved Go response keys](mcp-agents.md#check-a-go-response-map), Go JSON advisories and reported route or Go JSON comparison errors. Verify inferred changes with both versions of the reader and writer. The freeze can block a change even when `breaking_count` is zero.

For a long-lived baseline, resolve a known good revision once and save the full commit ID as `BASELINE_SHA` in CI. Fetch that commit and run this in the same project directory on each candidate.

```sh
tessera review --freeze --base "${BASELINE_SHA:?Set the baseline commit}" --head HEAD -f brief
```

The browser leaves CI untouched. For a working tree, omit `--head` and choose **Freeze baseline and check**. The first freeze pins the resolved base until the local server stops. Recheck after edits or commits. Stage new files to include them. Ordinary review still follows its configured Git ref.

A pass covers the supported checks. Keeping a route while changing pagination, ordering or transaction behavior can still break callers. A freeze brief can flag a changed caller line and an edit to the file registering the same route outside OpenAPI. This is a reason to test both versions together. It cannot establish that the handler changed behavior.

### Reproduce a change from Git

```sh
# Review the last commit against its first parent.
tessera review --head HEAD --routes

# Compare two local commits, ignoring the checkout and index.
tessera review --base origin/main --head HEAD --format json

# Open the same range in a temporary browser session.
tessera explore . --base origin/main --head HEAD
```

Both commits must be available locally. Fetch enough history in your CI checkout. For a PR, pass the exact base and candidate SHAs for a reproducible result. Tessera records them as `base_commit` and `head_commit`. Without `--head`, the candidate is the tracked working tree.

Open **Recent changes** on the map in a single repository. The list starts at the pinned head or the local `HEAD` at request time. It compares each commit to its first parent and shows contract edits, Go JSON findings, missing HTTP registrations and incomplete checks. A merge appears once. Each request stops at 100 comparisons or the time limit. A shallow checkout can end sooner. Select a row to inspect its source references. A row with missing registrations automatically checks routes again. Other rows offer **Check HTTP routes**. The map stays on the original snapshot. Use `--head` to move the map too.

### Check JSON compatibility in Go

Run the [shipping example](../getting-started/express.md) to compare the
default and `--fail-on-wire` decisions against two live HTTP readers.

Some messages only exist in source. A field rename can silently discard a nonzero value even when the decoder returns no error. To make these advisories block a job, run the following command.

```sh
tessera review --base origin/main --head HEAD --fail-on-wire --format json
```

The optional `wire_scan` lists compared packages, groups of similar edits and coverage issues. Each change includes both declaration locations. When available, `uses` points to examples in the base commit, including field accesses, initializers, type references and JSON calls. References through a local helper include its decoder or encoder location. A repeated key alone cannot establish that two services communicate. A possible rename means a key disappeared and another appeared with the same inferred shape.

In the browser, or with `--callers`, look for `calls` on individual field changes. A response match traces a local decoder back to the HTTP request and pairs that line with a static dependency in the base commit. A handler match identifies a decoder in a registered handler. Verify what it reads. A handler can also decode a cached value or a response from another service. Choose **Follow call** when the map also contains that consumer, provider and static operation. The link opens the matching dependency in a new tab.

A group can include a synthetic example. This tests a representative field with Go’s default JSON behavior in isolation. An old key such as `{"currency":"demo"}` can be accepted and ignored by a reader expecting `currency_code`. Verify the result with real callers and strict readers. Test both rollout orders and assert the decoded values. For a rename, deploy readers that accept both names first, migrate writers, then retire the older spelling after checking stored messages and older clients.

The field check also covers narrower integer ranges, quoted numeric values, fractional values read into integers, fixed arrays that truncate trailing elements, base64 byte slices and selected primitive slice and string-keyed map values. A `field_test` in a brief is a single-field example. Its `direction` identifies the tested writer and reader. For example, a byte slice accepts a JSON array of bytes, but its base64 output can fail with an older fixed-array reader. Nested container constraints, architecture-dependent widths and custom serialization can escape these checks.

Tessera compares matching package directories, package names and direct struct declarations with at least one explicit JSON tag on either side. It examines tracked production Go files without building the application. It excludes tests, vendored sources, generated `.pb.go` files and hidden directories. Type removals, package moves, untagged structs, dynamic messages and external consumers can escape detection. Embedded fields, custom codecs, parse failures and ambiguous declarations can limit comparison. Limits are 2 MiB per file, 32 MiB and 2,048 files per package.

These findings stay separate from `breaking_count`. Without `--fail-on-wire`, Go advisories alone leave the exit status unchanged. With the flag, a finding, reported comparison issue or Go scan error fails the command. No findings means no detected losses in the supported subset.

### Find callers of a removed operation

Run `tessera review --base origin/main --callers` from the repository root. When a change breaks compatibility, Tessera scans the tracked source at the same Git commit it used for the comparison. For example, removing `DELETE /books/{id}` might point you to `reader -> catalog` at `services/reader/api.ts:21`. Read that line in the base revision. It may have moved or disappeared in the proposed change.

With `--format json`, `caller_scan.commit` pins the source locations. Each affected file can include `callers` with the consumer, producer, operation key and source evidence. Check `caller_scan.error` for an incomplete scan and `files[].caller_note` for gaps such as an ambiguous interface or invalid baseline. Compatible reviews skip this extra scan.

Only operation-specific HTTP and gRPC source matches count. A match identifies code to inspect. It cannot prove that the caller uses a particular field or still runs in production. A missing match never changes the breaking verdict. Use traces and declared dependencies for cross-repository coverage.

The scan uses a private temporary archive of regular files in the selected subtree and removes it on completion. It skips symlinks and submodules. The snapshot is limited to 100,000 entries and 512 MiB of file data. If necessary, select a smaller directory that contains both the clients and the services they call.

### Review changes in HTTP handlers

A source edit can unregister a handler while the contract still promises the endpoint. Run `tessera review --base origin/main --routes` to include a source comparison. In the local map, choose **Review changes** and then **Check HTTP routes**. **Check again** repeats both checks until you close the dialog.

The route check compares registrations by service, HTTP method and path shape. It ignores changes to parameter names, line numbers and source locations. A removed health or metrics handler prompts a check of deployment and monitoring settings. A shared probe path alone cannot identify a caller. Both sides use tracked files. Stage moved and new files first. Use a complete checkout of the selected subtree.

When a route disappears, `route_scan.removed[].test_references` can point to a test updated in the same comparison. Check the assertion. A test might expect the endpoint to return 404, call a different service, or use the path as a fixture. Tessera neither executes tests nor counts them as application callers.

The optional sample looks for matching method and path literals in changed, tracked Go, Python and JavaScript or TypeScript test files. It records one line per file in up to three files per route. It examines at most 128 such files of up to 256 KiB each and reads up to 4 MiB in total. Unchanged tests and dynamically constructed URLs may be missed. A missing reference says nothing about test coverage.

If a removed GET path still appears in a Kubernetes HTTP probe, inspect `route_scan.removed[].probes`. These file and line references come from the **current working tree**. Tessera checks literal paths in YAML for Deployments, StatefulSets and DaemonSets whose name matches the service. In a Helm chart named for the service, a literal probe block in a template is a potential match. Render the chart to confirm which workload and port it targets. Tessera does not execute templates or contact a cluster during review.

Each finding shows the original registration, its location in the base revision and, when available, the previous OpenAPI operation and possible call sites. Test the old URL, check for a renamed service or dynamic routing, and restore the handler or coordinate the removal with the clients. The same check works without an OpenAPI file.

The JSON report separates `route_scan.removed` from `breaking_count`. A missing registration is advisory because static analysis cannot establish what is running. It leaves the contract verdict unchanged. A failed source comparison sets `route_scan.error` and the CLI exits nonzero. The `--routes` option also enables `--callers`.

## GitHub Action (No Server Required)

Run Tessera directly in GitHub Actions without deploying a server or storing external secrets. The composite action runs `tessera review --format markdown` against the PR base and head commits, writes the summary to the job summary, maintains a single sticky PR comment identified by `<!-- tessera-review -->`, and fails the check when the gate fails.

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

For fork pull requests where `github.token` is read-only, the action logs a warning instead of failing when posting the comment, writes the full report to the job summary, and still enforces the review gate.

To preview the exact PR comment locally before pushing:

```sh
tessera review --base origin/main --head HEAD -f markdown
```

### Action inputs

| Input | Default | Description |
|---|---|---|
| `base` | PR base SHA or `head^1` | Local Git base revision to compare against. |
| `head` | PR head SHA or `HEAD` | Local Git head revision to compare. |
| `working-directory` | `.` | Repository or project directory to review. |
| `routes` | `'true'` | Check for missing HTTP route registrations in tracked source. |
| `freeze` | `'false'` | Enable compatibility freeze mode (also blocks Go JSON findings, missing routes, and incomplete checks). |
| `fail-on-breaking` | `'true'` | Fail the workflow step when the review gate fails. |
| `fail-on-wire` | `'false'` | Fail on Go JSON field advisories or incomplete Go JSON comparisons. |
| `comment` | `'true'` | Post or update a sticky PR comment on `pull_request` events. |
| `version` | `'latest'` | Tessera v2 release tag (e.g. `v2.1.0`), `'latest'`, or a 40-character commit SHA to build from source. |
| `binary` | `''` | Path to a pre-installed `tessera` binary (skips download or build). |
| `github-token` | `${{ github.token }}` | Token used to post PR comments and query GitHub Releases. |

### Action outputs

| Output | Description |
|---|---|
| `gate` | Review gate result (`pass` or `fail`). |
| `status` | Review status (`no_findings`, `needs_review`, `incomplete`, or `breaking`). |
| `breaking-changes` | Number of breaking contract changes detected. |
| `contracts-compared` | Number of contract files compared across two revisions. Older binaries report `unknown`. |
| `markdown-file` | Path to the generated Markdown report file. |

A passing gate with `contracts-compared` equal to `0` can still include
source checks. For example, a handler may change while its published API
file stays untouched. New files are validated separately. Removed files
still break the gate. If your job expects a particular contract to change,
check the actual file and baseline too. A positive count can come from
some other interface.

## Check consumers on a running server

For `check` and `publish`, use `--interface` to target a specific interface. With a single `--spec`, Tessera tries the filename stem and then a unique interface of that protocol. If several match, it asks you to specify one. Use an explicit name when creating a second interface. A spec-only submission preserves operational guarantees. A manifest submits the full policy.

On established services, run `tessera check --require-baseline`. If any interface lacks an active contract, the CLI returns exit code 1 and lists the interfaces in `missing_baselines`. This protects a PR gate against a failed initial import, a misspelled interface or a check against the wrong environment. Import the current released contract before checking the candidate. For a deliberately new interface, the default check permits first publication and identifies the missing baseline.

The two commands have different roles in CI.

- **`tessera check`** — Dry-run diff against active contracts and live consumer topology. Outputs `table`, `markdown` (ready for PR comments!), or `json`. Exits `0` if `safe_to_ship: true`, or `1` if publication requires review or a required baseline is missing.
- **`tessera publish`** — Runs on merge to `main`: publishes when all checks permit it, or opens one ChangeSet for review. Inspect `action` in the JSON response before deploying. A successful proposal request can still be pending.

### Require consumer review

With `TESSERA_URL` set to the shared server and `TESSERA_API_KEY` set to the consumer team's write key, use the IDs from `tessera_inspect_service`. In this example `$CONSUMER` is billing and `$PRODUCER` is the orders service.

```sh
tessera dependency list --consumer "$CONSUMER" --producer "$PRODUCER" -f json
tessera dependency declare --consumer "$CONSUMER" --producer "$PRODUCER" \
  --interface "$INTERFACE" --operation 'GET /orders' -f json
```

Skip `declare` when the exact declaration exists. It only creates new declarations. Review the declaration's `id`, `interface_id`, `operation_key`, `used_fields` and `updated_at`. Use those exact values to select the rule.

```sh
tessera dependency condition "$DECLARATION_ID" --trigger operation_change \
  --if-updated-at "$UPDATED_AT"
```

A stale timestamp returns `DECLARATION_STALE`. Read the declaration again before making another decision. Use `--trigger interface_change` to include every edit to this interface. Use `--trigger off` before deleting the declaration. Changing a condition can invalidate a pending review even if the reviewer stays the same. See [consumer release conditions](../concepts/changesets.md#consumer-release-conditions).

### Require signed consumer checks

Use this when a downstream test job and a consumer owner must both participate. For example, orders wants to change `GET /orders`. Billing requires its invoice tests to pass on the exact API revision. The billing team controls the test job, its private signing key and the operation declaration. The producer can request a check but cannot supply billing's approval.

**Set up the condition.** Use an authenticated server with all writers upgraded. Provision an Ed25519 signing key in the consumer's protected CI environment. The offline signer reads an unencrypted PKCS#8 PEM file. Give reviewers and deployment jobs the matching PKIX public key in PEM format through a trusted channel. Keep the private key out of source control, logs, agent context and build artifacts. Run the signer in a trusted job isolated from proposed code.

```sh
tessera dependency condition "$DECLARATION_ID" \
  --if-updated-at "$UPDATED_AT" --trigger signed_operation_change \
  --verification-key billing.pub.pem
```

Use `signed_interface_change` to cover every change to this interface. To rotate a key, switch triggers or remove a signed condition, also pass `--if-condition "$CONDITION_ID"`. Get `release_condition.id` and `updated_at` from `tessera dependency list --consumer "$BILLING_ID" -f json`. Any pending review with changed requirements needs a fresh assessment.

**Rollback precaution.** Keep all writers on a version that supports signed triggers while a signed rule exists. Servers that only understand unsigned triggers can return errors reading those dependencies. Earlier servers without condition support cannot enforce them. If a signed approval endpoint is unavailable, restore a supporting server and recheck the review before retrying.

**Prepare the test.** Review the open ChangeSet. Save the original proposal with `tessera release show --changeset "$REVIEW_ID" --proposed -f json > proposal.json`. Retain the trusted proposal digest separately as `PROPOSAL_SHA256`. Read the current billing response ID into `PREVIOUS`, using `none` for a first response. Use the exact consumer service ID. Obtain the producer's submitted files separately. The receipt only contains hashes.

**After a successful test**, give the signing job the original proposal, expected digest, tested files and test report. In this example the submitted interface is named `public`. The producer supplied the Git revision at publication. Pin the required test names in the consumer's protected configuration. Arrange for failed or skipped tests to prevent the signing job from running.

```sh
tessera release attest --file proposal.json --sha256 "$PROPOSAL_SHA256" \
  --consumer "$BILLING_ID" --if-response "$PREVIOUS" \
  --commit "$GIT_SHA" --spec public=orders.yaml \
  --report invoices.xml --junit-test 'billing.orders#test_invoice' \
  --private-key "$SIGNING_KEY_FILE" > check.json
```

The optional `--spec` comparison requires one `NAME=FILE` per submitted interface, including any bundled Protobuf source. Each proof covers the entire atomic submission, including the commit, submitted source checksums, prior baselines and the consumer's conditions. It also binds the proposal checksum, consumer, previous response and SHA-256 of the report. A replacement proposal or a new response needs new checks.

`--junit-test` checks the exact `classname#name` of a JUnit XML case, including any parameter suffix. Repeat it for each required case. Tessera expects each named case exactly once, verifies suite totals when present and rejects failures, skips, errors and retry markers anywhere in the selected report. Use a focused suite with no skipped tests. Unsupported XML, nesting beyond 64 elements and files over 64 MiB fail this check.

For a different report format, the signer must explicitly pass `--assert-passed` after independently verifying the result. This hashes any nonempty report without interpreting it. Signed statements have the same format in both modes. The server cannot tell whether a test actually ran or which result checks the signer used. A reviewer or deployer who requires a specific test should check the original report and repeat `--junit-test` independently.

**Review before approving.** In the consumer owner's environment, inspect the report and verify the signatures offline. For multiple keys, repeat `--trusted-key`, `--report` and `--attestation` in matching order for each distinct key. A successful verification submits nothing.

```sh
tessera release verify-check --file proposal.json --sha256 "$PROPOSAL_SHA256" \
  --trusted-key "$BILLING_ID=billing.pub.pem" \
  --report invoices.xml --junit-test 'billing.orders#test_invoice' \
  --attestation check.json --if-response "$PREVIOUS"
```

With multiple reports, prefix every selector with the matching `--report` path, such as `--junit-test 'invoices.xml=billing.orders#test_invoice'`. Reports with no selector are verified by digest only. Keep the report and key arguments in matching order.

If the review is still current and the consumer owner decides to approve, submit the exact verified file with their credential. The last approval can publish immediately. Repeat `--attestation` for each required key. Block or record a migration without an attestation if work remains.

```sh
tessera changeset ack "$REVIEW_ID" --consumer "$BILLING_ID" \
  --response approved --if-response "$PREVIOUS" --attestation check.json
```

At deployment, add `--trusted-key "$BILLING_ID=billing.pub.pem" --report invoices.xml` to [release verification](#verify-a-publication-before-deployment). Pin the trusted key outside the server. This rejects an approval without that key, including after a condition has been removed. Only the signed statement and report digest travel to the server. Keep the original report with the consumer.

#### Check the consumer versions in production

A new client can pass its tests while a previous version still rejects the
new response. If both versions serve traffic, keep the producer rollout on
hold until the old version is drained or both versions have passed.

In the protected consumer test job, add the following arguments to
`release attest` **only if the report covers both revisions**.

```sh
--consumer-commit "$OLD_BILLING_SHA" --consumer-commit "$NEW_BILLING_SHA"
```

Use full lowercase Git object IDs. A report can cover up to 32 distinct
consumer commits. The producer revision still uses `--commit`. The
consumer CI job is responsible for identifying the tested builds. Tessera
signs that assertion together with the report digest. It cannot determine
the builds from a test name.

Independently obtain the active consumer revisions from the deployment
system, including older versions still serving requests. For the example
above, add these arguments to `release verify-check` before approval and
to `release gate` immediately before rollout. Saved receipts also support
them with `release verify`.

```sh
--require-consumer-commit "$BILLING_ID=$OLD_BILLING_SHA" \
--require-consumer-commit "$BILLING_ID=$NEW_BILLING_SHA"
```

Keep `--trusted-key` for each consumer being checked. Every trusted key
for that consumer must cover every requested commit. Extra tested commits
are allowed. Look for the requested pairs in `checked_consumer_commits`
in the JSON result. With no pins Tessera makes no claim about deployed
consumer versions. Check the deployment inventory for missing consumers
before building the command.

#### Require a passing case per deployed build

A signer can list two revisions on a report containing a single generic
pass. To catch that mistake, have the test job run each reader and put its
full, lowercase Git SHA in the JUnit case name. Get that SHA from the
artifact under test. For example, a test can be named
`test_invoice[0123456789abcdef0123456789abcdef01234567]`.

Alongside the pins above, use the following selector at signing **and**
on the independent `release verify-check`, `release verify` or
`release gate` command. Supply the matching `--report` each time.

```sh
--junit-per-commit 'billing.orders#test_invoice[{commit}]'
```

Tessera expands `{commit}` once per requested consumer build for this
report. The token must occur exactly once in the class or case name.
Each expanded case must appear exactly once and pass. With multiple
reports use `--junit-per-commit 'invoices.xml=billing.orders#test_invoice[{commit}]'`
and give each report that needs this check its own selector. Repeat the
option for additional tests. You can also use `--junit-test` for a common
control. Keep the selectors in the protected deployment job. The signed
statement binds the report bytes and claimed builds. It does not specify
which selectors a verifier must enforce.

If a passing report from the old producer would be misleading, include
`{producer}` once in the selector. Tessera fills it from the receipt's
producer commit. A missing or abbreviated hash stops this check. Choose
a case name that also identifies the behavior at risk.

```sh
--junit-per-commit 'billing.orders#reads refunded [{commit}] from {producer}'
```

For example, test that the reader decodes `refunded` correctly. A report
covering only `paid` should fail this requirement even if both revisions
match. Use the same selector when signing and checking deployment. Have
the test harness record the revisions it ran from its build inputs.

A matching label cannot establish which executable ran or what its
assertions covered. In the test, decode the response using that build,
assert the expected ID and value, and confirm the assertion fails with
a deliberately stale value in a separate control run. Keep failing
control reports separate from the successful report being signed.

To investigate a hold in the browser, open the published ChangeSet and
choose **Inspect decision** under **Release evidence**. Expand the signed
check for the reported commits. Choose **Compare deployed commits** to
paste the active revisions. This local lookup highlights omissions in
the recorded statements. The browser does not verify signatures. Use the
CLI with independent keys, reports and inventory for enforcement.

Upgrade all servers, clients and verifiers before using v2 signed statements.
An older server may report `ATTESTATION_STALE` on submission or a checksum
mismatch when reading a publication containing a v2 statement. After a
rollback, restore a supporting server and verify the original receipt
before retrying. Preserve the original digest.
Omitting `--consumer-commit` preserves v1 signatures, which can still
authorize an approval but cannot satisfy a commit pin. Commit IDs in v2
are visible to anyone with access to the release.

#### Check an overlapping deployment

A database migration can run before every API instance has been replaced.
A test using only the candidate server misses requests that still reach
the previous binary. Include each serving revision from the deployment
inventory, including a rollback target if it must run on the migrated
schema. Supply these options during signing and again in the gate.

```sh
--serving-commit "$LIVE_API" \
--junit-per-commit 'jobs#retry after {producer} served by {serving} read by {commit}'
```

- `{producer}` identifies the candidate whose migration ran.
- `{serving}` identifies the server that answered the request. Tessera
  includes the candidate automatically alongside each `--serving-commit`.
- `{commit}` identifies the consumer under test.

Two server revisions and two reader revisions require four distinct
passing cases. Each report needs a selector with all three names. Repeat
`--serving-commit` for up to 32 live revisions. Use full lowercase Git
IDs. Check `checked_serving_commits` and `checked_consumer_commits` in
the verifier output. Inventory comes from deployment, independently of
the signed report. The signature covers report bytes. Enforce the same
case selectors at deployment even when the signature is valid.

### Check the tested producer artifacts

A second build can change a binary without changing the Git revision.
A consumer job can sign the exact outputs it exercised. With OCI images
use the digest of the image that ran. With a migration file use SHA-256
of its exact bytes. Keep credentials, registry URLs and mutable tags out
of the names.

Append these options to `release attest` in the trusted consumer job.
Here both variables contain 64 lowercase hexadecimal characters.

```sh
--producer-artifact "api=sha256:$TESTED_IMAGE" \
--producer-artifact "migration=sha256:$TESTED_MIGRATION" \
--junit-test 'orders#invoice {artifact:api} {artifact:migration}'
```

In `release verify-check`, `release gate` and `release verify` use the
trusted public key and supply the outputs selected for deployment.
Derive them independently from the deploy job's immutable inputs.

```sh
--trusted-key "$BILLING_ID=billing.pub.pem" \
--require-producer-artifact "api=sha256:$IMAGE_TO_SHIP" \
--require-producer-artifact "migration=sha256:$MIGRATION_TO_RUN" \
--junit-test 'orders#invoice {artifact:api} {artifact:migration}'
```

When selecting JUnit cases, include `{artifact:NAME}` for every pinned
output in each report. These markers belong in the test name after `#`.
Each expands to the full `NAME=sha256:DIGEST`. The test runner should
measure each output when it runs and include those values in the case
name. A passing report from another build then fails at signing and at
deployment. You can also use `--junit-per-commit` to keep reader and
producer revisions in the same case. The explicit `--assert-passed`
path signs a human or external assertion without checking case names.
Require the selectors again at deployment to enforce this check.

Each trusted key must cover the exact set, even if the Git revision
still matches. Up to 16 distinct names are allowed. Start with a lowercase
letter and use up to 62 more lowercase letters, digits, dots, underscores
or hyphens. Check `checked_producer_artifacts` in the JSON verdict.
An older check without these claims cannot satisfy the requirement.
Upgrade the server and clients before using these signatures.

The signer is responsible for measuring the tested outputs. Tessera
verifies the signed claims and compares the pins. It does not inspect a
registry or establish which executable ran. Keep the JUnit selectors,
independent commit pins and checks for other serving versions. Protect
the deploy job so a producer cannot omit the required checks or change
the selected outputs after verification.

### Publish the exact reviewed change

Save the JSON verdict with your build artifacts. After reviewing it, use its `check_token` with the same manifest, files, service and environment. Keep the full report private because it can include contract source and consumer details.

```bash
tessera check --require-baseline --format json > verdict.json
```

If the check exits nonzero, inspect the report and the error before continuing. A breaking change can still have a valid token for opening a ChangeSet. After review, submit the checked draft with the following command.

```bash
tessera publish --check-token "$(jq -er '.check_token' verdict.json)"
```

The server rechecks the submission while holding the publication lock. A different baseline, payload, outcome or affected consumer set stops publication. Run a new check and review the new result. Changing only traffic counts does not invalidate a check. The token does not grant permissions. The CLI refuses an empty token, an older server with no token support and attempts to combine this option with `--force`.

For a small JSON verdict, use `-f brief`. For a single file, you can
also pin the active contract ID from `tessera_inspect_service` or
`tessera_preview_operation`. Use `--expect-initial` only for an intentional
first publication.

```bash
tessera check --service "$SERVICE_ID" --interface public --spec openapi.yaml \
  --expected-contract-id "$ACTIVE_ID" -f brief > verdict.json
```

The brief keeps every interface's baseline ID and SHA-256 of the submitted
source, including any bundled protobuf imports. Read `omitted_findings`,
`omitted_consumers` and, with `--evidence`, `evidence.omitted_rows`. Each
sample stops at five. Rerun with `-f json` for the complete report and
compare tokens before acting. Both commands send the complete files.
Brief mode requests an HTTP response without echoed specs. The CLI
summarizes the findings and consumer evidence before printing them.
Publish with the same `--service`, `--interface` and `--spec` and the reviewed
`--check-token`. The brief and baseline flags require a server that returns
`checked_interfaces`.

#### Carry a Git comparison into the registry

For a single tracked contract, run this from the producer checkout with
the same two commits used by local review. Set `ACTIVE_ID` from the
registry and `BASE` and `HEAD_SHA` from the reviewed Git range.

```bash
tessera check --service "$SERVICE_ID" --interface public --spec openapi.yaml \
  --expected-contract-id "$ACTIVE_ID" --base "$BASE" --head "$HEAD_SHA" \
  -f brief > verdict.json
```

`--base` requires the active source to match the file in Git byte for
byte, including whitespace. A different source or missing contract stops
the check with `BASELINE_SOURCE_MISMATCH`. A missing server digest also
stops the check. `--head` reads the candidate from Git. Omitting it checks
the working file. Use a relative path within the current directory.
Tessera reads regular files up to 8 MiB and resolves protobuf imports at
the same revision.

To check several interfaces together, use one explicit `--manifest`.
Repeating `--spec` or `--manifest` on `check` or `publish` is an error.

```bash
tessera check --manifest api/tessera.yaml --service "$SERVICE_ID" \
  --environment production --base "$BASE" --head "$HEAD_SHA" \
  -f brief > verdict.json
```

Each revision supplies its own manifest and source files. Paths in a
manifest are relative to that file. Git inputs must remain inside the
selected checkout directory. Check the service, environment and interface
list before submitting. With `--base`, both manifests must select the
same service, environment, interface names and protocols. A file can move
if its interface name stays the same. The check compares each source
digest with its active baseline. Use a separate initial check for an
addition. Omitting `--head` uses the working files for the candidate.

Check the exit status and the decision before proceeding. Brief and JSON
reports include the resolved `base_commit` and `head_commit` when supplied.
For an authorized submission, use `publish --head` with that exact
`head_commit` and the check token. The token binds the submitted content
and review state. Two commits can contain identical bytes, so keep the
reviewed SHA independently. Publication records that SHA. Use the same
`--manifest` or `--spec` selection for `check` and `publish`. An unchanged
interface can appear in the check without receiving a new version. Use
the interfaces in the receipt for [source verification](#match-every-published-source)
with `release verify --head` or `release gate --head`.

Git coordinates come from the local client. The registry cannot establish
which build is running. Keep passing the deployed ID to `--from-contract`.

A single-spec CLI check and `tessera_check_contract` both preserve existing
service guarantees. When submitting the same candidate directly to the
HTTP publish endpoint, include `preserve_guarantees: true` on that interface.
Leaving it out changes the request and invalidates the check token.

#### Review a build with an unchanged spec

A worker can change which status it sends after a failure while both values remain legal. The usual submission returns `no_change`. If consumers have [release conditions](#require-consumer-review), apply those checks to the implementation at a specific Git commit.

```sh
tessera check --service jobs --spec api.yaml --interface rest \
  --base "$DEPLOYED" --head "$CANDIDATE" --review-build -f brief
```

Inspect `reviewed_commit`, `blocking_consumers` and `signed_conditions`. A required review exits nonzero even with zero breaking changes. Verify the expected consumers, then use the returned `check_token` to open that exact review.

```sh
tessera publish --service jobs --spec api.yaml --interface rest \
  --head "$CANDIDATE" --review-build --check-token "$TOKEN" -f brief
```

Each submitted interface needs an active baseline. The producer cannot establish which operations changed from the spec alone, so every operation condition on that interface applies. An unchanged spec with a new commit advances the patch version. A repeated active build with identical inputs opens no review. Without applicable conditions a compatible build can publish automatically.

For deployment add `--require-build-review --head "$CANDIDATE"` to [the live gate](#recheck-the-registry-at-rollout) or offline verification. This requires a readable baseline, authenticated responses and at least one approved condition from another team on **every** published interface. It also checks any direct rollout separately. Pin the expected agreement, consumer key and [test cases for both revisions](#require-a-passing-case-per-deployed-build) to enforce who tested what. A Git ID alone cannot establish which executable ran.

In MCP send `review_commit` with the full lowercase Git ID to `tessera_check_contract`. Supply the spec from that revision and check the echoed `reviewed_commit`. The server has no access to your checkout.

### Save the result of a write

Use `tessera publish -f brief` or `tessera changeset ack ... -f brief`
for a compact JSON result. The CLI requests `view=brief` over HTTP and
can also project a full reply from an older server. Full JSON remains
available with `-f json`.

- For `proposal_created`, keep `changeset.id` and `receipt` as the proposal reference. An existing proposal can be fetched by ID with `release show --changeset ID --proposed`.
- For `published`, keep `contracts[].id` and `receipt.sha256` from the trusted producer job. Check `action` for an override or a no-op.
- After a response, keep `acknowledgment_id`. Only the response that actually publishes returns `published_contracts` and `publication_receipt`. Approval can leave a review pending. Older servers may omit the receipt. Verify the resulting publication independently before deployment.
- A lost reply can follow a successful write. Inspect the current review before retrying. Use `--if-response` on acknowledgments.

### Verify a publication before deployment

[Try the offline exercise](verify-receipt.md) to check a real signed
report from a disposable registry. Append a newline and compare the
test plan with the signature check.

Use `tessera check --evidence -f json` before submission to inspect which consumers require review and which calls were excluded. After publication, obtain the exact contract ID and receipt checksum from your trusted publication job or protected audit record. Save them independently of the downloaded file. A proposal checksum identifies only the proposal.

```sh
tessera release show --contract "$CONTRACT_ID" -f json > receipt.json
tessera release verify --file receipt.json \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --require-authenticated --require-baseline \
  --commit "$GIT_SHA" --spec orders.yaml --consumer "$BILLING_ID"
```

The second command runs offline. It always checks the pinned digest, contract ID, publication status, recorded coverage gaps and blocking approvals. A proposal or override fails even with the correct digest. Repeat `--consumer` for each service that **must** have explicitly approved this publication. This also rejects automatic publication when any named approval is absent. An approval covers the atomic submission.

Use `--require-authenticated` to require the recorded proposal or publishing credential and each approval credential. An auth-disabled demo lacks that provenance. Use `--require-baseline` to reject first publications and unreadable previous versions. Pass `--commit-sha` at publication to record a commit for comparison. The submitter supplies this value. The `--spec` check compares exact submitted bytes, including whitespace. For a bundled Protobuf contract, use the submitted bundle. Keep the exported JSON in its original field order.

A digest cannot authenticate its own source. Taking the expected digest from the file being checked defeats substitution detection. This check makes a statement about a recorded publication. Before rolling out, confirm the intended environment, current active version and identity of the artifact being deployed. Receipt verification does not run consumer tests or enforce an external deployment by itself.

### Match every published source

On `release verify` and `release gate`, use `--spec FILE` once for a
single interface. For an atomic publication with multiple interfaces,
repeat `--spec NAME=FILE` for **every** interface. The same rule applies
to direct rollout reviews. Supply one member's contract ID to identify
the group. Use exact interface names from the receipt.

```sh
tessera release gate --service "$ORDERS_ID" --environment production \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --from-contract "$ORDERS_DEPLOYED" --from-contract "$EVENTS_DEPLOYED" \
  --head "$GIT_SHA" --require-authenticated \
  --spec orders=api/orders.yaml --spec events=rpc/events.proto -f json
```

With `--head` the CLI reads every file and any Protobuf imports from
that commit. Without it, each file must contain the exact submitted
bytes. Omission of `--spec` leaves the local sources unchecked. Inspect
`checked_interfaces` in the JSON output before relying on a source check.
This checks contract inputs. The deployer must separately verify which
artifact was built and selected.

### Recheck the registry at rollout

An old receipt can still verify after another version replaces it. Make the deploy step depend on a successful exit from `release gate`. Point `TESSERA_URL` at the trusted registry and provide read credentials when required. Pin the producer **ID**, environment, contract ID and receipt digest in the deployment job. Include the same optional checks as for `release verify`. This example also requires Billing's signature on a specific report.

**Pin what is running.** Suppose production runs A. Version B removes a field and a new caller blocks its deployment. Version C adds an unrelated field. The registry review of B → C says nothing about skipping B and deploying C directly from A. Pass the contract ID from the last successful deployment as `--from-contract`. The gate stops if it differs from the baseline that reviewers saw. Copying the baseline out of the candidate's receipt defeats this check.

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

Supply exactly one `--from-contract ID` for each updated interface and one `--initial-interface NAME` for each first publication. Parameter order is immaterial. Use only the interfaces in the atomic publication. Omit `--require-baseline` when intentionally adding an interface. Unreadable baselines and missing or duplicate pins stop the gate. The same deployment flags are optional on `release attest`, `release verify-check` and `release verify`. A first publication tells you nothing about clients using an older, unregistered implementation.

The client verifies the historical publication first. The server then checks **all** contracts published together in one registry snapshot. A newer sibling version stops rollout. For an active publication the server compares each contract with its original baseline, including operations that disappeared. It evaluates today's dependencies, conditions, owners and observed traffic. A changed call count alone leaves the review intact.

#### Pin a deployment policy

Keep stable requirements under independent review. A protected deploy job
can supply the changing inventory while a downstream team checks its own
public key and required cases. Start with an offline inspection.

```sh
tessera release policy orders.json -f json
```

This example uses sample service IDs. Replace them with registry IDs and
replace the public key with the consumer's independently verified Ed25519
key (32 raw bytes in standard base64). Never put private keys in this file.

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

Review the parsed result. Store `policy_sha256` in the protected job,
independently of the application checkout. It covers the exact UTF-8 file
bytes, including the final newline. A deploy job that recomputes this
approval from the candidate file lets the candidate remove its own checks.

```sh
tessera release gate --policy orders.json --policy-sha256 "$APPROVED_POLICY" \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --from-contract "$DEPLOYED_CONTRACT" --head "$GIT_SHA" --spec orders.yaml \
  --report billing.xml --require-consumer-commit "$BILLING_ID=$BILLING_SHA" \
  --require-producer-artifact "api=sha256:$IMAGE_DIGEST" -f json
```

To see exactly which tests to run, expand the reviewed policy offline.
Pass the same producer, serving versions, reader versions and artifacts
that the protected job will check.

```sh
tessera release plan orders.json --policy-sha256 "$APPROVED_POLICY" \
  --commit "$GIT_SHA" --require-consumer-commit "$BILLING_ID=$BILLING_SHA" \
  --require-producer-artifact "api=sha256:$IMAGE_DIGEST" -f json
```

Without reports the command lists required JUnit classes and names.
Add `--report billing.xml` to see only missing or duplicate cases. For
multiple checks pass one report per check in policy order. The command
checks every case even when the page is short. Pass `next_offset` to
`--offset` for the next page and use `--limit` to choose 1 to 50 rows.
A missing or repeated case exits nonzero. A failed, skipped or invalid
report stops the comparison. Two selectors resolving to the same case
also stop the check. `status: "reports_match"` covers only local XML. Run
`release gate` to verify the signatures and current release conditions.

- `require` accepts `authenticated`, `baseline`, `producer_confirmation`,
  `build_review`, `spec`, `git_source`, `breaking_callers`, `breaking_traces`,
  `caller_conditions`
  and `freeze_callers`. `spec` requires local source verification.
  `git_source` requires both `--head` and `--spec`. Other entries enable
  the corresponding gate checks, even if a flag tries to turn them off.
- `agreements` accepts an array of `DECLARATION_ID=SHA256` pins. The
  registry rechecks them even for unchanged operations.
- Each item in `checks` requires a distinct consumer and key pair and at
  least one `junit_test` or `junit_per_commit` selector. Supply one `--report`
  per check in order. Omit command-line keys and selectors when the policy
  supplies them. Repeat inventory arguments for all deployed builds.
- Include at least one requirement, agreement or check. Use a single
  JSON object up to 256 KiB with exact field names and up to 32 checks.
  Keep server addresses, paths, credentials and commands outside it.
- The same policy works with `--rollout-sha256`. A successful live check
  returns the policy digest. Require both policy arguments in protected
  automation and compare that digest before deploying. Without either
  argument the regular flag-based gate remains available.

#### Hold for callers discovered after review

Add `--freeze-callers` to `release gate` if your deployment policy requires another look when new callers appear. For example, a mobile client starts using the operation after Billing approves a compatible change. The default gate still honors Billing's decision. A deployment with the flag stops and identifies the new link.

Tessera compares the current evidence with the publication, or with the proposal for the pinned direct rollout. The comparison covers the operations in that transition. The flag stops deployment when any of these checks fail.

- **New links.** Compare active, specific links by consumer ID, interface ID and operation. A new declaration, static call or telemetry link can add a caller. A second source for the same link does not add another. Service hints, ambiguous matches and wildcards cannot establish specific usage.
- **Unconfirmed spans.** Check each operation for an increase in server spans without a confirmed client link. More paired traffic from known callers passes. Old receipts with no comparable split and servers without the comparison cannot satisfy the flag.

Inspect `caller_changes` in the normal gate's JSON to see the counts and an example. Check the source and trace propagation, then open a fresh direct rollout review if the new evidence changes the deployment decision. Keep the flag in the protected deploy job.

For example, adding `Query.summary` can be compatible. A reader that registers for it after publication still stops a caller freeze. The server checks the previous catalog first, then resolves previously unmatched requests against added operations. When a path already matched an old template, the match stays with that template. A new operation cannot explain away traffic on a removed operation. The CLI requires `includes_additions: true` from the server for this policy. Upgrade the registry before enabling the flag.

The comparison uses cumulative counts at two points in time. Later trace matches can offset new unconfirmed spans. Unmatched operations outside the comparison and missing instrumentation remain unknown. The flag can pass with zero observed operations. It cannot require that clients actually exercised a particular build.

#### Require conditions for known callers

Use `release gate --require-caller-conditions` when each named caller must have its own release condition. This policy checks active, specific consumer, interface and operation links in the transition. It requires at least one link. An unchanged caller that has no condition stops this gate even if `--freeze-callers` passes.

Use `--require-breaking-callers` on both `tessera check` and `tessera release gate` to require an active, specific link for **each breaking operation**. For example, removing two routes can leave one with no known callers. Even if every known caller has approved the other removal, this policy holds the release. An interface-wide break without a specific operation also stops this check. A compatible change needs no link under this policy.

Try [a delayed client span](otel-setup.md#see-the-difference-in-one-command)
to see which observation changes the decision.
For runtime evidence, use `--require-breaking-traces` on both commands or
include `breaking_traces` in a deployment policy. Each breaking operation
needs at least one active OTLP caller with a client span linked to a server
span on that operation. An unscoped finding stops the check. For example,
a declaration plus 100 server requests with no linked client still leaves
a gap. A single linked request satisfies the minimum even if others have
unconfirmed callers. Check `with_unconfirmed_spans` for the number of
affected operations. The gate does not check when the call happened,
which builds were serving, whether it succeeded or which fields the caller
used. A compatible change can pass with zero traffic.

To require recent activity, add `--max-breaking-trace-age 24h` on either
command, or set `"max_breaking_trace_age": "24h"` at the top of the
deployment policy. This implies the linked trace requirement. The shorter
window wins when both are set. Use positive durations such as `30m` or
`168h`. The gate uses its own clock and the timestamps the producer
reported. Keep the clocks in sync and trust only controlled collectors.

For each operation Tessera takes the newest linked server end time.
`least_recent_trace` shows the operation with the oldest of those times,
with unknown times first. For instance, with orders seen two hours ago and
refunds seen two days ago, a 24-hour policy holds on refunds. An unpaired
request now cannot refresh it. A missing, inverted or future timestamp at
ingest cannot establish freshness. Earlier registry versions counted links
without retaining their times. After upgrade, collect a new pair before
applying an age requirement. Existing counts and recorded decisions remain
intact.

These checks can run together. Combine them with `--require-baseline` to require a prior contract. Only the live gate reassesses current callers against the deployment pins. Configure the checks in CI and require them before deployment. The flags apply to those invocations. They leave publication policy unchanged.

For example, Billing has a signed condition on a changed endpoint. Monitor declares the same operation without a condition. The gate stops with `CALLER_CONDITIONS_MISSING` even after Billing approves. Inspect `tessera_release` with `section: "agreements"` to find the gap. Each consumer controls its own declaration. Recheck the deployment after any necessary changes to the review.

This policy checks the named links Tessera found. It cannot establish complete discovery, require that a particular consumer was found or prove that a client exercised the new version. Service hints, wildcards, ambiguous links and unattributed server requests cannot satisfy it. Check traffic coverage separately. Pin trusted consumer keys and test reports when specific signed checks are required.

#### Retain a standing agreement

Monitor requires review of changes to `GET /version`. Today's release changes only `GET /orders`. Monitor has no decision to make. If the deployment also requires Monitor's agreement to remain in force, check it separately.

1. Run `tessera dependency inspect "$DECLARATION_ID"`. Review both service and team IDs, environments, interface, operation, fields and any condition with Monitor. An empty field list covers all fields. A declaration can have no extra condition.
2. Retain the reviewed `DECLARATION_ID=SHA256` pair in protected deployment configuration outside the producer checkout. Save the JSON from `-f json` alongside it for later comparison. Generating the expected value inside the deployment job defeats the check.
3. Add `--require-agreement "$MONITOR_AGREEMENT"` to the existing `release gate` command. Repeat for up to 32 declarations on this producer. The check also applies with `--rollout-sha256`. Offline verification cannot establish current terms.

The digest covers declaration identity, service and team IDs, environments, interface ID, protocol, operation, sorted distinct fields, any declared version and the condition including its ID and public key. A new contract can retain those terms. Recreating a condition requires a new review even with the same trigger. Traffic, timestamps and labels can change independently. A match establishes current registry state. It cannot prove uninterrupted enforcement, independent team ownership, actual field reads or successful consumer tests.

Use `tessera_inspect_service` with `section: "terms"`, `service` and `dependency_id` to review a single declaration. Its `inspection_id` is the digest of all terms. Supply the saved digest as `expected_inspection` to detect changes, and follow `next_arguments` for more fields. For HTTP clients, repeat `agreement_id` on the contract's `GET release-status` or `GET rollout` request. Compare **every** requested entry of `agreement_sha256` with the protected values, even when `current` is true. Hold deployment on any error, missing digest or mismatch.

#### Registry holds

| Example hold | Next check |
|---|---|
| `superseded` | Compare the active contract ID to the artifact. Recover the intended publication from the trusted build record. |
| `rollout_required` | Check the latest direct review and verify it with `--rollout-sha256`. |
| `new_consumer` or `impact_changed` | Follow the operation, affected field or call site to the current consumer. Check whether its usage changed. |
| `conditions_changed` or `scope_removed` | Review the declaration history with its owner. Removing a condition cannot retroactively satisfy it. |
| `producer_transferred` or `consumer_transferred` | Confirm the current team's authority and obtain a fresh decision. |
| `unidentified_callers` | Investigate the observed operation and identify the missing caller. |

Holds go to stdout with a nonzero exit. A wrong pin, missing receipt, unsupported server or comparison failure also fails the command. Stop on any error. A historical response cannot be edited to clear a hold. Correct inaccurate registrations and rerun, or arrange a reviewed replacement and verify its own receipt. The server can evaluate only the evidence available to it. An uninstrumented external client may be invisible.

The check reports the state at `checked_at`. It neither reserves that state nor observes your deployed binaries. Serialize competing deployments, run the check immediately before rollout and verify the artifact independently. In the browser, use **Version History & Spec → Release evidence → Check current status** to inspect the same registry snapshot for a contract. The browser does not apply the independent pins from your job.

### Review a direct rollout

Use a separate rollout review when a deployment skipped a version or a
consumer added a condition after publication. The review covers the exact
step from the deployed contracts to the active publication. It preserves
the original receipt and versions. **Opening a review puts the entire
publication on hold.** From then on, the gate requires the latest review
digest even when deploying from the original baseline. The ordinary gate
reports `rollout_required`. Keep all registry replicas upgraded so every
server enforces this rule.

Use an authenticated registry. Keep the original publication digest and
the deployment inventory in trusted storage. The publication must have
authenticated authors and approvals, with no overrides or unresolved
coverage gaps. Each required consumer must have a team.

**Producer.** [Diagnose the direct rollout in MCP](mcp-agents.md#diagnose-a-skipped-release)
or run the preview below. Check every starting contract, the candidate,
findings and required consumers. Use the preview's `scope_sha256` as
`SCOPE_SHA256`. Supply one baseline per interface as in the gate.

```sh
tessera release rollout preview --contract "$CONTRACT_ID" \
  --from-contract "$DEPLOYED_ORDERS_CONTRACT_ID" -f json

tessera release rollout propose --contract "$CONTRACT_ID" \
  --from-contract "$DEPLOYED_ORDERS_CONTRACT_ID" \
  --sha256 "$RECEIPT_SHA256" --scope-sha256 "$SCOPE_SHA256" \
  --if-review none
```

One rollout review is current per atomic publication. To replace it,
check `release rollout show --contract "$CONTRACT_ID"` and pass its
`review_sha256` instead of `none`. Replacement supersedes every previous
rollout decision, including blocks. Every required consumer starts
unanswered. Preserve the new **proposal** digest independently.

**Consumer.** Read the direct review and compare its proposal digest to
the expected value. Inspect the starting contracts and obtain the exact
target files. Where a signed check is required, run the consumer tests
against the target and use [the signing and verification commands](#require-signed-consumer-checks)
with this proposal and the actual deployment pins. A signature on the
original ChangeSet will fail. The consumer owner can then respond.

```sh
tessera release rollout show --contract "$CONTRACT_ID" --proposal > proposal.json

# After the tests, signing and independent verification
tessera release rollout respond approved --contract "$CONTRACT_ID" \
  --consumer "$BILLING_ID" --proposal-sha256 "$PROPOSAL_SHA256" \
  --if-response none --attestation proof.json
```

Omit `--attestation` for an unsigned condition. Use `blocked` to hold
deployment. To change a response, supply its exact ID from `rollout show`
instead of `none`. Signed approvals require new proof for that ID.

**Deployer.** After collecting approvals, review the decisions and
retain the final **review** digest. Run the [deployment gate](#recheck-the-registry-at-rollout)
with all the original inputs, including the publication checksum, deployed
IDs, trusted keys and active consumer revisions. Add
`--rollout-sha256 "$REVIEW_SHA256"`. This checks the target against the
publication and applies the deployment and consumer requirements to the
direct review. A changed response invalidates the pin. A stale comparison,
new requirement, missing approval or superseded contract stops the gate.
Serialize deployments and check again after any delay.

#### Reconstruct an earlier decision

Keep the successful gate's `rollout_event_id`, `review_sha256`, original
publication pins, deployment inventory and trusted verification inputs
in the deployment record. Keep the report itself with the consumer. A
subsequent block changes today's verdict. It must still be possible to
check exactly which decisions the earlier job saw.

```sh
tessera release show --contract "$CONTRACT_ID" -f json > publication.json
tessera release rollout show --contract "$CONTRACT_ID" \
  --at-event "$ROLLOUT_EVENT_ID" > review.json
```

The archive contains the proposal and the latest response per consumer
through that event, including the selected response itself. An event from
another publication cannot select a review. You can retrieve old reviews
even after a different version becomes active.

Run the following check offline, restoring the exact deployment inputs
from the trusted record. Repeat any reader commit and test requirements
from that deployment.

```sh
tessera release verify --file publication.json --rollout-file review.json \
  --contract "$CONTRACT_ID" --sha256 "$RECEIPT_SHA256" \
  --rollout-sha256 "$REVIEW_SHA256" \
  --from-contract "$DEPLOYED_ORDERS_CONTRACT_ID" \
  --trusted-key "$BILLING_ID=billing.pub.pem" --report invoices.xml \
  --junit-test 'billing.orders#test_invoice' -f json
```

Look for `historical: true` and `verified: true`. Only the live gate
checks current state. An archive cannot establish whether deployment
actually happened. Never use a digest read from the file itself as a
trusted pin.

### Handle a stale review in automation

With `--format json`, command results go to stdout. Operational errors go to stderr as a JSON object with an `error` message, a `code` when available and a numeric `status` for structured HTTP errors. Both the local publication check and the final server check report `CHECK_STALE`. A failed policy verdict such as a breaking change stays on stdout and exits nonzero.

```bash
token=$(jq -er '.check_token' verdict.json) || exit 1
if ! tessera publish --format json --check-token "$token" > publish.json 2> error.json; then
  if jq -e '.code == "CHECK_STALE"' error.json >/dev/null; then
    echo "Review the changed impact before submitting again." >&2
  else
    cat error.json >&2
  fi
  exit 1
fi
```

### Merge a stale proposal

Run `tessera changeset show ID` on a pending review. For `CHANGESET_IMPACT_CHANGED`, use `tessera changeset refresh ID` to recalculate who needs to approve. For `CHANGESET_STALE`, a newer version of a contract has shipped. The producer team or an administrator can preview a replacement.

```sh
tessera changeset rebase ID --format json > preview.json
jq '{status, summary, conflicts, changes: .check.changes, consumers: .check.affected_services}' preview.json
```

Tessera compares the reviewed baseline, the active contract and the proposed contract. It merges independent OpenAPI mapping edits and treats arrays as whole values. For example, a new published endpoint can coexist with a proposed response field removal. Verify the full merged specification, including references, descriptions and formatting, before replacing the review. Formatting and comments can change.

If `status` is `conflict`, inspect `conflicts[].message` for each interface.

- **No overlaps to choose from**. Two edits to different keys can still be incompatible. For example, the active contract sets `minLength: 5` on a string ID while the proposal adds `maxLength: 3`. The combined field cannot accept any string. Tessera withholds the replacement token. Reconcile the limits in the source, then check a new submission against the active contract. The pending review stays in place.
- **Overlapping keys**. Each overlap lists its JSON pointer, the old value, the active value and the proposed value as YAML fragments. A JSON null means that the key is absent. To keep the proposed version string and the active tags, create a file named `choices.json` with the interface name, the active contract ID from the preview and the relevant paths.

```json
{
  "orders-http": {
    "active_contract_id": "ID-FROM-PREVIEW",
    "paths": {"/info/version": "proposed", "/tags": "active"}
  }
}
```

```sh
tessera changeset rebase ID --choices choices.json --format json > preview.json
```

After reviewing the result, use the token from this preview. Omit `--choices choices.json` on both commands when the preview required no choices.

```sh
token=$(jq -er 'select(.status == "ready") | .rebase_token' preview.json) || exit 1
tessera changeset rebase ID --choices choices.json --apply "$token"
```

The server repeats the check inside the transaction. A stale token stops the replacement. The new review starts with fresh versions for changed baselines and no approvals. The old review and its responses remain available for audit. Rebasing never publishes a contract or edits the repository. Keep the merged document in sync with your source files.

If the proposed values are already live, `already_applied` lets you know the old review can be withdrawn. For `resubmit`, the merged document no longer needs a proposal. Verify the merged specs and follow the normal publication flow. Simultaneous edits to Protobuf or GraphQL sources, conflicting guarantees, ambiguous YAML and policy changes can require manual reconciliation.

## GitHub Actions for a service repository

Set the repository variable `TESSERA_URL` and the secret `TESSERA_API_KEY`. Use a credential with only the permissions required for each job. For untrusted contributions, run the offline review with no secrets. The server gate below assumes trusted same-repository branches. The publish job runs only after a push to `main`.

Set `TESSERA_REVISION` to a full tested **Go v2 commit SHA** from [Tessera](https://github.com/ashita-ai/tessera). This builds the CLI with its embedded UI and works before the first binary release. Older Python releases do not include the Go CLI. In the example, update the path filters to include every specification referenced by the manifest.

```yaml
name: Tessera Contract Gate

on:
  pull_request:
    paths:
      - "tessera.yaml"
      - "tessera.yml"
      - "api/**"
      - "proto/**"
      - "schema/**"
  push:
    branches: [main]
    paths:
      - "tessera.yaml"
      - "tessera.yml"
      - "api/**"
      - "proto/**"
      - "schema/**"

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
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - uses: actions/setup-go@v7
        with:
          go-version: '1.26.x'
          cache: false
      - name: Install Tessera CLI
        env:
          REV: ${{ vars.TESSERA_REVISION }}
        run: |
          [[ "$REV" =~ ^[0-9a-f]{40}$ ]] || exit 1
          src=$(mktemp -d)
          git -C "$src" init --quiet
          git -C "$src" fetch --depth 1 https://github.com/ashita-ai/tessera.git "$REV"
          git -C "$src" checkout --quiet --detach "$REV"
          cd "$src"
          CGO_ENABLED=0 go build -trimpath -o "$RUNNER_TEMP/tessera" ./cmd/tessera
          echo "$RUNNER_TEMP" >> "$GITHUB_PATH"

      - name: Run Tessera contract & blast-radius check
        id: check
        env:
          TESSERA_URL: ${{ vars.TESSERA_URL }}
          TESSERA_API_KEY: ${{ secrets.TESSERA_API_KEY }}
        run: |
          set +e
          tessera check --require-baseline \
            --format markdown > tessera-report.md
          EXIT_CODE=$?
          echo "exit_code=$EXIT_CODE" >> "$GITHUB_OUTPUT"
          cat tessera-report.md
          exit 0

      - name: Post or update PR comment
        uses: actions/github-script@v9
        with:
          script: |
            const fs = require('fs');
            const marker = '<!-- tessera-contract-check -->';
            const report = fs.readFileSync('tessera-report.md', 'utf8');
            const body = `${marker}\n${report}`;

            const { data: comments } = await github.rest.issues.listComments({
              owner: context.repo.owner,
              repo: context.repo.repo,
              issue_number: context.issue.number,
            });
            const existing = comments.find(c => c.user.login === 'github-actions[bot]' && c.body?.startsWith(marker));
            if (existing) {
              await github.rest.issues.updateComment({
                owner: context.repo.owner,
                repo: context.repo.repo,
                comment_id: existing.id,
                body,
              });
            } else {
              await github.rest.issues.createComment({
                owner: context.repo.owner,
                repo: context.repo.repo,
                issue_number: context.issue.number,
                body,
              });
            }

      - name: Fail PR if the contract check failed
        if: steps.check.outputs.exit_code != '0'
        run: |
          echo "Check the baseline, server response and consumer impact in the job log."
          exit 1

  contract-publish:
    if: github.event_name == 'push' && github.ref == 'refs/heads/main'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - uses: actions/setup-go@v7
        with:
          go-version: '1.26.x'
          cache: false
      - name: Install Tessera CLI
        env:
          REV: ${{ vars.TESSERA_REVISION }}
        run: |
          [[ "$REV" =~ ^[0-9a-f]{40}$ ]] || exit 1
          src=$(mktemp -d)
          git -C "$src" init --quiet
          git -C "$src" fetch --depth 1 https://github.com/ashita-ai/tessera.git "$REV"
          git -C "$src" checkout --quiet --detach "$REV"
          cd "$src"
          CGO_ENABLED=0 go build -trimpath -o "$RUNNER_TEMP/tessera" ./cmd/tessera
          echo "$RUNNER_TEMP" >> "$GITHUB_PATH"

      - name: Publish contracts to Tessera
        env:
          TESSERA_URL: ${{ vars.TESSERA_URL }}
          TESSERA_API_KEY: ${{ secrets.TESSERA_API_KEY }}
        run: |
          tessera publish \
            --ref "$GITHUB_SHA" \
            --actor "$GITHUB_ACTOR"
```

### What the PR Comment Looks Like

When `tessera check --format markdown` detects a breaking change, it renders a clean Markdown report directly on the PR:

```markdown
## 🚨 Tessera Contract Check: `orders-api`

Breaking change on orders-api impacts 2 downstream service(s) — requires atomic ChangeSet approval

### `orders-http` (openapi) `1.0.0` → `2.0.0`
- **BREAKING** `RESPONSE_FIELD_REMOVED`: Response field "total_cents" was removed from GET /orders/{id}

### Impacted Downstream Services
| Service | Team | Live Calls | Operations |
|---|---|---|---|
| `checkout-svc` | Commerce Core | 31400 | `GET /orders/{id}` |
| `fulfillment-worker` | Commerce Core | 1890 | `GET /orders/{id}` |
```

## Offline Diff Gate (No Tessera Server Required)

For multi-file contracts, run `tessera review --base origin/main` to include changes to tracked message imports. For a single self-contained file, compare the two versions directly.

```bash
git show origin/main:proto/orders.proto > /tmp/old.proto
tessera diff /tmp/old.proto proto/orders.proto --mode backward --format table
```

`tessera diff` exits with status `1` on any breaking wire, schema, or AST regression.

## Single-Spec Mode (Without `tessera.yaml`)

If a repo doesn't have a `tessera.yaml`, pass `--service` and `--spec` directly:

```bash
tessera check \
  --server https://tessera.internal:9440 \
  --service orders-api \
  --interface orders-http \
  --spec api/openapi.yaml \
  --format json
```

## How Tessera itself ships

To verify application discovery locally, run `make test-projects` with Git, Go, jq and Helm installed. The command downloads eleven pinned revisions into a temporary directory, scans each twice and checks selected relationships and repeatability. It never starts the applications or contacts a cluster. For offline use, set `TESSERA_SAMPLES_DIR` to a directory containing clean checkouts at the revisions listed in `scripts/check-public-projects.sh`. Name each checkout after the repository.

The checks cover LibreDesk’s frontend calls to its Go service and Immich’s CLI upload operation. The tests check the version call in Airflow, Superset's theme endpoint, 255 Flask-AppBuilder route matches and ambiguous database instances, the cart calls in Online Boutique and the OpenTelemetry Demo, the voting app's emoji client, eShop's event bus reference and etcd's gRPC interfaces. The Airflow check also matches 139 public routes and 38 separately documented UI routes to source registrations. The [Python SDK check](../getting-started/airflow.md#add-a-separately-released-sdk) compares a second checkout against both the full server and a standalone API file. It verifies that the 134 shared operations produce one general link and zero inferred calls from generated methods. The suite tightens the polling interval in a copy of Airflow's API and checks the exact query parameter. It removes the pattern on eShop catalog IDs and checks that all seven affected responses are flagged while both requests remain compatible. It also deletes a shared response field from a copy of etcd's Swagger file and checks both affected operations.

In Bank of Anthos, the tests check four Python HTTP calls and a Java balance lookup against Flask and Spring routes. They also check that five clients resolve to the right database using source references and checked-in Kubernetes configuration. A dependency can identify a service without identifying an operation. Calls through custom wrappers need stronger evidence, such as matching traces.

For Kubernetes, the suite verifies Online Boutique's workload count, Service alias and checkout connection. It renders the pinned Airflow chart locally with the bundled PostgreSQL dependency. Expect eight workloads and 51 Secret references. The headless PostgreSQL Service belongs to the database workload. Five workloads mount a shared ConfigMap that names the API server and StatsD. The nine inferred links exclude the API server’s self-reference. Each has an unknown operation (`*`). Secret references alone establish no calls. Send traces to see which workloads actually communicate.

To run the same checks on GitHub, open the CI workflow, select **Run workflow** and enable **Check discovery against pinned open-source projects**. Ordinary pushes and pull requests skip the external downloads.

The [CI workflow](https://github.com/ashita-ai/tessera/actions/workflows/ci.yml) exercises the Go race suite against SQLite and PostgreSQL, verifies frontend tests and builds the Dockerfile from source. Native Linux runners for AMD64 and Arm64 build and start the release containers, check the embedded UI and inspect a seeded pending review. Linux, macOS and Windows runners each launch the matching AMD64 and Arm64 binaries on native hardware. The test opens a map from a fresh project and verifies the embedded UI. It exports a client span and server span separately, then checks that the graph records one call to the correct route, the initial scan stays unchanged and the project contains no unexpected files.

The Linux AMD64 job also opens the packaged app in Chrome at desktop and phone widths. It searches the scan report, verifies that Escape restores focus, and waits for the live map and request counter to update without a page reload. To reproduce this with Google Chrome installed, extract the downloads into `bin/release` and run these commands from the repository root. Replace `2.0.0-dev` with the packaged version when testing a release.

```bash
npm ci --prefix frontend --ignore-scripts
node scripts/smoke-download.mjs bin/release 2.0.0-dev --browser
```

The `tessera-downloads` artifact contains all six executables and `SHA256SUMS`. On Unix, restore the executable bit after extracting an artifact.

Pull requests and manual runs build previews only. Changes to documentation on `main` deploy through the Pages workflow. A push of a stable tag such as `v2.1.0` on a commit already in `main` runs all package checks before publishing the GitHub Release and the multi-platform image at `ghcr.io/ashita-ai/tessera`. Use a protected tag rule to limit release permission to maintainers. The release job uses the repository token with package and contents write access. Ensure the repository can write to the package and set package visibility appropriately for your users.

To check a Linux release, download the binary and checksum file from the same release. Run these commands in the download directory.

```bash
grep '  tessera-linux-amd64$' SHA256SUMS | sha256sum --check
chmod +x tessera-linux-amd64
./tessera-linux-amd64 --version
./tessera-linux-amd64 demo
```
