# From a trace to a known caller

A service map can show a request even when the release check still needs
evidence. To investigate, ask three questions.

1. Did the server receive a request for the operation that will change?
2. Can Tessera link that request to a specific client?
3. Is the linked request recent enough for the deployment policy?

A fourth question belongs to the consumer. Does its code depend on the
behavior that will change? A trace alone cannot answer that.
[Try the export that loses three orders](../getting-started/missing-orders.md).

## See the difference in one command

From the source checkout with Go and Node 22, run the following exercise.
It starts a temporary SQLite registry on loopback, creates separate teams
and calls the server MCP tools. It ignores your configured registry.

```sh
make build
node scripts/release-demo.mjs --traces
```

Warehouse proposes removing `GET /books/{id}`. Checkout has declared a
dependency on it. The example records a local HTTP exchange and varies the
exported spans and times to test the decision. Each row adds evidence to
the previous row. Before reading the results, predict what will happen
when a fresh server span arrives on its own.

| Event | Breaking operations with a linked call | Maximum age of 24 hours |
| --- | ---: | --- |
| Checkout declares its dependency | 0/1 | `no_server_span` |
| Both spans arrive for `GET /authors` | 0/1 | `no_server_span` |
| Book request reaches the server | 0/1 | `no_linked_caller` |
| A client span with a different trace ID arrives | 0/1 | `no_linked_caller` |
| A pair arrives with no reported time | 1/1 | `unknown_trace_time` |
| Another pair reports a future time | 1/1 | `unknown_trace_time` |
| A pair from 48 hours ago arrives | 1/1 | `stale_trace` |
| A server span from two hours ago arrives | 1/1 | `stale_trace` |
| Its client span arrives separately | 1/1 | Covered |
| An older pair and a fresh client hint arrive | 1/1 | Covered |

The decision changes when the parent arrives. The registry uses the end
time of the matched server span. Neither an older pair arriving late nor
a new client naming a peer can move that time forward.

**Every row still requires a proposal.** Checkout approves in the
exercise. The registry publishes the contract. A deployment job with a
24-hour window passes. Another job requiring evidence within one hour
stops on the same publication. The exercise deploys nothing.

## Follow one call into an empty registry

This optional exercise makes the difference between a route name and a
contract operation visible. Use a disposable instance. Synthetic data
can affect decisions if you send it to a real registry.

In a first terminal, start an in-memory server with no project scans.
These shell commands assume a Unix-like environment. Leave the terminal
open and verify the printed address before continuing. If the port is
occupied, choose a free port and use it in both terminals.

```sh
env -i PATH="$PATH" AUTH_DISABLED=true ./bin/tessera serve \
  --db sqlite://:memory: --addr 127.0.0.1:19440 --otlp-grpc off
```

In another terminal at the same checkout, send one batch. The Node command
makes a local request to `/books/7`. It sends `traceparent`, reads the
response, checks the decoded title and prints two spans to standard output.
The pipe is the only part that sends this batch to Tessera.

```sh
root=http://127.0.0.1:19440
node scripts/release-demo.mjs --otlp |
  curl -fsS "$root/v1/traces" -H 'Content-Type: application/json' --data-binary @-
```

On the first run, expect two spans, two discovered services, one edge
and one operation. Open the printed address to find **checkout → catalog**.
The topology records `GET /books/{id}`. Inspect the same call over MCP
with `tessera_inspect_service`. This shell function uses `jq` to print
only the fields needed for the comparison.

```sh
inspect_catalog_call() {
  curl -fsS "$root/mcp" -H 'Content-Type: application/json' -d '{
    "jsonrpc": "2.0", "id": 1, "method": "tools/call",
    "params": {
      "name": "tessera_inspect_service",
      "arguments": {"service": "catalog", "operation_filter": "GET /books/{id}"}
    }
  }' | jq -e '.result.structuredContent.dependencies[] |
    {consumer_service_name, operation_key, source, observed_calls, linked_server_spans, last_linked_at}'
}
inspect_catalog_call
```

The first result contains `operation_key: "*"`. The registry has linked
the two spans but has no active Catalog interface to bind them to.
Publish the example baseline **only to this temporary server**, then repeat
the inspection without sending a second trace.

```sh
env -i PATH="$PATH" ./bin/tessera publish --server "$root" \
  --service catalog --interface books --spec testdata/release/books.json
inspect_catalog_call
```

| Field | Before publication | After publication |
| --- | --- | --- |
| `operation_key` | `*` | `GET /books/{id}` |
| `consumer_service_name` | `checkout` | `checkout` |
| `source` | `otlp` | `otlp` |
| `observed_calls` | 1 | 1 |
| `linked_server_spans` | 1 | 1 |
| `last_linked_at` | Server time | Same time |

The changed label comes from matching an existing observation against
the new baseline. Checkout still has no declaration or verified field
usage. Press Ctrl+C in the first terminal to discard this registry.

## Connect a Collector

For a shared deployment, send traces from both sides of the call to the
same Tessera process. Keep the existing exporter in the traces pipeline.
Add a second exporter for Tessera. Validate the configuration with your
Collector build.

!!! warning "Control who can submit observations"
    The OTLP receivers accept traces without a Tessera API key, even when
    the REST API requires authentication. Restrict access to trusted
    collectors. Keep test and production data separate. Restrict the HTTP
    path `/v1/traces` as well as the gRPC listener. `--otlp-grpc off`
    disables only the gRPC listener. Route templates are preferable to
    literal paths containing customer data.

