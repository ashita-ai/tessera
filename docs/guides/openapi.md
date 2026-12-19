# OpenAPI Contracts Guide

Tessera v2 parses OpenAPI 3.0 and 3.1 specifications (YAML or JSON) natively with internal `$ref` expansion, OpenAPI 3.0 `nullable: true` and OpenAPI 3.1 `type: ["string", "null"]` support, security requirement tracking, and directional request/response variance diffing.

Tessera also compares a subset of [OpenAPI 3.2](https://spec.openapis.org/oas/v3.2.0.html#path-item-object). It recognizes the fixed `query` operation as `QUERY` and resolves local media type references. A path with `additionalOperations`, an `in: querystring` parameter or a media type with `itemSchema`, `prefixEncoding` or `itemEncoding` blocks comparison. This is a compatibility check with limited coverage. Use a dedicated validator for full conformance.

Keep one OpenAPI document per file. Use a version string such as `3.1.0`. An unknown dialect blocks comparison. Tessera rejects duplicate keys, unexpected trailing content and multiple YAML documents. Stage new files before running `tessera review` so it can report incomplete contracts with a recognizable top-level version marker.

When a local schema is missing, run `tessera review -f brief`. Look for `unresolved_reference` on the invalid contract. Check the indicated revision and line numbers before editing. A broken baseline may need a different `--base`. [Inspect provisional changes elsewhere in the same file](../reference/analysis-limits.md#openapi-edge-cases-partial-reviews).

When the resolver encounters a component in a sibling YAML or JSON file, `unresolved_reference.kind` can be `sibling_component`. The lines locate the same literal pointer in the failed revision. The comparison engine does not load sibling files or fetch URLs. For source evidence, [trace a shared component](../reference/analysis-limits.md#openapi-edge-cases-partial-reviews) in the files already collected by the scanner. A changed standalone `components` fragment can produce `SHARED_COMPONENT_CHANGED` for unchanged referring contracts in its directory. The check is advisory by default and blocks strict freeze. Bundle each revision separately using the matching dependencies and repeat the full review. A sibling file may exist and still need bundling.

In OpenAPI 3.1, a `true` schema accepts any value. Tessera treats it like an empty schema, including in properties, array items and local references. A `false` schema accepts no values. Tessera reports an unsupported schema error at that location so a review cannot silently pass. The separate `additionalProperties: false` rule is supported and closes the object to extra keys.

## 1. Define Your Service Manifest

Create a `tessera.yaml` alongside your OpenAPI spec:

```yaml
service: orders-api
team: commerce
tier: critical
otel_service_name: orders-api

interfaces:
  - name: orders-http
    protocol: openapi
    spec: api/openapi.yaml
    compatibility_mode: backward
    guarantees:
      latency_p99_ms: 120
      availability_pct: 99.95
      auth_scheme: bearer
      idempotent: true
      max_error_rate_pct: 0.5
```

## 2. Diff Two OpenAPI Specs Locally

Run `tessera diff` offline (exits `1` on breaking changes):

```bash
tessera diff api/v1/openapi.yaml api/v2/openapi.yaml --mode backward --format table
```

Or emit machine-readable JSON:

```bash
tessera diff api/v1/openapi.yaml api/v2/openapi.yaml --format json
```

## 3. What Tessera Checks on OpenAPI Specs

### Request Surface (Contravariant)

Tessera checks both `schema` and single-media-type `content` parameters. For example, increasing the minimum score inside a JSON query parameter named `filter` can affect several operations that share a component. Each operation is checked against its own effective parameter, including any override of the path-level definition. Changes limited to serialization style or the parameter media type still need manual review.

Breaking changes on requests:

- Adding a new `required: true` query, header, or path parameter (`REQUEST_PARAM_ADDED_REQUIRED`)
- Making an optional parameter required (`REQUEST_PARAM_MADE_REQUIRED`)
- Making an optional request body required (`REQUEST_BODY_MADE_REQUIRED`)
- Adding a new required field or making an optional field required in the request body (`REQUEST_FIELD_ADDED_REQUIRED`, `REQUEST_FIELD_MADE_REQUIRED`)
- Removing an existing request field (`REQUEST_FIELD_REMOVED`)
- Narrowing a type (e.g., `number` &rarr; `integer`) (`REQUEST_TYPE_CHANGED`)
- Removing `nullable` on a request field (`REQUEST_NULLABLE_REMOVED`)
- Removing an allowed enum value (`REQUEST_ENUM_VALUE_REMOVED`)
- Tightening a validation bound such as a numeric limit, string length, array size or property count (`REQUEST_CONSTRAINT_TIGHTENED`)
- Changing a `multipleOf` step so existing request values fail validation (`REQUEST_CONSTRAINT_TIGHTENED` or `REQUEST_CONSTRAINT_CHANGED`)
- Requiring a string to match an additional pattern (`REQUEST_PATTERN_ADDED`)
- Requiring distinct entries in an array that allowed duplicates (`REQUEST_UNIQUE_ITEMS_ADDED`)
- Adding authentication to a previously unauthenticated endpoint (`AUTH_REQUIREMENT_ADDED`)

An endpoint accepting a polling interval of zero seconds breaks existing callers if it starts requiring a positive number. OpenAPI 3.1 expresses that limit as `exclusiveMinimum: 0`. Swagger 2.0 and OpenAPI 3.0 use `minimum: 0` with `exclusiveMinimum: true`. For integers, a positive value is equivalent to `minimum: 1`. Tessera compares the effective limits so that equivalent rewrites do not require approval.

Tessera reports an incomplete comparison if a typed field’s bounds leave no value of that type. This applies to adjacent keywords and `allOf`. For example, `minimum: 1.2` and `maximum: 1.8` allow numbers but exclude every integer. A `multipleOf` rule can also leave no permitted value. Length, item and property counts must be nonnegative integers. A nullable field can still admit null, so conflicting length limits alone do not establish an empty schema. These checks cover supported constraints. They do not prove arbitrary schemas satisfiable.

For a payment amount, changing `multipleOf: 0.01` to `multipleOf: 0.05` rejects requests for 1.02. Reversing the change can break response readers that expect five-cent increments. Changing a step from 2 to 3 can break both deployment orders because each rule permits values the other rejects. During migration, values divisible by 6 satisfy both rules.

Tessera requires positive finite steps and compares them as fractions after parsing the document. For integers, `multipleOf: 1.5` and `multipleOf: 3` are equivalent. An `allOf` requires the least common multiple of its steps. Tessera rejects combined steps above 4096 bits to bound computation. For untagged alternatives, Tessera checks the divisor guaranteed by every numeric branch and flags changed alternatives for review.

Patterns apply only to strings, including the string branch of a union such as `[integer, string]`. Replacing one pattern with another produces a warning. Tessera compares the expressions as text and cannot establish whether they accept the same strings. Test representative values against both validators.

Safe changes on requests:

- Adding optional query/header params or optional request body fields
- Widening `integer` &rarr; `number`
- Relaxing `required` &rarr; optional or non-null &rarr; `nullable`
- Adding new request enum values

### Response Surface (Covariant)

Breaking changes on responses:

- Removing an endpoint (`ENDPOINT_REMOVED`)
- Removing a `2xx` or `default` status code (`RESPONSE_STATUS_REMOVED`)
- Removing a response field (`RESPONSE_FIELD_REMOVED`) — filtered by consumer `used_fields` during `check`/`publish`!
- Making a guaranteed (`required`) response field optional (`RESPONSE_FIELD_MADE_OPTIONAL`)
- Making a non-null response field `nullable` (`RESPONSE_MADE_NULLABLE`)
- Widening or changing a response field type (e.g., `integer` &rarr; `number` or `string` &rarr; `integer`) (`RESPONSE_TYPE_CHANGED`)
- Relaxing a response limit so the server can return values outside the previous range (`RESPONSE_CONSTRAINT_RELAXED`)
- Changing `multipleOf` so responses can include values the previous rule excluded (`RESPONSE_CONSTRAINT_RELAXED` or `RESPONSE_CONSTRAINT_CHANGED`)
- Dropping a string pattern or allowing repeated array entries (`RESPONSE_PATTERN_REMOVED`, `RESPONSE_UNIQUE_ITEMS_REMOVED`)

Warnings & safe changes on responses:

- Adding a new response enum value emits `warning` (`RESPONSE_ENUM_VALUE_ADDED`) to alert consumers with exhaustive `switch` statements.
- Adding new response fields or narrowing `number` &rarr; `integer` is safe (`info`).

In `forward` and `full` modes, Tessera also checks new callers reaching older servers. If a request gains an enum value, a new client might send a value the old server rejects. If a response loses a value, the old server might still return it. Both changes require review in these modes. For example, deploy support for a new order state before clients start sending it.

## 4. Check & Publish Against a Running Server

```bash
# Dry-run PR gate with live blast radius
tessera check --server http://localhost:9440 --manifest tessera.yaml --format markdown

# Publish (auto-publishes compatible updates; opens atomic ChangeSet if breaking)
tessera publish --server http://localhost:9440 --manifest tessera.yaml --ref "PR#412" --actor alice
```

## 5. Stateless API Diff (with SLO Guarantees)

You can also invoke the OpenAPI engine over HTTP without registering a service:

```bash
curl -s -X POST http://localhost:9440/api/v1/diff \
  -H "Content-Type: application/json" \
  -d '{
    "protocol": "openapi",
    "compatibility_mode": "backward",
    "old_spec": "openapi: 3.0.3\ninfo: {title: Demo, version: \"1.0\"}\npaths:\n  /items:\n    get:\n      responses:\n        \"200\":\n          description: OK\n          content:\n            application/json:\n              schema:\n                type: object\n                required: [id, price]\n                properties:\n                  id: {type: string}\n                  price: {type: integer}\n",
    "new_spec": "openapi: 3.0.3\ninfo: {title: Demo, version: \"2.0\"}\npaths:\n  /items:\n    get:\n      responses:\n        \"200\":\n          description: OK\n          content:\n            application/json:\n              schema:\n                type: object\n                required: [id]\n                properties:\n                  id: {type: string}\n",
    "old_guarantees": {"latency_p99_ms": 100},
    "new_guarantees": {"latency_p99_ms": 250}
  }' | jq
```
