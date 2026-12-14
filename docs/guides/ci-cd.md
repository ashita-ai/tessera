# CI/CD & PR Gates

## Start without a server

Run `tessera review --base origin/main --format json` in a checkout with the base revision available. The comparison includes all tracked changes in the working tree, including staged files. It checks standalone schemas, flags deletions and includes migration suggestions. Stage new files first. The command exits nonzero if checks fail or it finds a breaking change. Inspect `invalid_count` and `breaking_count` in the JSON report. This comparison uses the exact revision you provide.

## Check consumers on a running server

For `check` and `publish`, use `--interface` to target a specific interface. With a single `--spec`, Tessera tries the filename stem and then a unique interface of that protocol. If several match, it asks you to specify one. Use an explicit name when creating a second interface. A spec-only submission preserves operational guarantees. A manifest submits the full policy.

On established services, run `tessera check --require-baseline`. If any interface lacks an active contract, the CLI returns exit code 1 and lists the interfaces in `missing_baselines`. This protects a PR gate against a failed initial import, a misspelled interface or a check against the wrong environment. Import the current released contract before checking the candidate. For a deliberately new interface, the default check permits first publication and identifies the missing baseline.

The two commands have different roles in CI.

- **`tessera check`** — Dry-run diff against active contracts and live consumer topology. Outputs `table`, `markdown` (ready for PR comments!), or `json`. Exits `0` if `safe_to_ship: true`, or `1` if a breaking change impacts active consumers.
- **`tessera publish`** — Runs on merge to `main`: auto-publishes compatible changes immediately, or opens **one atomic ChangeSet** and alerts affected teams if breaking changes require sign-off.

## GitHub Actions: PR Contract Gate + Auto-Comment

Add `.github/workflows/tessera-contracts.yml` to any service repository containing a `tessera.yaml`:

```yaml
name: Tessera Contract Gate

on:
  pull_request:
    paths:
      - "tessera.yaml"
      - "api/**"
      - "proto/**"
      - "schema/**"
  push:
    branches: [main]
    paths:
      - "tessera.yaml"
      - "api/**"
      - "proto/**"
      - "schema/**"

permissions:
  contents: read
  pull-requests: write

jobs:
  contract-check:
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-latest
    env:
      TESSERA_URL: ${{ vars.TESSERA_URL }} # e.g. https://tessera.internal:9440
      TESSERA_API_KEY: ${{ secrets.TESSERA_API_KEY }}
    steps:
      - uses: actions/checkout@v4

      - name: Install Tessera CLI
        run: |
          curl -fsSL "https://github.com/ashita-ai/tessera/releases/latest/download/tessera-linux-amd64" \
            -o /usr/local/bin/tessera
          chmod +x /usr/local/bin/tessera

      - name: Run Tessera contract & blast-radius check
        id: check
        continue-on-error: true
        run: |
          set +e
          tessera check --require-baseline \
            --manifest tessera.yaml \
            --format markdown > tessera-report.md
          EXIT_CODE=$?
          echo "exit_code=$EXIT_CODE" >> "$GITHUB_OUTPUT"
          cat tessera-report.md
          exit 0

      - name: Post or update PR comment
        uses: actions/github-script@v7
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
            const existing = comments.find(c => c.body && c.body.includes(marker));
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

      - name: Fail PR if breaking change blocks consumers
        if: steps.check.outputs.exit_code != '0'
        run: |
          echo "Breaking change detected with active downstream consumers. Open or approve a ChangeSet before merging."
          exit 1

  contract-publish:
    if: github.event_name == 'push' && github.ref == 'refs/heads/main'
    runs-on: ubuntu-latest
    env:
      TESSERA_URL: ${{ vars.TESSERA_URL }}
      TESSERA_API_KEY: ${{ secrets.TESSERA_API_KEY }}
    steps:
      - uses: actions/checkout@v4

      - name: Install Tessera CLI
        run: |
          curl -fsSL "https://github.com/ashita-ai/tessera/releases/latest/download/tessera-linux-amd64" \
            -o /usr/local/bin/tessera
          chmod +x /usr/local/bin/tessera

      - name: Publish contracts to Tessera
        run: |
          tessera publish \
            --manifest tessera.yaml \
            --ref "${{ github.sha }}" \
            --actor "${{ github.actor }}"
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

Even before deploying a central Tessera server, you can run `tessera diff` directly against `origin/main` in any CI pipeline:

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
