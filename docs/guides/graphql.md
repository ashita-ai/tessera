# GraphQL Contracts Guide

Tessera v2 parses and diffs GraphQL Schema Definition Language (`.graphql` / `.gql`) using [`vektah/gqlparser/v2`](https://github.com/vektah/gqlparser), evaluating full AST types with accurate input/output nullability variance.

## 1. Define a GraphQL Interface in `tessera.yaml`

```yaml
service: web-bff
team: web
tier: standard
otel_service_name: web-bff

interfaces:
  - name: storefront-graphql
    protocol: graphql
    spec: schema/storefront.graphql
    compatibility_mode: backward
    guarantees:
      latency_p99_ms: 150
      availability_pct: 99.9
```

## 2. Example GraphQL SDL

```graphql
enum OrderStatus {
  PENDING
  PAID
  SHIPPED
}

input CreateOrderInput {
  customerId: ID!
  items: [String!]!
  couponCode: String
}

type OrderView {
  id: ID!
  status: OrderStatus!
  totalCents: Int!
  currency: String!
}

type Query {
  order(id: ID!): OrderView
  orders(limit: Int = 20): [OrderView!]!
}

type Mutation {
  createOrder(input: CreateOrderInput!): OrderView!
}
```

Tessera extracts operations from `Query`, `Mutation`, and `Subscription` root types using the canonical format `<Root>.<field>`:

- `Query.order`
- `Query.orders`
- `Mutation.createOrder`

These match OpenTelemetry GraphQL attributes (`graphql.operation.type` + `graphql.operation.name`) for live traffic and drift correlation.

## 3. Run Local GraphQL Diffs

```bash
tessera diff schema/v1/storefront.graphql schema/v2/storefront.graphql
```

### Breaking vs. Safe GraphQL Changes

| Change | Safe or Breaking? | Diff Code |
|---|---|---|
| Remove `OrderView.currency` | **BREAKING** | `GQL_FIELD_REMOVED` |
| Change `OrderView.totalCents: Int!` &rarr; `Int` (nullable) | **BREAKING** (covariant output) | `GQL_FIELD_TYPE_CHANGED` |
| Change `OrderView.totalCents: Int` &rarr; `Int!` (non-null) | **Safe** | *(compatible)* |
| Change `CreateOrderInput.couponCode: String` &rarr; `String!` | **BREAKING** (contravariant input) | `GQL_INPUT_FIELD_TYPE_CHANGED` |
| Change `CreateOrderInput.customerId: ID!` &rarr; `ID` | **Safe** | *(compatible)* |
| Add `orders(region: String!)` without default | **BREAKING** | `GQL_ARG_ADDED_REQUIRED` |
| Add `@oneOf` to a reachable input object | **BREAKING** in backward and full modes | `GQL_INPUT_ONEOF_ADDED` |
| Remove `@oneOf` from a reachable input object | **BREAKING** in forward and full modes | `GQL_INPUT_ONEOF_REMOVED` |
| Add `orders(region: String! = "us")` with default | **Safe** | *(compatible)* |
| Remove `OrderStatus.PENDING` | **BREAKING** | `GQL_ENUM_VALUE_REMOVED` |
| Remove a type or change `OBJECT` &rarr; `INTERFACE` | **BREAKING** | `GQL_TYPE_REMOVED`, `GQL_TYPE_KIND_CHANGED` |
| Add new field `OrderView.trackingUrl: String` | **Safe** (`info`) | `GQL_FIELD_ADDED` |

## 4. Check & Publish Against Tessera

```bash
tessera check \
  --server http://localhost:9440 \
  --service web-bff \
  --interface storefront-graphql \
  --spec schema/storefront.graphql \
  --format markdown

tessera publish \
  --server http://localhost:9440 \
  --service web-bff \
  --interface storefront-graphql \
  --spec schema/storefront.graphql \
  --ref "PR#204"
```
