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
