#!/usr/bin/env bash
# Verify the actual entrypoint, on-disk SQLite, embedded web app, example review,
# bind-mounted Git review ownership, and Docker MCP stdio.
set -euo pipefail
image=${1:?usage: smoke.sh IMAGE VERSION}
version=${2:?expected version}
test "$(docker run --rm "$image" --version)" = "tessera version $version"
id=$(docker run -d -p 127.0.0.1::9440 "$image" serve --seed-demo)
repo=""
cleanup() {
    rc=$?
    if [[ $rc != 0 && -n "${id:-}" ]]; then docker logs "$id" >&2; fi
    if [[ -n "${id:-}" ]]; then docker rm -f "$id" > /dev/null; fi
    if [[ -n "${repo:-}" ]]; then rm -rf "$repo"; fi
}
trap cleanup EXIT
url="http://$(docker port "$id" 9440/tcp)"
get() { curl -fsS --max-time 10 "$url$1"; }
curl -fsS --retry 8 --retry-delay 1 --retry-all-errors --max-time 5 "$url/healthz" |
    jq -e --arg version "$version" '.status == "ok" and .dialect == "sqlite" and .version == $version'
get /api/v1/services | jq -e 'any(.services[]; .name == "billing-svc")'
get '/api/v1/changesets?status=pending' | jq -e '.changesets | length > 0'
asset=$(get / | grep -Eo '/assets/index-[A-Za-z0-9_-]+\.js')
test -n "$asset"
get "$asset" > /dev/null
docker exec "$id" test -s /data/tessera.db
docker exec "$id" tessera changeset list --server http://127.0.0.1:9440

# Verify read-only bind-mounted Git review and MCP stdio under non-root UID 10001.
repo=$(mktemp -d)
mkdir -p "$repo/services/catalog"
cat <<'EOF' > "$repo/services/catalog/openapi.yaml"
openapi: 3.0.3
info:
  title: Catalog
  version: "1.0.0"
paths:
  /books:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  title:
                    type: string
                  isbn:
                    type: string
EOF
git -C "$repo" init -q
git -C "$repo" config user.email "smoke@example.com"
git -C "$repo" config user.name "Smoke"
git -C "$repo" add .
git -C "$repo" commit -q -m "initial"
cat <<'EOF' > "$repo/services/catalog/openapi.yaml"
openapi: 3.0.3
info:
  title: Catalog
  version: "1.0.0"
paths:
  /books:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  title:
                    type: string
EOF
git -C "$repo" add .
git -C "$repo" commit -q -m "remove isbn"
chmod -R a+rX "$repo"

review_status=0
review_out=$(docker run --rm -v "$repo:/workspace:ro" "$image" review /workspace --head HEAD -f brief) || review_status=$?
test "$review_status" -eq 1
printf '%s\n' "$review_out" | jq -e '.gate == "fail" and .coverage.breaking_changes == 1'

mcp_out=$(printf '%s\n' \
    '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{}}}' |
    docker run --rm -i -v "$repo:/workspace:ro" "$image" mcp --local /workspace --head HEAD)
printf '%s\n' "$mcp_out" | jq -e '.result.isError != true and .result.structuredContent.gate == "fail"'
