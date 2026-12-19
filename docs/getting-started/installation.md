# Installation

Tessera is one executable with the browser UI and agent tools built in. You can [build from source](#build-from-source) or download a build for your platform. Git is required for history and comparisons. Local maps need no database setup.

## Build from source

With Git, Make, Go 1.26.12 or later, and Node.js 22+ on macOS or Linux, run the following commands. `make install` builds the frontend UI when needed and embeds it into the binary.

```sh
git clone https://github.com/ashita-ai/tessera.git
cd tessera
make install
export PATH="$HOME/.local/bin:$PATH"
command -v tessera
tessera --version
```

`make install` builds `bin/tessera` and installs a copy at `~/.local/bin/tessera`. If you already have Tessera, check which copy your shell uses with `type -a tessera`. If the directory is missing from your PATH in a new terminal, add the `export` line to your shell profile, such as `~/.zshrc` for zsh. Rerun `make install` after updating your checkout.

For a different location, use `make install PREFIX="$HOME/tools"` to install into `$HOME/tools/bin`. To build without installing, run `make all` (or `make build` after `make ui` has already run) and use `./bin/tessera`. With Go alone, `CGO_ENABLED=0 go build -o bin/tessera ./cmd/tessera` compiles the CLI and MCP tools without the browser UI.

After changing the frontend, run `make all`, then `make install` to update the installed copy. See [contributing](../contributing.md) for the full verification steps.

For a coding agent, run `tessera mcp --local . --print-config` from the project it should inspect. [Connect the generated entry](../guides/mcp-agents.md#1-quick-setup-local-mode) to your client.

Next, [trace your own code](quickstart.md) or [review a broken client](first-review.md) in a temporary checkout.

## Run a downloaded binary

Choose a successful **main** run for the intended revision under [GitHub Actions](https://github.com/ashita-ai/tessera/actions/workflows/ci.yml). Download and extract the **tessera-downloads** artifact. GitHub sign-in may be required. Use a recent run if the artifact has expired. The archive contains six executables and `SHA256SUMS`. You only need the executable for your operating system and CPU.

| Operating system | Intel or AMD 64-bit | Arm64 |
|---|---|---|
| Linux | `tessera-linux-amd64` | `tessera-linux-arm64` |
| macOS | `tessera-darwin-amd64` | `tessera-darwin-arm64` (Apple silicon) |
| Windows | `tessera-windows-amd64.exe` | `tessera-windows-arm64.exe` |

On Linux and macOS, open a terminal in the extracted directory. With all six files present, run `sha256sum -c SHA256SUMS` on Linux or `shasum -a 256 -c SHA256SUMS` on macOS. After all checks pass, select the matching file from the table. For example, on Apple silicon run

```sh
mkdir -p "$HOME/.local/bin"
install -m 755 tessera-darwin-arm64 "$HOME/.local/bin/tessera"
export PATH="$HOME/.local/bin:$PATH"
tessera --version
```

On Windows, open PowerShell in the extracted directory. For an Intel or AMD processor, run

```powershell
$file = 'tessera-windows-amd64.exe'
$hash = (Get-FileHash $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content SHA256SUMS) -cnotcontains "$hash  $file") { throw "Checksum mismatch" }
& ".\$file" explore C:\path\to\project
```

For regular use on Windows, rename the selected executable to `tessera.exe` and place it in a directory on your PATH.

Run `tessera explore .` from a project directory or `tessera demo` to review a sample change. Open the printed loopback URL on the computer running Tessera. Stop the temporary server with Ctrl+C.

## Upgrade a persistent server

`explore` and `demo` use temporary databases. For a shared SQLite or PostgreSQL database, plan the upgrade before starting the new server.

1. Stop all writers using the old binary. Back up the database and verify you can restore it.
2. Start one new server against the existing database. Startup migrates dependency records so the same caller can declare different fields for the same operation on two interfaces. Older binaries use a different key. Keep them stopped.
3. Check `/healthz`, then inspect a service with shared operations. Compare [the declarations and their interface IDs](../api/reference.md#topology-blast-radius-drift-dependencies) with the callers' actual field usage. An earlier write may already have replaced a declaration. Restore any missing declarations before relying on impact checks.
4. Start the remaining servers on the same version. Refresh pending reviews if the new checks identify additional breaking changes.

If you need to roll back, stop the new servers and restore the backup before starting the previous binary. Account for any writes made since the backup.

## Docker with SQLite

The repository includes a multi-stage `Dockerfile` (Node 22 UI build &rarr; Go 1.26 static build &rarr; Alpine 3.23 runtime image running as non-root UID `10001` with `git config --system safe.directory '*'` for read-only bind-mounted Git checkouts):

```bash
docker build -t tessera:local .

docker run --rm \
  -p 127.0.0.1:9440:9440 \
  -p 127.0.0.1:4317:4317 \
  -v tessera_data:/data \
  -v "$PWD:/workspace:ro" \
  -e TESSERA_SCAN=/workspace \
  tessera:local
```

By default, the container runs `tessera serve` in `/data` with SQLite (`DATABASE_URL` overrides the store). Set at most one startup import option:

- `TESSERA_SCAN=/workspace` (or `--scan`) — scan and import a single repository or directory on startup.
- `TESSERA_WORKSPACE=/workspace/tessera-workspace.yaml` (or `--workspace`) — scan and import a multi-repo workspace manifest on startup.
- `TESSERA_SEED_DEMO=true` (or `--seed-demo`) — seed the sample topology and pending ChangeSets into an empty database.

For containerized AI agent integration over stdio, see [MCP in Docker](../guides/mcp-agents.md#1-quick-setup-local-mode).

## Docker Compose with PostgreSQL 16

For local development backed by PostgreSQL:

```bash
docker compose up --build
```

This starts:

- `db` — PostgreSQL 16 (`postgres://tessera:tessera@db:5432/tessera?sslmode=disable`) bound to `127.0.0.1:5432` with a persistent volume.
- `tessera` — Tessera v2 bound to `127.0.0.1:9440` (HTTP API, Web UI, OTLP/HTTP, MCP, `/docs`) and `127.0.0.1:4317` (OTLP/gRPC).

Ports bind strictly to loopback so local stacks with `AUTH_DISABLED=true` are never exposed on the local network. Uncomment the `/workspace:ro` bind mount and `TESSERA_SCAN`, `TESSERA_WORKSPACE`, or `TESSERA_SEED_DEMO` in `docker-compose.yml` to import on startup.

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
