export interface ProtocolSample {
  label: string;
  description: string;
  oldSpec: string;
  newSpec: string;
}

export const PROTOCOL_SAMPLES: Record<"openapi" | "grpc" | "graphql", ProtocolSample> = {
  openapi: {
    label: "OpenAPI 3.x (Orders HTTP)",
    description: "Required request parameter added & response field type narrowed",
    oldSpec: `openapi: 3.0.3
info:
  title: Orders API
  version: 1.4.0
paths:
  /orders/{id}:
    get:
      summary: Fetch an order by ID
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: string
      responses:
        '200':
          description: Order detail
          content:
            application/json:
              schema:
                type: object
                required: [id, status, total_cents, currency]
                properties:
                  id:
                    type: string
                  status:
                    type: string
                    enum: [pending, paid, shipped, canceled]
                  total_cents:
                    type: integer
                  currency:
                    type: string
                  customer_email:
                    type: string
  /orders:
    post:
      summary: Create a new order
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [customer_id, items]
              properties:
                customer_id:
                  type: string
                items:
                  type: array
                  items:
                    type: object
      responses:
        '201':
          description: Created
`,
    newSpec: `openapi: 3.0.3
info:
  title: Orders API
  version: 2.0.0
paths:
  /orders/{id}:
    get:
      summary: Fetch an order by ID
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: string
        - name: tenant_id
          in: header
          required: true
          schema:
            type: string
      responses:
        '200':
          description: Order detail
          content:
            application/json:
              schema:
                type: object
                required: [id, status, amount_minor_units, currency]
                properties:
                  id:
                    type: string
                  status:
                    type: string
                    enum: [pending, paid, shipped]
                  amount_minor_units:
                    type: integer
                  currency:
                    type: string
  /orders:
    post:
      summary: Create a new order
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [customer_id, items, idempotency_key]
              properties:
                customer_id:
                  type: string
                idempotency_key:
                  type: string
                items:
                  type: array
                  items:
                    type: object
      responses:
        '201':
          description: Created
`,
  },
  grpc: {
    label: "gRPC Protobuf (Wire-Tag + int64 → sint64)",
    description: "Detects protobuf field number re-assignment and wire-incompatible int64 → sint64 zig-zag change",
    oldSpec: `syntax = "proto3";

package payments.v1;

service PaymentsService {
  rpc AuthorizePayment(AuthorizeRequest) returns (AuthorizeResponse);
  rpc RefundPayment(RefundRequest) returns (RefundResponse);
}

message AuthorizeRequest {
  string order_id = 1;
  int64 amount_cents = 2;
  string currency = 3;
  string payment_method_id = 4;
}

message AuthorizeResponse {
  string authorization_id = 1;
  string status = 2;
  int64 authorized_cents = 3;
}

message RefundRequest {
  string authorization_id = 1;
  int64 amount_cents = 2;
}

message RefundResponse {
  string refund_id = 1;
  string status = 2;
}
`,
    newSpec: `syntax = "proto3";

package payments.v1;

service PaymentsService {
  rpc AuthorizePayment(AuthorizeRequest) returns (AuthorizeResponse);
  rpc CapturePayment(CaptureRequest) returns (CaptureResponse);
}

message AuthorizeRequest {
  string order_id = 1;
  sint64 amount_cents = 2; // BREAKING: int64 -> sint64 changes wire encoding (varint vs zigzag)!
  string currency = 5;     // BREAKING: wire tag changed from 3 -> 5!
  string payment_method_id = 4;
  string idempotency_key = 6;
}

message AuthorizeResponse {
  string authorization_id = 1;
  string status = 2;
  int64 authorized_cents = 3;
  string processor_ref = 4;
}

message CaptureRequest {
  string authorization_id = 1;
}

message CaptureResponse {
  string capture_id = 1;
}
`,
  },
  graphql: {
    label: "GraphQL SDL (Checkout Federation)",
    description: "Removed query field, tightened input argument nullability, removed enum value",
    oldSpec: `enum FulfillmentStatus {
  PENDING
  PACKING
  SHIPPED
  DELIVERED
  RETURNED
}

type Order {
  id: ID!
  customerEmail: String!
  totalCents: Int!
  status: FulfillmentStatus!
  trackingCode: String
}

type Query {
  order(id: ID!, includeHistory: Boolean): Order
  ordersByCustomer(customerId: ID!): [Order!]!
}

type Mutation {
  cancelOrder(id: ID!, reason: String): Order!
}
`,
    newSpec: `enum FulfillmentStatus {
  PENDING
  PACKING
  SHIPPED
  DELIVERED
}

type Order {
  id: ID!
  totalMinorUnits: Int!
  status: FulfillmentStatus!
  trackingCode: String
  estimatedDeliveryIso: String
}

type Query {
  order(id: ID!, tenantId: ID!, includeHistory: Boolean): Order
  ordersByCustomer(customerId: ID!): [Order!]!
}

type Mutation {
  cancelOrder(id: ID!, reason: String!): Order!
}
`,
  },
};
