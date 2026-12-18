# The optional field that costs four days

Shipping offers a new option. Express orders should take one day.
Standard orders take five. An agent adds one field to a Go request.

```go
Express bool `json:"express,omitempty"`
```

Two HTTP handlers read that request. The label printer rejects unknown
fields. The quote calculator accepts them. Both are still running the old
version. Which team will see errors when a client sends `express: true`?
Which team will see incorrect results?

## Run both versions

From a Tessera source checkout with Go, Bash, Git and jq, run the following
commands. The script creates a temporary Git repository, calls Tessera
over stdio MCP and starts two HTTP servers on loopback. It checks each
response and removes its workspace on exit.

```sh
make build
bash scripts/shipping-demo.sh
```

The script sends the same order for two parcels to each reader. The
candidate Go writer omits `express` when false. A separate writer sends
`false` explicitly.

| JSON on the wire | Old label | Old quote | New label and quote |
| --- | --- | --- | --- |
| Original order | 5 days | 5 days | 5 days |
| New order, key omitted | 5 days | 5 days | 5 days |
| `"express": false` | **400** | 5 days | 5 days |
| `"express": true` | **400** | **5 days** | 1 day |

Every successful response has status 200. The last quote from the old
server is four days off. A status check would miss that failure.
`GET /zones` returns the same list on both versions.

## Reproduce the agent's finding

Keep a fresh copy to inspect. The shell variable `lab` holds the path.
The only tracked edit in `service` is the request type and its delivery
calculation. Both HTTP handlers are unchanged.

```sh
lab=$(bash scripts/shipping-demo.sh --keep)
printf '%s\n' "$lab"
git -C "$lab/service" diff
base=$(git -C "$lab/service" rev-parse HEAD)
./bin/tessera preflight --local "$lab/service" --expected-base "$base" \
  -f text order.go:6 handlers.go:19 handlers.go:29 handlers.go:44
```

The equivalent `tessera_preflight` call on a local MCP server rooted at
`$lab/service` takes these arguments. The driver also sets `expected_base`
to the full commit ID above.

```json
{
  "locations": [
    {"file": "order.go", "line": 6},
    {"file": "handlers.go", "line": 19},
    {"file": "handlers.go", "line": 29},
    {"file": "handlers.go", "line": 44}
  ]
}
```

| Location | What to look for |
| --- | --- |
| `order.go:6` | The new field reaches both operations. Follow both. |
| `handlers.go:19` | `DisallowUnknownFields` and the decode at line 20 share a decoder. The finding points to `POST /labels`. |
| `handlers.go:29` | `POST /quotes` has zero matching findings. The reader can discard the new value. |
| `handlers.go:44` | `GET /zones` never decodes an order. Use it as a control. |

Inspect just the finding and the two gate decisions.

```sh
jq '.result.structuredContent.matched_review.findings[0] |
    {rule, field_test, evidence}' "$lab/response.jsonl"
jq '{gate, status, contracts: .coverage.contracts_compared}' \
  "$lab/review.json" "$lab/strict.json"
```

`JSON_STRICT_ADDITION` is an advisory about an older **reader**. Its
one-key `field_test` illustrates a decoder rule. The HTTP exercise sends
the complete order and checks the ID, parcel count, error and delivery
time as applicable. The default review passes with `needs_review`.
`--fail-on-wire` stops the second review with exit code 1. Both reports
contain the same finding. Neither compares a formal API contract here.

## Test the rollout decision

Try this recommendation against the table.

> Ship the new client with express disabled until all servers upgrade.

It works for the writer that omits the field. It fails for the writer
that sends `false`. Verify the serialized bytes from **each** client
before using a feature flag to separate deployment from activation.

A safer sequence for this service is to upgrade both readers, confirm
that old pods have drained, then allow clients to send the new key.
For rollback, stop sending the key and account for retries and queued
messages before restoring old readers. This fixture has no queue and
cannot establish whether real messages are still in flight.

The runnable code lives in `testdata/shipping`. The driver copies the
original and edited sources to `$lab/compare`. Run `(cd "$lab/compare"
&& go run .)` to replay those snapshots. Later edits to `$lab/service`
do not change the saved copies. Remove the printed temporary directory
when you are finished.

Next, [test an unchanged contract](missing-orders.md) where a downstream
owner can block the change and require evidence before release.
