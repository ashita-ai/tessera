#!/usr/bin/env bash
# Compare the actual JSON written by each revision against both HTTP readers.
set -euo pipefail
case "$*" in
  "") ;;
  --keep) exec 3>&1 1>&2 ;; # Reserve stdout for the directory path.
  --help|-h)
    echo 'bash scripts/shipping-demo.sh [--keep]'
    echo 'Run make build first. Requires Go, Git and jq. See docs/getting-started/express.md.'
    echo 'Use --keep to print the temporary project directory and preserve the reports.'
    exit 0 ;;
  *) echo "Usage: bash scripts/shipping-demo.sh [--keep]" >&2; exit 2 ;;
esac

root=$(cd "$(dirname "$0")/.." && pwd)
tessera="$root/bin/tessera"
if [[ ! -x "$tessera" ]]; then echo 'Run make build first.' >&2; exit 1; fi
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GOWORK=off GOPROXY=off
command -v jq >/dev/null || { echo 'Install jq to check the MCP reply.' >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/tessera-shipping.XXXXXXXX")
work=$(cd "$work" && pwd)
trap 'rm -rf "$work"' EXIT
fixtures="$root/testdata/shipping"
mkdir -p "$work/service" "$work/compare/original" "$work/compare/candidate"
cd "$work/service"
git init -q -b main
printf 'module example.org/shipping\n\ngo 1.22.0\n' >go.mod
cp "$fixtures/handlers.go" "$fixtures/original/order.go" .
git add go.mod handlers.go order.go
git -c user.name=Exercise -c user.email=exercise@example.org commit -qm "Standard delivery"
cp "$fixtures/candidate/order.go" order.go
base=$(git rev-parse HEAD)

offline() {
  env -i HOME="$work" PATH="$PATH" "$tessera" "$@"
}
offline review --routes -f brief >"$work/review.json"
rc=0
offline review --routes --fail-on-wire -f brief >"$work/strict.json" 2>"$work/strict-error.json" || rc=$?
if [[ "$rc" != 1 ]]; then cat "$work/strict-error.json" >&2; echo "Expected exit 1, got $rc" >&2; exit 1; fi
offline mcp --local "$work/service" <<EOF >"$work/response.jsonl"
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tessera_preflight","arguments":{"expected_base":"$base","locations":[{"file":"order.go","line":6},{"file":"handlers.go","line":19},{"file":"handlers.go","line":29},{"file":"handlers.go","line":44}]}}}
EOF
jq -e --arg base "$base" --slurpfile normal "$work/review.json" --slurpfile strict "$work/strict.json" '
  .result.structuredContent as $p |
  $p.matched_review.findings[0] as $f |
  $p.base_commit == $base and $p.mode == "batch" and $p.status == "needs_review" and
  $p.gate == "pass" and $normal[0].gate == "pass" and $strict[0].gate == "fail" and
  all($normal[0], $strict[0]; .base_commit == $base and [.findings[].id] == [$f.id]) and
  $f.rule == "JSON_STRICT_ADDITION" and $f.field_test.direction == "new_to_old" and
  [$f.evidence[].operation] == ["POST /labels"] and
  $f.evidence[0].strict_at == "handlers.go:19" and $f.evidence[0].decode == "handlers.go:20" and
  [$p.locations[].matched_total] == [1, 1, 0, 0] and
  ([$p.locations[0].impact.results[].operation] | sort) == ["POST /labels", "POST /quotes"] and
  $p.locations[2].impact.results[0].operation == "POST /quotes" and
  $p.locations[3].impact.results[0].operation == "GET /zones"
' "$work/response.jsonl" >/dev/null || { echo 'Unexpected comparison or source evidence' >&2; exit 1; }
echo "JSON_STRICT_ADDITION on POST /labels. Default review passed, --fail-on-wire stopped."
echo

# Both server packages are built from the same files Tessera compared.
for file in order.go handlers.go; do
  git show "$base:$file" >"$work/compare/original/$file"
  cp "$file" "$work/compare/candidate/"
done
cd "$work/compare"
printf 'module example.org/compare\n\ngo 1.22.0\n' >go.mod
cp "$fixtures/compare/main.go" .
go run .

if [[ "$*" == --keep ]]; then
  echo "$work" >&3
  trap - EXIT
fi
