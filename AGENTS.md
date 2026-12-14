# Working on Tessera

Tessera maps service calls and coordinates contract changes. It ships as one Go binary with an embedded React UI. Keep the implementation simple and preserve each protocol’s semantics.

`CLAUDE.md` and `CURSOR.md` link to this file. Edit `AGENTS.md` once. Keep session notes and local agent state out of Git.

## Start with the product

Use the Go toolchain declared in `go.mod`. Run these from the Tessera checkout.

```sh
make build
./bin/tessera demo --addr 127.0.0.1:0
```

Open the printed address and inspect the pending ChangeSet. The demo uses in-memory SQLite. Stop it with Ctrl+C. To inspect a project without starting a persistent server, run `./bin/tessera explore /path/to/project`. Follow a call to its source location, then compare the result with the code.

Use `./bin/tessera scan /path/to/project --format json` for a terminal report. Run `./bin/tessera review --base origin/main --routes` to compare tracked files against a local commit. Stage new files for the review to see them. The optional `--routes` flag adds caller evidence and advisory checks for removed HTTP handlers. Contract breaks and review errors affect the exit status.

To replay a single commit, run `./bin/tessera explore . --head HEAD` and choose **Review changes**. Compare the same range with `./bin/tessera review --head HEAD --routes`. Keep the checkout untouched and advisory findings separate from contract verdicts.

For an offline workspace, run `./bin/tessera explore testdata/storefront testdata/specs/catalog.yaml`. Follow `GET /books` to the catalog contract. For discovery changes, keep the rules independent of project names and releases. Use pinned revisions only in fixtures and checks. Verify that a generated SDK matching a server adds no operation-specific calls on its own.

## Find the right code

| Change | Start here |
|---|---|
| Commands, local review and demo | `cmd/tessera/main.go` delegates to `internal/cli/` |
| Go message comparisons and reference evidence | `internal/wire/`, `internal/wireuse/`, `internal/gosource/` |
| Repository, Compose or Kubernetes discovery | `internal/discovery/` |
| OTLP, graph, blast radius and drift | `internal/topology/` |
| OpenAPI, Protobuf, GraphQL or SLO compatibility | `internal/engine/` |
| Consumer impact, approvals, refresh and rebase | `internal/coordinator/` |
| Domain types, persistence and migrations | `internal/domain/`, `internal/store/`, `internal/store/sqlstore/` |
| HTTP, MCP and signed notifications | `internal/api/`, `internal/mcp/`, `internal/notify/` |
| React, TypeScript and embedded assets | `frontend/src/`, `frontend/tests/`, `internal/ui/` |

## Preserve behavior

- Write complete production code. Leave no TODOs or placeholders. Add unit and integration tests for new behavior. Reproduce bugs with small synthetic fixtures.
- Distinguish static evidence, declarations and observed calls. A wildcard from a scan means the operation is unknown. A declared wildcard covers every operation in scope. Preserve interface IDs when operations share a name.
- Check compatibility in the caller’s direction. Include an unaffected caller in impact tests. For competing edits, verify stale responses cannot approve a different revision or overwrite newer work.
- Keep contract and ChangeSet transitions atomic with their append-only audit events. Test rollback on failure. Preserve existing IDs, history and data on upgrade.
- Support SQLite and PostgreSQL. Use `s.rebind(...)` for positional SQL parameters. Use a disposable database for integration tests. Keep tests independent of the operator’s cluster and personal configuration.

## Verify the change

```sh
go test -race -count=1 ./...
go vet ./...
make build
```

SQLite runs by default. Set `TESSERA_TEST_POSTGRES` to a disposable PostgreSQL connection URL to exercise both stores. Report which stores ran.

For UI work use Node 22 and npm. Rebuild before testing the binary. Commit the regenerated `internal/ui/dist/` with the source. Edit the source files directly and let Vite write the bundle.

```sh
(cd frontend && npm ci && npm run lint && npm run typecheck && npm test && npm run build)
make build
```

Check changed flows in the built app at desktop and phone widths. For discovery changes, `make test-projects` checks pinned public repositories using Git, jq and Helm. Set `TESSERA_SAMPLES_DIR` for existing pinned checkouts. See [contributing](docs/contributing.md) for benchmarks, fuzz tests and documentation checks.

## Submit safely

- Work on a feature branch and open a PR against `main`. Never commit or push directly to `main`. Never force-push shared branches.
- Never skip tests or commit credentials or tokens. Keep private checkout paths, source code and environment details out of public fixtures, logs and PR text.
- Every PR description MUST end with a `## Footnote` section. Write 2–4 sentences of non-obvious trivia, fictional debate, a vegan recipe or a song parody. Do not reference tesserae.
