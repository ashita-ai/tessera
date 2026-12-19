# Static Analysis Coverage & Limits

Tessera's local scanner and reviewer analyze source code without executing your application, running build tools, or contacting external services. That makes checks fast and safe on untrusted branches—and it also defines clear boundaries on what static analysis can prove.

Always read `coverage` and `unknowns` alongside `gate`. A clean static report means no problems were found in the supported subset; it cannot prove runtime behavior or discover callers in other repositories.

---

## General Scanner Limits

| Limit | Value | Notes |
|---|---|---|
| Multi-input workspace | Up to **64** paths or files | Standalone API files up to **2 MiB** each; distinct directory names / file stems required. |
| Pinned Git snapshot (`--callers` / `--routes`) | Up to **100,000** files, **512 MiB** data | Skips symlinks and submodules; retries excluding common media/font/archive extensions if over 512 MiB. |
| History window (`tessera_history`) | Up to **100** first-parent commits, **30s** total | Route search has an **18s** sub-budget (max 3 candidate pairs per call, 4,096 file versions, 2 MiB/file, 64 MiB total). |
| Preflight batch (`locations`) | Up to **8** distinct locations per call | One shared source scan; working-tree traces read live files while Git review reads tracked files. |
| Operation watches (`tessera-watches.json`) | Up to **100** watches per file | Covers one Git project per comparison. |
| Protobuf bundle | Up to **128** files, **8 MiB** encoded | Offline resolution across repository-relative paths, siblings, and built-in Google/gateway well-known types. |
| OpenAPI `$ref` expansion | Up to **128** levels, **100,000** nodes | Internal pointers only; sibling files and remote URLs are flagged as unresolved until bundled. |

---

## Language & Framework Coverage

### Go (HTTP, JSON Structs & Error Branches)

- **HTTP routes**: Recognizes `net/http` (`HandleFunc`, `Handle`, method+path patterns), one local `http.HandlerFunc` forwarding wrapper, and Gin (`gin.New`, `gin.Default`, `*gin.Engine`, nested `r.Group(...)`, `c.JSON`).
- **Response keys (`response_keys`)**: Tracks top-level JSON keys from `json.NewEncoder(w).Encode`, one same-package writer helper, `gin.H`, literal `map[string]any`/`map[string]interface{}`, and structs (up to 128 top-level keys). Detects `GO_RESPONSE_KEY_REMOVED`, `GO_RESPONSE_KEY_MADE_OPTIONAL` (`omitempty`/`omitzero`), `GO_RESPONSE_TYPE_CHANGED`, and `GO_RESPONSE_MAP_UNRESOLVED`.
- **Struct wire comparison (`wire_scan`)**: Compares tracked production Go files (excluding tests, `vendor/`, `.pb.go`, hidden dirs; 2 MiB/file, 32 MiB and 2,048 files/package) for matching package directories and structs with explicit JSON tags.
  - Detects possible renames, narrowed integer ranges, quoted numeric strings, fractional values into integers, fixed arrays truncating elements, `[]byte` base64 vs array mismatches, and `JSON_STRICT_ADDITION` (`DisallowUnknownFields` straight-line before decode or through one local helper).
  - Follows one anonymous imported struct embedding within the same Go module (up to 8 imports, 32 MiB) when the defining file is unchanged and has no custom codecs or competing embeddings.
  - Flags edited custom `MarshalJSON`/`UnmarshalJSON`/`MarshalText`/`UnmarshalText` methods as `GO_JSON_GAP` (`custom_codec`).
- **Error branches**: Advisory rules (`GO_ERROR_BRANCH_ADDED`, `GO_ERROR_STATUS_CHANGED`, `GO_ERROR_BRANCH_NOT_FOUND`) check direct `errors.Is` branches followed by `http.Error`, `WriteHeader`, or `writeError` in edited packages.
- **Test hints**: Recognizes `httptest.NewRequest` with adjacent `SetPathValue` bindings.

### JavaScript, TypeScript & Vue

- **HTTP calls & field reads (`possible_read`)**: Recognizes awaited `fetch` + `response.json()`, one same-file `fetch` wrapper, imported Axios methods + `response.data`, direct TanStack `useQuery` data destructuring, and simple consecutive bindings (up to 512 tokens, 16 reads/binding, 64 reads/HTTP call).
- **Imported clients**: Follows one named or default-exported client import within a service via relative paths or literal wildcard mappings in `tsconfig.json`/`jsconfig.json`.
- **Vue**: Inspects one inline `<script>` block per `.vue` file; template expressions and external scripts are outside scope.
- **Request payloads**: Recognizes direct `fetch` serialization, Axios `data`, and wrapper options for `require_request_field` planning. Spreads, computed keys, and dynamic bodies report `unknown_payload`.
- **Client-first rollout hints**: Detects `GO_RESPONSE_READER_FIRST` (new JS/TS property read paired with a new Go response key in the same diff) and `NEW_ROUTE_CALL` (edited client calling a newly registered undocumented route).

### Python (FastAPI, Flask, Pydantic, Pytest & SDKs)