For a local test, stop the previous instance and start a new one on loopback.
The example file uses HTTP port 14318 for ingestion into the Collector
and port 19440 for export to Tessera. The two processes must share the
same network namespace. Run each long-lived command in its own terminal.

```sh
env -i PATH="$PATH" AUTH_DISABLED=true ./bin/tessera serve \
  --db sqlite://:memory: --addr 127.0.0.1:19440 --otlp-grpc off
```

```sh
otelcol-contrib validate --config testdata/release/collector.yaml
otelcol-contrib --config testdata/release/collector.yaml
```

```sh
node scripts/release-demo.mjs --otlp |
  curl -fsS http://127.0.0.1:14318/v1/traces \
    -H 'Content-Type: application/json' --data-binary @-
```

The Collector's response acknowledges receipt. Verify delivery independently
in the map or run `inspect_catalog_call`
in the shell where you defined it. Expect one linked call. Stop both
processes when finished.

The configuration below uses the exporter names tested with Collector
Contrib 0.162.0. For HTTP, the exporter appends `/v1/traces` to its base
URL. In the example file the `debug` exporter stands in for your existing
destination.

```yaml
exporters:
  debug:
    verbosity: basic
  otlp_http/tessera:
    endpoint: http://127.0.0.1:19440

service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [debug, otlp_http/tessera]
```

For a local gRPC exercise, start the temporary server with
`--otlp-grpc 127.0.0.1:14317`. Replace the HTTP exporter with the following
entry and update the pipeline to use `otlp_grpc/tessera`. The plaintext
example assumes loopback.

```yaml
exporters:
  otlp_grpc/tessera:
    endpoint: 127.0.0.1:14317
    tls:
      insecure: true
```

### Direct SDK export

The following examples assume the default server ports 9440 and 4317.
If an instrumented service exports directly, configure its trace exporter
and give each service a distinct `service.name`. Use one transport per
exporter. Environment variables alone do not instrument the application.

=== "OTLP/HTTP"

    ```sh
    export OTEL_SERVICE_NAME=orders-api
    export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
    export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:9440/v1/traces
    ```

=== "OTLP/gRPC"

    ```sh
    export OTEL_SERVICE_NAME=orders-api
    export OTEL_EXPORTER_OTLP_PROTOCOL=grpc
    export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4317
    ```

## Troubleshoot a missing caller

| Observation | Next check |
| --- | --- |
| Nothing reaches the receiver | Check the trace pipeline, signal endpoint, sampling, listener and network namespace. Generate a request that should traverse both services. |
| The server records the operation but no caller | Verify that the trace ID matches across services and the server's `parentSpanId` equals the client span ID. Ensure both spans reach one process. |
| A service link exists but `linked_server_spans` is zero | Look for a client-only hint such as `peer.service` or `server.address`. Inspect the server instrumentation. |
| `operation_key` remains `*` | Verify the active contract, route template, service identity, environment and interface. An operation filter retains unknown links. |
| `ambiguous_route` | Send the route template and inspect the active interfaces. A concrete request may match multiple templates. |
| `unknown_scope` | Inspect the contract finding. A change with no specific operation cannot meet a per-operation requirement. |
| Recent traffic leaves `stale_trace` | Check the linked server's end time, clock synchronization and the shortest configured age limit. Unpaired and future-dated observations cannot refresh it. |
| A linked request still leaves a consumer decision open | Review the consumer's condition and test the behavior it relies on. Traffic cannot give consent. |

Separate exports can arrive in either order. A process retains up to
8,192 unmatched records for two minutes. Restarting it clears pending
matches. Persisted observations remain. One pair can satisfy the linked
minimum while other server requests still have unknown callers.

An agent previewing a removal can call `tessera_check_contract` with the
complete candidate, `expected_contract_id`, `summary_only: true` and
`max_breaking_trace_age: "24h"`. Check `breaking_coverage.operations`
before interpreting `trace_linked_operations`. A compatible edit can pass
this requirement with no observations. Inspect `with_unconfirmed_spans`
to count breaking operations with some unattributed requests.

For a published revision, use `tessera_release` with
`section: "missing_traces"`, the exact contract and predecessor IDs and
the same age limit. Follow the [agent guide](mcp-agents.md) and
[deployment checks](release-gates.md#caller-trace-standing-agreement-checks) to
keep the candidate, deployment baseline and policy aligned.

### Receiver reference

- OTLP/HTTP accepts JSON or binary Protobuf, optionally gzipped, up to
  16 MiB on the wire and after decompression. Use 32 hexadecimal digits
  for a JSON trace ID and 16 for a span ID. JSON replies contain counts.
  A successful binary Protobuf response is empty.
- Service identity comes from the resource attribute `service.name`.
  Previously unknown services can be discovered automatically.
- For HTTP, send `http.request.method` and `http.route`. Legacy
  `http.method` and concrete paths in `url.path` or `http.target` can
  supply missing information. Query strings are excluded from path matching.
- For gRPC, `rpc.service` and `rpc.method` produce an operation such as
  `orders.v1.OrderService/GetOrder`. GraphQL uses `graphql.operation.type`
  and `graphql.operation.name`, for example `Query.order`.
- The receiver counts span errors and HTTP status codes of 500 or higher
  as errors and records latency percentiles. An errored request can still
  establish a dependency. The receiver cannot prove which fields were used.
