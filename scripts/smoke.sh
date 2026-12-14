#!/usr/bin/env bash
# Verify the actual entrypoint, on-disk SQLite, embedded web app and example review.
set -euo pipefail
image=${1:?usage: smoke.sh IMAGE VERSION}
version=${2:?expected version}
test "$(docker run --rm "$image" --version)" = "tessera version $version"
id=$(docker run -d -p 127.0.0.1::9440 "$image" serve --seed-demo)
cleanup() {
    if [[ $? != 0 ]]; then docker logs "$id" >&2; fi
    docker rm -f "$id" > /dev/null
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
