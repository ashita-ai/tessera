# Git Repository Sync & Local Discovery

Tessera v2 can continuously sync Git repositories (and scan local directories) to automatically populate services, teams (from `CODEOWNERS`), contracts (OpenAPI, `.proto`, `.graphql`), and static dependency edges (from `tessera.yaml`, `docker-compose.yml`, and Kubernetes manifests).

## What the Scanner Discovers

When Tessera syncs a Git repository or scans a directory, it walks the tree (skipping `.git`, `node_modules`, `vendor`, `dist`, `build`, and hidden dot-directories) and extracts:

1. **Declarative Manifests (`tessera.yaml` / `tessera.yml`)** — Full service metadata, team ownership, protocol-typed interfaces, SLO guarantees, and explicit `dependencies` (with `used_fields`).
2. **API Specifications** — Automatically detects:
   - OpenAPI 3.0 / 3.1 (`.yaml`, `.yml`, `.json`)
   - Protobuf / gRPC (`.proto`)
   - GraphQL SDL (`.graphql`, `.gql`)
3. **Docker Compose (`docker-compose.yml`, `compose.yml`)** — Extracts service definitions under `services:`, explicit `depends_on:` edges, and cross-service environment URLs (such as `ORDERS_API_URL=http://orders-api:8080`).
4. **Kubernetes Manifests** — Parses `Deployment`, `Service`, and `Ingress` resources to discover service names and environment-injected upstream service URLs.
5. **Team Ownership (`CODEOWNERS`, `.github/CODEOWNERS`, `docs/CODEOWNERS`)** — Maps path patterns to teams so discovered services attach to the right owners automatically.

## 1. Register a Git Repository

Register a repository via `POST /api/v1/repos` to enable background polling:

```bash
curl -s -X POST http://localhost:9440/api/v1/repos \
  -H "Content-Type: application/json" \
  -d '{
    "name": "acme-platform",
    "url": "https://github.com/acme/platform-services.git",
    "branch": "main",
    "sync_interval_seconds": 300,
    "enabled": true
  }' | jq
```

For private repositories, pass an access token (or configure Git credentials / SSH keys in the Tessera runtime environment):

```bash
curl -s -X POST http://localhost:9440/api/v1/repos \
  -H "Content-Type: application/json" \
  -d '{
    "name": "acme-private-services",
    "url": "https://github.com/acme/private-services.git",
    "branch": "main",
    "auth_token": "ghp_your_readonly_token",
    "sync_interval_seconds": 600
  }' | jq
```

## 2. Manage & Trigger Syncs

```bash
# List connected repositories and last sync status
curl -s http://localhost:9440/api/v1/repos | jq

# Trigger an immediate on-demand sync
curl -s -X POST http://localhost:9440/api/v1/repos/<repo-id>/sync | jq

# Update polling interval or branch
curl -s -X PATCH http://localhost:9440/api/v1/repos/<repo-id> \
  -H "Content-Type: application/json" \
  -d '{"branch": "production", "sync_interval_seconds": 120}' | jq

# Remove a connected repository
curl -s -X DELETE http://localhost:9440/api/v1/repos/<repo-id>
```

## 3. Local Directory Scanning

### CLI Preview (No Server Required)

Run `tessera explore <directory>` and select **View scan report** on the map. The report keeps the initial scan in memory. You can search source paths, operation names and service names without another filesystem scan. Start a new session to inspect a changed checkout.

From a project directory, run a preview before importing a baseline.

```bash
tessera scan .
tessera scan ../another-project --format json
```

1. Check which service owns each contract. In a monorepo, Tessera separates a valid OpenAPI client copy when it can identify a single producer by title, overlapping operations, route registrations and an actual caller. An explicit `tessera.yaml` declaration takes precedence. The report names both files and lists missing and extra operations in `client_snapshots`.
2. Follow an operation-specific dependency to its repository-relative file and line. Tessera matches Go and JavaScript or TypeScript calls against known routes. Dynamic URLs and ambiguous producers can leave a service without an operation match. Confirm the connection with traces or a manifest. An inferred call shows a possible dependency. Request counts come from traces.
3. Open **Matched routes** in the scan results or inspect `route_matches` in JSON. Each entry pairs a registered method and path with the source file, line and matching OpenAPI operation. Tessera can follow nested FastAPI routers through explicit imports, literal prefixes and multiline decorators. For [Flask-AppBuilder](https://flask-appbuilder.readthedocs.io/en/latest/rest_api.html), it follows explicit `add_api` registrations to `@expose` methods with a literal resource name and a matching OpenAPI operation. For example, the Superset theme handler at `/<int:pk>` maps to `DELETE /api/v1/theme/{pk}`. Conditional registrations, inherited handlers and dynamic mounts can remain unresolved. A route match establishes neither payload compatibility nor live traffic.
4. Read `implementation_findings` before publishing. An invalid OpenAPI document cannot establish a baseline. A route present only in code may be intentionally private. If no routes match, check the server prefix and service ownership. Tessera skips inferred documents when checking source coverage.
5. For a Go JSON response warning, inspect the indicated encoder. Tessera checks named structs written to an HTTP response directly or through one local helper. It flags groups of fields that appear at the top level in Go and under a common parent in the documented 200 response. Custom marshaling, ambiguous handlers and dynamic values can prevent detection. Confirm the behavior with a response fixture.

Use `tessera serve --scan .` to import locally and inspect the map. With an existing server, `tessera scan . --import` asks the server to read its filesystem. Make sure the project directory is visible to the server.

### Server-Side Local Scan (`POST /api/v1/discover/scan`)

If Tessera has local filesystem access (e.g., a mounted monorepo volume in dev or CI), trigger a scan directly:

```bash
curl -s -X POST http://localhost:9440/api/v1/discover/scan \
  -H "Content-Type: application/json" \
  -d '{"path": "/workspace/platform-services"}' | jq
```

## Recommended Monorepo Layout

```text
platform-services/
├── .github/
│   └── CODEOWNERS
├── docker-compose.yml
└── services/
    ├── orders-api/
    │   ├── tessera.yaml
    │   ├── api/openapi.yaml
    │   └── proto/orders.proto
    ├── billing-svc/
    │   ├── tessera.yaml
    │   └── api/openapi.yaml
    └── web-bff/
        ├── tessera.yaml
        └── schema/storefront.graphql
```

Pair Git repo sync with [CI/CD PR Gates](ci-cd.md) so repo sync keeps baseline contracts fresh while `tessera check` catches breaking changes **before** PRs merge.

## When an inferred call disappears

Each connected repository, one-off checkout, Docker discovery and Kubernetes import contributes its own evidence. On refresh, Tessera removes inferred calls that disappeared from that source. A link remains visible if another source still reports it. A namespace-scoped Kubernetes refresh updates that namespace's callers. A failed topology write rolls back the evidence refresh.

For example, a Compose file and a Kubernetes deployment can both connect checkout to payments. If you update the deployment to call a new backend, Tessera keeps the old dependency until the Compose file also changes. Traffic observations and explicit declarations, including those from `tessera.yaml`, have separate lifetimes. A rescan leaves them intact.

One-off local imports use the checkout's absolute path to identify repeat scans. Moving the checkout creates a new source. Static records from older versions have no recorded origin. Tessera only manages their lifetime after a scan rediscovers them.
