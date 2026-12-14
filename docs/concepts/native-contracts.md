# Native Contract Engines

A core design principle of Tessera v2 is **zero lossy normalization**. Flattening OpenAPI, `.proto`, and GraphQL specs into a generic JSON Schema destroys the exact semantics that determine whether a deploy breaks production:

- In HTTP/OpenAPI, **requests and responses have opposite variance** (widening an input is safe; widening an output is breaking).
- In Protobuf/gRPC, **field names don't even travel on the binary wire** — wire tag numbers and wire encodings (`int64` vs `sint64`) do.
- In GraphQL, **non-null markers (`!`) invert** between `input` types / arguments and `type` response fields.
- Operational **SLO guarantees** (p99 latency, availability, rate limits, auth scheme, idempotency) break callers just as severely as schema regressions.

Tessera runs four dedicated, native diff engines.

---

## Compatibility Modes

Every `ServiceInterface` starts with `backward` compatibility unless you choose a different mode. A submitted mode governs the check and becomes the default for future revisions when the contract is published. Dry runs and pending reviews leave the current policy intact. Changing only the mode creates a patch revision. Omitting the mode inherits the stored policy.

| Mode | Meaning | Typical Use |
|---|---|---|
| `backward` | Existing clients/consumers continue working against the new server without code changes. | Default for most HTTP, gRPC, and GraphQL services. |
| `forward` | New clients can talk to older servers (e.g., adding new operations or fields is flagged so clients don't assume unrolled server features). | Rolling-upgrade client-first deployments. |
| `full` | Both `backward` and `forward` guarantees must hold simultaneously. | Strict zero-downtime dual-version rollouts. |
| `none` | Informational diffing only; changes are recorded as `info` and never block publishing. | Internal prototypes or rapid iteration sandboxes. |

---

Shared GraphQL and Protobuf type changes include `affected_operations` when the original schema identifies the operations that use the type. Tessera follows nested and recursive types, and falls back to broader review when it cannot safely narrow the impact.

### Replacing a contract after a parser upgrade

An earlier parser may have accepted a document that the current parser cannot read, such as an OpenAPI file with unresolved external references. Bundle the references, then run `tessera check` against the active interface. A malformed candidate still fails validation.

If the replacement is valid but the stored version cannot be parsed, the check reports `BASELINE_UNREADABLE`. Tessera treats the replacement as an interface-wide breaking change and recommends a major version. Publishing opens a review even with checks disabled or no observed traffic. Each known caller should test the full replacement before approving. When no caller is known, identify and register the consumers and refresh the review. An administrator can use the existing force action with a recorded reason after independent verification.

The original contract remains in version history. The publication audit event records its ID under `replaced_baselines`.

## 1. OpenAPI 3.0 / 3.1 Engine (Contravariant Requests vs. Covariant Responses)

The engine compares each declared request and response media type, including wildcard coverage. It respects `readOnly` and `writeOnly` properties and compares security alternatives and required scopes.

Tessera follows local security scheme references in OpenAPI and Swagger 2.0. Moving an API key from a header to a query parameter, renaming the key or changing HTTP authentication from Basic to Bearer can break existing clients even when the scheme name stays the same. `AUTH_REQUIREMENTS_CHANGED` identifies the affected operations and shows the old and new requirements. Header names and HTTP authentication schemes are case-insensitive. Query and cookie names are case-sensitive.

If either version omits a scheme definition, the comparison for that scheme uses only its name and required scopes. Review OAuth flows, issuer URLs and token formats manually.

Tessera parses OpenAPI YAML/JSON natively, expands internal `$ref` pointers (up to 128 levels and 100,000 nodes, with recursive references bounded and unresolved or external references reported as errors), handles both OpenAPI 3.0 `nullable: true` and OpenAPI 3.1 `type: ["string", "null"]`, and applies **directional type variance**:

| Change | Request (Contravariant) | Response (Covariant) | Why |
|---|---|---|---|
| **Add required field / param** | **BREAKING** (`REQUEST_FIELD_ADDED_REQUIRED`) | Safe (`info`) | Existing callers don't send the new required field; existing readers benefit from guaranteed response data. |
| **Add optional field / param** | Safe (`info`) | Safe (`info`) | Existing callers omit it; existing readers ignore unknown response properties. |
| **Make optional field required** | **BREAKING** (`REQUEST_FIELD_MADE_REQUIRED`) | Safe (`info`) | Existing callers may omit it on requests; on responses, stronger guarantees never break readers. |
| **Make required field optional** | Safe (`info`) | **BREAKING** (`RESPONSE_FIELD_MADE_OPTIONAL`) | Server accepting less is safe; server dropping a guaranteed output field breaks readers expecting it. |
| **Remove field** | **BREAKING** (`REQUEST_FIELD_REMOVED`) | **BREAKING** (`RESPONSE_FIELD_REMOVED`) | Callers still send/expect the field (filtered by consumer `used_fields` on responses). |
| **`integer` &rarr; `number`** | **Safe** (`info`) — wider input accepted | **BREAKING** — callers may parse as integer | Contravariance accepts a supertype; covariance requires a subtype. |
| **`number` &rarr; `integer`** | **BREAKING** — floats now rejected | **Safe** (`info`) — narrower output returned | Every integer is a valid number for readers. |
| **`nullable` &rarr; non-null** | **BREAKING** (`REQUEST_NULLABLE_REMOVED`) | Safe (`info`) | Callers may still send `null` on requests. |
| **non-null &rarr; `nullable`** | Safe (`info`) | **BREAKING** (`RESPONSE_MADE_NULLABLE`) | Callers may dereference response field without null checks. |
| **Remove enum value** | **BREAKING** (`REQUEST_ENUM_VALUE_REMOVED`) | Safe (`info`) | Callers may still send the removed request enum value. |
| **Add enum value** | Safe (`info`) | **Warning** (`RESPONSE_ENUM_VALUE_ADDED`) | Exhaustive `switch` statements in typed consumers can fail on new response enum variants. |
| **Tighten `minLength`/`maximum`/etc.** | **BREAKING** (`REQUEST_CONSTRAINT_TIGHTENED`) | Safe | Callers sending values in the newly disallowed range fail validation. |
| **Add `security` requirement** | **BREAKING** (`AUTH_REQUIREMENT_ADDED`) | — | Unauthenticated callers immediately receive `401`/`403`. |
| **Remove `2xx` / `default` status** | — | **BREAKING** (`RESPONSE_STATUS_REMOVED`) | Callers handling `200`/`201` break if the status code disappears. |

An explicit response code can replace an existing range or default. For example, when a new `200` schema overrides `2XX`, Tessera compares it with the previous `2XX` schema. This follows [OpenAPI response precedence](https://spec.openapis.org/oas/v3.1.0.html#responses-object).

### Dictionaries and closed objects

Tessera compares [`additionalProperties`](https://json-schema.org/understanding-json-schema/reference/object#additionalproperties) for JSON objects. For example, changing the value type of `scores` from string to integer affects `scores.*`. A caller reading `scores.eu` will see the change. A caller reading only `profile.id` will not. If both versions declare `scores.currency` in `properties`, that key gets its own comparison. A caller reading only that key can skip the dictionary value change. Use `*` at the dictionary key position to describe a field read across entries, such as `prices.*.currency`.

Setting `additionalProperties: false` on a previously open request can reject payloads that used to work. On a response, adding a field to a previously closed object can break clients whose decoders reject unknown keys.

### Swagger 2.0 payloads

Tessera also reads the [Swagger 2.0 wire format](https://spec.openapis.org/oas/v2.0.html). A body parameter describes the payload itself, so its display name does not become a field. Form fields keep their `formData.` prefix. The engine follows local references in parameters, responses and definitions, and compares inline parameter constraints and response schemas. Operation-level `consumes` and `produces` lists override the document defaults. With no media type declared, the schema applies to any representation.

For example, removing a field from a shared response can affect a second operation that nests the same response in an array. Use `tessera diff old.json new.json --format json` to see each operation and field path. Compatibility checks cover the payload and parameter rules described here. They do not validate every Swagger extension or encoding option.

### Composed schemas

For `allOf`, Tessera combines the constraints from every branch. For `anyOf` and `oneOf`, it distinguishes what every alternative guarantees from what only some alternatives allow. A field required in one branch alone does not become mandatory for every caller. When literal tags distinguish object variants, Tessera can compare corresponding branches.

Review `REQUEST_COMPOSITION_CHANGED` and `RESPONSE_COMPOSITION_CHANGED` warnings when overlap or correlations between fields remain ambiguous. Test an example from each changed branch, including a value that could match more than one branch. A `oneOf` value must match exactly one branch. Tessera does not attempt general JSON Schema satisfiability. Cyclic expansions at the same instance and schemas exceeding the parser limits return an error.

### Shared enum warnings

When several responses add the same enum value at the same field path, Tessera reports one warning. For example, adding `busy` to `error.code` in 50 responses produces one finding. Run `tessera diff before.yaml after.yaml --format json` to inspect every operation and response path in `changes[].locations`. A finding spanning multiple operations also includes `affected_operations`. The warning total counts findings. Each breaking change keeps its individual scope for consumer review.

### Concrete Example: Contravariance vs. Covariance

Suppose `POST /orders` changes `quantity` from `integer` to `number` (request) and `total` from `number` to `integer` (response):

```yaml
# Both changes are SAFE under backward compatibility:
# - Request widened: integer -> number (existing callers sending integers still pass)
# - Response narrowed: number -> integer (existing readers expecting float/number still parse integers)
```

Reverse either one — narrowing a request `number` &rarr; `integer` or widening a response `integer` &rarr; `number` — and Tessera immediately flags a **BREAKING** change.

---

## 2. gRPC / Protobuf Engine (`bufbuild/protocompile`)

Tessera compiles `.proto` files in pure Go using `bufbuild/protocompile` (with standard well-known types resolved automatically and **no `protoc` binary required**). Because it operates on real `protoreflect.FileDescriptor` trees, it catches binary wire incompatibilities that regex or JSON converters miss completely:

| Protobuf Change | Wire-Compatible? | Tessera Diff Code | Notes |
|---|---|---|---|
| `int32` &rarr; `int64` | Same encoding | `GRPC_FIELD_INTEGER_WIDENED` | Old readers can truncate signed values. Check responses in backward mode and requests in forward mode. |
| `uint32` &rarr; `uint64` | Same encoding | `GRPC_FIELD_INTEGER_WIDENED` | Old readers can truncate unsigned values. Full compatibility protects both directions. |
| `int64` &rarr; `sint64` | **NO — BREAKING** | `GRPC_FIELD_WIRE_TYPE_CHANGED` | `sint64` uses **ZigZag encoding**; negative values decode to garbage! |
| `int32` &rarr; `sint32` | **NO — BREAKING** | `GRPC_FIELD_WIRE_TYPE_CHANGED` | Standard varint vs. ZigZag encoding mismatch. |
| `int64` &rarr; `fixed64` | **NO — BREAKING** | `GRPC_FIELD_WIRE_TYPE_CHANGED` | Wire type 0 (varint) vs. wire type 1 (64-bit fixed). |
| `int32` &rarr; `uint32` | **NO — BREAKING** | `GRPC_FIELD_WIRE_TYPE_CHANGED` | Signed/unsigned semantic mismatch for negative values. |
| `string` &rarr; `bytes` | **NO — BREAKING** | `GRPC_FIELD_WIRE_TYPE_CHANGED` | UTF-8 validation and generated client type break. |
| Change field tag (`= 2` &rarr; `= 3`) | **NO — BREAKING** | `GRPC_FIELD_NUMBER_CHANGED` | Silent binary wire corruption across services. |
| Reuse removed tag for new field | **NO — BREAKING** | `GRPC_FIELD_NUMBER_REUSED` | Old payloads decode into the wrong field. |
| `singular` &harr; `repeated` / `map` | **NO — BREAKING** | `GRPC_FIELD_CARDINALITY_CHANGED` | Incompatible framing and generated stubs. |
| Move field into/out of `oneof` | **NO — BREAKING** | `GRPC_FIELD_ONEOF_CHANGED` | Breaks wire presence and generated union types. |
| Unary &harr; `stream` RPC | **NO — BREAKING** | `GRPC_STREAMING_CHANGED` | Breaks HTTP/2 gRPC framing (`UNARY`, `CLIENT_STREAM`, `SERVER_STREAM`, `BIDI_STREAM`). |
| Change `package` name | **NO — BREAKING** | `GRPC_PACKAGE_CHANGED` | Changes every HTTP/2 route path (`/pkg.Service/Method`). |
| Remove enum value or change number | **NO — BREAKING** | `GRPC_ENUM_VALUE_REMOVED` / `GRPC_ENUM_NUMBER_CHANGED` | Breaks wire enum decoding and generated constants. |
| Add new field / RPC / enum value | **Yes** (`info`) | `GRPC_FIELD_ADDED` / `GRPC_METHOD_ADDED` | Unknown tags are safely skipped by existing clients. |

---

## 3. GraphQL SDL Engine (`vektah/gqlparser/v2`)

Tessera parses full GraphQL SDL into a validated AST via `vektah/gqlparser/v2` and enforces directional nullability rules on objects, interfaces, input objects, arguments, and enums:

Changing the type attached to a query, mutation or subscription root can invalidate type-conditioned fragments even when the old type remains in the schema. Removing an object’s interface implementation can also invalidate fragments. Tessera identifies the operations that can reach those types. Reviewers should test their saved queries because operation-level evidence cannot prove which fragments a client uses.

| GraphQL SDL Change | Direction | Result | Diff Code |
|---|---|---|---|
| Output field `String` &rarr; `String!` | Covariant (output) | **Safe** | *(compatible)* |
| Output field `String!` &rarr; `String` | Covariant (output) | **BREAKING** | `GQL_FIELD_TYPE_CHANGED` |
| Input / argument `String!` &rarr; `String` | Contravariant (input) | **Safe** | *(compatible)* |
| Input / argument `String` &rarr; `String!` | Contravariant (input) | **BREAKING** | `GQL_ARG_TYPE_CHANGED` / `GQL_INPUT_FIELD_TYPE_CHANGED` |
| Add required arg without default (`limit: Int!`) | Contravariant (input) | **BREAKING** | `GQL_ARG_ADDED_REQUIRED` |
| Add required arg **with** default (`limit: Int! = 20`) | Contravariant (input) | **Safe** | *(compatible)* |
| Add optional arg (`cursor: String`) | Contravariant (input) | **Safe** | *(compatible)* |
| Remove type, field, argument, input field, or enum value | — | **BREAKING** | `GQL_TYPE_REMOVED`, `GQL_FIELD_REMOVED`, `GQL_ARG_REMOVED`, `GQL_INPUT_FIELD_REMOVED`, `GQL_ENUM_VALUE_REMOVED` |
| Change type kind (e.g., `OBJECT` &rarr; `INTERFACE`) | — | **BREAKING** | `GQL_TYPE_KIND_CHANGED` |
| Add new type or output field | — | **Safe** (`info`) | `GQL_TYPE_ADDED`, `GQL_FIELD_ADDED` |

List element nullability is checked recursively (e.g., `[Order!]!` &rarr; `[Order]!` is caught as breaking on outputs, while `[ID]` &rarr; `[ID!]` is caught as breaking on inputs).

---

## 4. Operational / SLO Guarantee Engine

Schemas alone don't capture behavioral contracts. If `orders-api` relaxes its p99 latency budget from `120ms` to `500ms`, `checkout-svc` (which has a `200ms` timeout) will start failing in production even though zero fields changed.

Tessera versions and diffs `ServiceGuarantees` alongside every contract:

| Field | Safe Change (`info`) | Breaking Change (`breaking`) | Diff Code |
|---|---|---|---|
| `latency_p99_ms` | Lowered (faster, e.g. `120` &rarr; `80`) | Increased (`120` &rarr; `250`) or removed | `SLO_THRESHOLD_RELAXED` / `SLO_THRESHOLD_REMOVED` |
| `latency_p95_ms` | Lowered | Increased or removed | `SLO_THRESHOLD_RELAXED` / `SLO_THRESHOLD_REMOVED` |
| `max_error_rate_pct` | Lowered (`0.5%` &rarr; `0.1%`) | Increased (`0.5%` &rarr; `2.0%`) or removed | `SLO_THRESHOLD_RELAXED` / `SLO_THRESHOLD_REMOVED` |
| `availability_pct` | Raised (`99.9%` &rarr; `99.99%`) | Lowered (`99.95%` &rarr; `99.5%`) or removed | `SLO_AVAILABILITY_RELAXED` / `SLO_AVAILABILITY_REMOVED` |
| `rate_limit_rps` | Increased (`1000` &rarr; `2000`) | Lowered (`2000` &rarr; `500`); newly added is `warning` | `SLO_RATE_LIMIT_TIGHTENED` / `SLO_RATE_LIMIT_ADDED` |
| `auth_scheme` | Unchanged (`warning` if dropped to `none`) | Changed (`bearer` &rarr; `mtls`) | `SLO_AUTH_SCHEME_CHANGED` |
| `idempotent` | `false` &rarr; `true` | `true` &rarr; `false` or removed | `SLO_IDEMPOTENCY_REMOVED` |
| `deprecation_days` | Lengthened (`30` &rarr; `90`) | Shortened (`90` &rarr; `14`) | `SLO_DEPRECATION_WINDOW_SHORTENED` |
| Entire `guarantees` block | Added (`SLO_ADDED`) | Removed (`SLO_REMOVED`) | `SLO_REMOVED` |

And because Tessera receives live OTLP spans, it continuously compares observed p99 latency and error rates against `latency_p99_ms` and `max_error_rate_pct` — surfacing live `slo_breach` findings in `GET /api/v1/topology/drift`.