- **HTTP routes**: Recognizes FastAPI/Starlette decorators (including nested routers via explicit imports and literal prefixes), Flask routes, and Flask-AppBuilder `add_api` + `@expose` methods with literal resource names.
- **Client calls**: Recognizes `requests` and `httpx` calls with known destinations.
- **Handler writes (`handler_write`)**: On a Python dictionary assignment inside a matched route (e.g., `result["progress"] = progress`), checks whether the key is named in a simple OpenAPI JSON success response.
- **Status writes**: Detects direct `raise HTTPException(...)` in decorated module-level FastAPI/Starlette handlers (literal codes and `from`-imported status constants).
- **OpenAPI Generator Python SDKs**: Associates generated client repos with server specs via literal `param_serialize` calls, matching document titles, and ≥2 shared non-probe operations—without inventing fake operation callers from unused generated methods.
- **Pydantic base decoders (for response enum additions)**: Screens up to 8,192 non-test Python files (1 MiB/file, 64 MiB total; parses up to 4 MiB) for simple Pydantic classes and literal string enums matching the exact field path in `base_commit`.
- **Pytest candidates**: Reads up to 64 ancestor `conftest.py` files (2 MiB total) to combine FastAPI/Starlette test client `base_url` prefixes with test requests.

### Rust (Axum & Reqwest)

- **Axum dispatchers**: Traces simple named Axum handlers with a `Uri` parameter and up to 2 same-file forwarding calls checking literal `uri.path()` equality or `match` arms (up to 12 checks and 3 possible requests per check).
- **Reqwest hints**: Inspects sibling Rust files with explicit client and URL fields (at most 1 forwarding method) using `join` with literal or formatted segments. Marks evidence `incomplete` until base URLs are verified.

### Java (Spring MVC, RestHandler & Native Codecs)

- **HTTP routes**: Recognizes Spring MVC mappings and concrete classes extending `BaseRestHandler` or implementing `RestHandler` returning `List.of(new Route(...))` (follows up to 8 abstract parents and uppercase `static final String` route constants across uniquely named service files, up to 8 MiB).
- **Native message codecs**: Indexes Java enum tables declaring literal decimal opcodes, request/response direction, and static codec members (up to 4,096 declarations per scan). Does not create HTTP callers or compatibility verdicts.

---

## SQL Migrations & Queries

- **Column lineage (`tessera_context` with `relation`/`column`)**: Scans `.sql` files, Go/Rust SQL literals, native Java Spring queries, and explicit JPA mappings (up to 20,000 files, 2 MiB/file, 128 MiB budget, 10,000 retained sites). Distinguishes `column`, `ambiguous_join`, `wildcard`, `positional`, and `whole_table`.
- **Migration review (`tessera_review`)**: Inspects up to 128 edited `.sql` scripts, 32 column changes, 256 changed source files (64 MiB), and 256 sites per lookup. Ignores `.down.sql` and Goose/sql-migrate/dbmate rollback sections.
  - Emits advisory rules `SQL_POSITIONAL_INSERT`, `SQL_NEW_COLUMN_USE`, and `SQL_BACKFILL_REWRITE` (single forward `UPDATE ... CASE` remapping a baseline-selected column).
  - SQL advisories never block the default or freeze gates; check `coverage.sql_partial` for skipped inputs.

---

## Queues, Topics & Kafka Payloads

- Recognizes `TOPIC <name>` and `QUEUE <name>` operations (case-sensitive). Disambiguate brokers in `tessera.yaml` with `produces_topics: ["kafka:orders"]` / `consumes_topics: ["kafka:orders"]`.
- **Go Kafka publishers**: Links a single publisher site with a direct pointer parameter marshaled via `proto.Marshal` into a Sarama, `kafka-go`, or `franz-go` record to a unique top-level Protobuf message (up to 256 `.proto` files, 8 MiB total).
- **Kafka consumers**: Recognizes selected single-topic C# Confluent and Kotlin Kafka consumers (direct decode, one local C# method, or one typed Java method from Kotlin; up to 16 fields per consumer).
- Topic/queue links are advisory (`source_hint` in `any` watches) and do not change the compatibility gate.

---

## OpenAPI Edge Cases & Partial Reviews

- **OpenAPI 3.2 subset**: Recognizes fixed `query` operations (`QUERY`) and local media-type refs. Paths using `additionalOperations`, `in: querystring`, `itemSchema`, `prefixEncoding`, or `itemEncoding` fail comparison with an unsupported-feature diagnostic rather than silently passing.
- **Boolean schemas (3.1)**: `true` is treated as an empty schema; `false` returns an unsupported schema error so reviews cannot silently pass (`additionalProperties: false` is supported).
- **Shared component fragments**: Traces up to 16 literal `$ref` hops crossing at most 1 sibling file boundary (standalone `components` files up to 2 MiB each, 8 MiB total). Unchanged referring specs emit advisory `SHARED_COMPONENT_CHANGED` (blocks `--freeze`). Bundle revisions before relying on a compatibility gate.
- **Invalid documents (`partial_review`)**: When duplicate paths or unresolved local `#/components/schemas/...` pointers block validation, Tessera can strip only the broken paths in memory to surface provisional hints elsewhere in the file (up to 100 hints/file). Hints are never confirmed breaks; repair the file and rerun the full comparison.

---

## Test Candidate & Log Comparison Limits

- **Test search (`--tests` / `tests: true`)**: When >128 test files exist, a literal prefilter screens up to 8,192 files (64 MiB), then parses up to 128 files (256 KiB each, 4 MiB total), returning up to 3 candidate sites per route. Tessera never executes discovered tests.
- **Log comparison (`tessera_context` `traffic`)**: Accepts 1–100 grouped `{service, route, status, count}` records per window. Checks status code coverage against local OpenAPI selectors (`exact`, `class` like `4XX`, `default`, or `unlisted`) and locates up to 8 candidate 4xx/5xx write sites per route plus up to 4 OTLP Collector YAML exporter sites for `/v1/{logs,metrics,traces}`.
- **SDK request hints (`possible_sdk_requests`)**: Checks `sdk/` and `sdks/` directories for exported Go client methods and simple Python/TS HTTP helpers matching one registration on the same service. Emits `NEW_SDK_ROUTE` advisories when a registration and SDK call both change in different files.
