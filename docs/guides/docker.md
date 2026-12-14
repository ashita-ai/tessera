# Docker & PostgreSQL Deployment

Tessera v2 builds into an Alpine container with Git running as non-root user `tessera` (UID `10001`), exposing:

- **`:9440`** — HTTP REST v1 API, embedded React + D3 Web UI, OTLP/HTTP (`/v1/traces`), MCP (`/mcp`), `/docs`, `/openapi.yaml`, and `/healthz`
- **`:4317`** — Embedded OTLP/gRPC trace receiver

## Quick Start with Docker Compose (PostgreSQL 16)

The repository includes a ready-to-run `docker-compose.yml`:

```bash
docker compose up --build
```

Open [http://localhost:9440](http://localhost:9440) once both containers report healthy.

## Production Docker Compose Example

Use a published v2 image tag from [Tessera releases](https://github.com/ashita-ai/tessera/releases). Before the first v2 release, build from your checkout with `docker build -t tessera:local .` and substitute `tessera:local` for the registry image below. For Kubernetes, push that build to a registry your nodes can access.

For production, enable API key authentication (`AUTH_DISABLED=false`), configure webhook signing and domain allowlists, and use strong PostgreSQL credentials:

```yaml
services:
  db:
    image: postgres:16-alpine
    restart: unless-stopped
    environment:
      POSTGRES_USER: tessera
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}
      POSTGRES_DB: tessera
    volumes:
      - postgres_data:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U tessera"]
      interval: 5s
      timeout: 5s
      retries: 5

  tessera:
    image: ghcr.io/ashita-ai/tessera:latest
    restart: unless-stopped
    ports:
      - "9440:9440"
      - "4317:4317"
    environment:
      DATABASE_URL: postgres://tessera:${POSTGRES_PASSWORD}@db:5432/tessera?sslmode=disable
      TESSERA_HTTP_ADDR: ":9440"
      TESSERA_OTLP_GRPC_ADDR: ":4317"
      ENVIRONMENT: production
      AUTH_DISABLED: "false"
      TESSERA_ZOMBIE_DAYS: "30"
      WEBHOOK_SECRET: ${WEBHOOK_SECRET}
      WEBHOOK_ALLOWED_DOMAINS: hooks.slack.com
      CORS_ALLOWED_ORIGINS: https://tessera.example.com
    depends_on:
      db:
        condition: service_healthy
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://127.0.0.1:9440/healthz"]
      interval: 30s
      timeout: 5s
      start_period: 5s

volumes:
  postgres_data:
```

## Single-Container SQLite Deployment

For smaller teams or staging clusters, run Tessera with a persistent SQLite volume (zero external database required):

```bash
docker run -d --name tessera \
  --restart unless-stopped \
  -p 9440:9440 \
  -p 4317:4317 \
  -v tessera_data:/data \
  -e DATABASE_URL="sqlite:///data/tessera.db" \
  -e AUTH_DISABLED="false" \
  ghcr.io/ashita-ai/tessera:latest
```

## Map a Kubernetes application

Tessera itself can run outside the cluster. Use repository scans to identify contract owners and code references. Use rendered manifests or a live deployment to check the actual workload names and declared connections. Use OTLP spans to verify traffic, individual calls and latency.

Repository scans skip Kubernetes manifests in `testdata`, `__tests__` and `fixtures` directories, invalid Kubernetes names and sibling YAML files listed only as Kustomize patches. A directory named `deploy/test` still counts as an environment. Tessera does not apply overlays during a source scan. For the exact resources in an overlay, render it first and pipe the output to `tessera explore --k8s - -n shop`, replacing `shop` with the target namespace.

Start with a rendered chart, a multi-document YAML file or a JSON List. Local preview accepts up to 32 MiB. The CLI ignores Secret and ConfigMap resources and counts environment references without resolving them. Keep the original render private because it can include sensitive values.

When you have the application source, run `tessera explore .` in the repository as well. The repository scanner can match a literal environment lookup in Go, JavaScript, TypeScript, Python or Java to a Kubernetes Service using a checked-in ConfigMap. It checks the workload and ConfigMap in the same directory and namespace, including `envFrom` prefixes and `configMapKeyRef`. It only uses supported address keys and skips conflicting targets. A shared import by itself adds no dependencies. The evidence points to the code that reads the address. Confirm actual calls with traces. No cluster permissions are needed.

```bash
helm template my-app ./chart --namespace shop | tessera explore --k8s - -n shop
helm template my-app ./chart --namespace shop | tessera discover k8s --file - -n shop
tessera discover k8s --file manifests.yaml -n shop --format json
```

A namespace flag filters the preview and supplies the namespace for documents that omit it. Without a flag, those documents belong to `default`. File preview cannot be combined with `--context`, `--import` or `--import-local`.

### Import from your workstation

A containerized Tessera server can receive a map without a kubeconfig or cluster access. With `kubectl` configured on your workstation, preview one namespace and then send its map to a trusted Tessera server.

```bash
tessera discover k8s --context dev --namespace shop
tessera discover k8s --context dev --namespace shop --import-local --server http://127.0.0.1:9440
```

`--import-local` sends workload identities, Service bindings, node types, reference counts and inferred links. The CLI keeps raw manifests, environment variables, container images, labels and kubeconfig on the workstation. The server replaces Kubernetes bindings and inferred dependencies for that namespace, including when a complete query returns no workloads. An authenticated server requires an admin key. Use the `TESSERA_API_KEY` environment variable and HTTPS for a remote server.

The browser and the existing `--import` flag run kubectl on the **server**. Choose that option when the server has kubectl, a configured context and network access to the cluster. The minimal Tessera image leaves kubectl out.

- Grant `list` on Services, Deployments, StatefulSets and DaemonSets in the selected namespace. No Secret or ConfigMap permission is needed. Omitting the namespace queries all namespaces and filters out the standard system namespaces.
- A Service that selects exactly one workload becomes an alias. Selectorless Services and those with several targets remain separate. Jobs and CronJobs are excluded. If kubectl lacks access to DaemonSets, the partial preview is read-only.
- A literal address in a container or init container environment variable can create a possible dependency. A shared configuration reference alone cannot prove that two applications call each other. If a chart supplies all connection strings through Secrets, the workload inventory can be complete and the link count can still be zero.
- Repeated imports preserve the identity of namespaced workloads when the namespace filter changes. Keep separate clusters in separate Tessera stores if they reuse namespace and workload names.

### Connect traces to the map

Point an OTLP/HTTP exporter at the printed local address with the path `/v1/traces`. In an Explore session the map and trace data last until you stop the process. For example, run the following in another terminal, substituting the address from Explore. Start your instrumented application from that terminal.

```bash
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:9440/v1/traces
export OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf
```

For a workload running inside a cluster, use a Collector with network access to your Tessera server. Loopback in a Pod refers to that Pod. Include [Kubernetes resource attributes](https://opentelemetry.io/docs/specs/semconv/resource/k8s/) on exported spans. Tessera matches `k8s.namespace.name` plus one of `k8s.deployment.name`, `k8s.statefulset.name` or `k8s.daemonset.name` to an imported workload. Otherwise it uses `service.name`.

An imported repository can supply Kubernetes Service DNS names before the first cluster import. The map and the trace receiver use the same namespace and selector evidence. Reimporting the same repository replaces its bindings. When repositories disagree, Tessera leaves the destination unresolved. A completed cluster import takes precedence throughout its namespace, including when it removes a Service. An all-namespace import takes precedence across the cluster.

For a client span without a matching server span, a peer address such as `api.shop.svc.cluster.local` can identify the workload selected by the Service. Short addresses like `api` require the caller's namespace. A database or queue span needs a network address and a matching node kind. Reimport after changing selectors. The next export uses the refreshed mapping and historical calls stay with their original targets.

## Kubernetes Deployment Snippet

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: tessera
spec:
  replicas: 2 # safe with PostgreSQL
  selector:
    matchLabels:
      app: tessera
  template:
    metadata:
      labels:
        app: tessera
    spec:
      containers:
        - name: tessera
          image: ghcr.io/ashita-ai/tessera:latest
          ports:
            - name: http
              containerPort: 9440
            - name: otlp-grpc
              containerPort: 4317
          env:
            - name: DATABASE_URL
              valueFrom:
                secretKeyRef:
                  name: tessera-secrets
                  key: database-url
            - name: AUTH_DISABLED
              value: "false"
            - name: ENVIRONMENT
              value: "production"
          livenessProbe:
            httpGet:
              path: /healthz
              port: http
            initialDelaySeconds: 5
            periodSeconds: 30
          readinessProbe:
            httpGet:
              path: /healthz
              port: http
            initialDelaySeconds: 3
            periodSeconds: 10
---
apiVersion: v1
kind: Service
metadata:
  name: tessera
spec:
  selector:
    app: tessera
  ports:
    - name: http
      port: 9440
      targetPort: 9440
    - name: otlp-grpc
      port: 4317
      targetPort: 4317
```

!!! note "Horizontal Scaling"
    When running `replicas > 1`, use PostgreSQL (`DATABASE_URL=postgres://...`). SQLite is intended for single-instance local, edge, or small-team deployments.
