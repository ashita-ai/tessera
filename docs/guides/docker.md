# Docker & PostgreSQL Deployment

Tessera builds into a minimal Alpine image running as non-root user `tessera` (UID `10001`) with Git installed for repository sync. It exposes two ports:

- **`:9440`** — REST v1 API, embedded React + D3 UI, OTLP/HTTP (`/v1/traces`), HTTP MCP (`/mcp`), `/docs`, `/openapi.yaml`, and `/healthz`
- **`:4317`** — Embedded OTLP/gRPC trace receiver

Looking to map Kubernetes workloads *with* Tessera rather than deploy Tessera itself? See [Kubernetes Discovery](kubernetes.md).

---

## Quick Start With Docker Compose (PostgreSQL 16)

The repository includes a local `docker-compose.yml` binding strictly to loopback (`127.0.0.1`):

```bash
docker compose up --build
```

Open [http://localhost:9440](http://localhost:9440) once both containers report healthy.

---

## Production Docker Compose Example

Pin a published v2 release tag from [GitHub Releases](https://github.com/ashita-ai/tessera/releases) (or build from source with `docker build -t tessera:local .`). Enable API key authentication (`AUTH_DISABLED=false`), configure webhook domain allowlists, and use strong PostgreSQL credentials:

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

Before turning on `AUTH_DISABLED=false` on a brand-new database, bootstrap an initial team and admin key on loopback (see [Authentication & API Key Scopes](../getting-started/configuration.md#authentication-api-key-scopes)).

---

## Single-Container SQLite Deployment

For smaller teams or staging environments, run a single container with a persistent SQLite volume (no external database needed):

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

---

## Deploying Tessera on Kubernetes

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: tessera
spec:
  replicas: 2 # requires PostgreSQL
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
            initialDelaySeconds: 5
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

!!! note "Horizontal Scaling & Trace Correlation"
    Use PostgreSQL (`DATABASE_URL=postgres://...`) whenever running `replicas > 1`. If multiple replicas ingest OTLP spans, route both client and server spans of a trace to the same replica (e.g., via Collector load-balancing by `traceID`) so in-memory span correlation can pair them.

See [Configuration](../getting-started/configuration.md) for all environment variables and [Kubernetes Discovery](kubernetes.md) for mapping your cluster's services into Tessera.
