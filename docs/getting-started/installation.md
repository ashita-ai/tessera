# Installation

Tessera v2 ships as a single static Go binary (`CGO_ENABLED=0`) with the React + D3 UI embedded via `go:embed` and a pure-Go SQLite driver (`modernc.org/sqlite`) alongside PostgreSQL (`pgx/v5`). Install Git for repository sync and local revision reviews.

## Option 1: Build from Source

### Prerequisites

- **Go 1.26.5+** (matching `go.mod`)
- **Node.js 22.6+ & npm** (only required when building the embedded web UI)

```bash
git clone https://github.com/ashita-ai/tessera.git
cd tessera

# Build the React + D3 frontend and compile the static Go binary to ./bin/tessera
make all

# Optional: install into your PATH
cp bin/tessera /usr/local/bin/tessera
tessera --help
```

To rebuild only the Go binary (reusing the previously built `internal/ui/dist` assets):

```bash
make build
```

To build a fully static Linux binary (`CGO_ENABLED=0`):

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o bin/tessera-linux-amd64 ./cmd/tessera
```

## Option 2: Docker (Single Container with SQLite)

The repository includes a multi-stage `Dockerfile` (Node 22 UI build &rarr; Go 1.26 static build &rarr; Alpine 3.23 runtime image):

```bash
docker build -t tessera:v2 .

docker run --rm \
  -p 127.0.0.1:9440:9440 \
  -p 127.0.0.1:4317:4317 \
  -v tessera_data:/data \
  tessera:v2
```

By default, the container runs:

```bash
tessera serve  # The working directory is /data. Set DATABASE_URL to override SQLite.
```

## Option 3: Docker Compose (with PostgreSQL 16)

For production-like setups backed by PostgreSQL:

```bash
docker compose up --build
```

This starts:

- `db` — PostgreSQL 16 (`postgres://tessera:tessera@db:5432/tessera?sslmode=disable`) with a persistent volume.
- `tessera` — Tessera v2 listening on `:9440` (HTTP API, Web UI, OTLP/HTTP, MCP, `/docs`) and `:4317` (OTLP/gRPC).

See the [Docker & PostgreSQL Guide](../guides/docker.md) for production hardening, TLS termination, and Kubernetes deployment manifests.

## Verify Your Installation

```bash
curl -s http://localhost:9440/healthz
```

Expected response:

```json
{
  "dialect": "sqlite",
  "status": "ok",
  "version": "2.0.0-dev"
}
```
