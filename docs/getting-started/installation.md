# Installation

Tessera v2 ships as a single static Go binary (`CGO_ENABLED=0`) with the React + D3 UI embedded via `go:embed` and a pure-Go SQLite driver (`modernc.org/sqlite`) alongside PostgreSQL (`pgx/v5`). Install Git for repository sync and local revision reviews.

## Run a downloaded binary

Choose a successful run on the intended revision under [GitHub Actions](https://github.com/ashita-ai/tessera/actions/workflows/ci.yml). Download and extract the **tessera-downloads** artifact. The archive contains six executables and `SHA256SUMS`. You only need the executable for your operating system and CPU.

| Operating system | Intel or AMD 64-bit | Arm64 |
|---|---|---|
| Linux | `tessera-linux-amd64` | `tessera-linux-arm64` |
| macOS | `tessera-darwin-amd64` | `tessera-darwin-arm64` (Apple silicon) |
| Windows | `tessera-windows-amd64.exe` | `tessera-windows-arm64.exe` |

On Linux and macOS, open a terminal in the extracted directory. With all six files present, run `sha256sum -c SHA256SUMS` on Linux or `shasum -a 256 -c SHA256SUMS` on macOS. After all checks pass, select the matching file from the table. For example, on Apple silicon run

```sh
chmod +x tessera-darwin-arm64
./tessera-darwin-arm64 explore /path/to/project
```

On Windows, open PowerShell in the extracted directory. For an Intel or AMD processor, run

```powershell
$file = 'tessera-windows-amd64.exe'
$hash = (Get-FileHash $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content SHA256SUMS) -cnotcontains "$hash  $file") { throw "Checksum mismatch" }
& ".\$file" explore C:\path\to\project
```

Open the loopback URL printed by the command. For regular use, rename the selected file to `tessera` or `tessera.exe` and place it in a directory on your PATH. Try `tessera demo` for a seeded change review.

## Upgrade a persistent server

`explore` and `demo` use temporary databases. For a shared SQLite or PostgreSQL database, plan the upgrade before starting the new server.

1. Stop all writers using the old binary. Back up the database and verify you can restore it.
2. Start one new server against the existing database. Startup migrates dependency records so the same caller can declare different fields for the same operation on two interfaces. Older binaries use a different key. Keep them stopped.
3. Check `/healthz`, then inspect a service with shared operations. Compare [the declarations and their interface IDs](../api/reference.md#topology-blast-radius-drift-dependencies) with the callers' actual field usage. An earlier write may already have replaced a declaration. Restore any missing declarations before relying on impact checks.
4. Start the remaining servers on the same version. Refresh pending reviews if the new checks identify additional breaking changes.

If you need to roll back, stop the new servers and restore the backup before starting the previous binary. Account for any writes made since the backup.

## Build from source

### Prerequisites

- **Go 1.26.12+** (matching `go.mod`)
- **Node.js 22.6+ & npm** (only required when building the embedded web UI)

```bash
git clone https://github.com/ashita-ai/tessera.git
cd tessera

# Use the checked-in React bundle and compile the binary to ./bin/tessera
make build

# Optional: install into your PATH
cp bin/tessera /usr/local/bin/tessera
tessera --help
```

After editing the frontend, rebuild the embedded assets and the Go binary together.

```bash
make all
```

To build a fully static Linux binary (`CGO_ENABLED=0`):

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o bin/tessera-linux-amd64 ./cmd/tessera
```

## Docker with SQLite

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

## Docker Compose with PostgreSQL 16

For production-like setups backed by PostgreSQL:

```bash
docker compose up --build
```

This starts:

- `db` — PostgreSQL 16 (`postgres://tessera:tessera@db:5432/tessera?sslmode=disable`) with a persistent volume.
- `tessera` — Tessera v2 listening on `:9440` (HTTP API, Web UI, OTLP/HTTP, MCP, `/docs`) and `:4317` (OTLP/gRPC).

See the [Docker & PostgreSQL Guide](../guides/docker.md) for production hardening, TLS termination, and Kubernetes deployment manifests.

## Verify a running server

Use the address printed by `explore` or `demo`. For the default HTTP port, check the server with curl.

```bash
curl -s http://127.0.0.1:9440/healthz
```

A development build on SQLite returns a response like this.

```json
{
  "dialect": "sqlite",
  "status": "ok",
  "version": "2.0.0-dev"
}
```
