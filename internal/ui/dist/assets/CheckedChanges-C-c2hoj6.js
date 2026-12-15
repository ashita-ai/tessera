import{b as d,j as e}from"./vendor-react-wtcE9cId.js";import{an as p,ao as u}from"./index-BY7cxczi.js";const g={openapi:{label:"OpenAPI 3.x (Orders HTTP)",description:"Required request parameter added & response field type narrowed",oldSpec:`openapi: 3.0.3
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
`,newSpec:`openapi: 3.0.3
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
`},grpc:{label:"gRPC Protobuf (Wire-Tag + int64 → sint64)",description:"Detects protobuf field number re-assignment and wire-incompatible int64 → sint64 zig-zag change",oldSpec:`syntax = "proto3";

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
`,newSpec:`syntax = "proto3";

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
`},graphql:{label:"GraphQL SDL (Checkout Federation)",description:"Removed query field, tightened input argument nullability, removed enum value",oldSpec:`enum FulfillmentStatus {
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
`,newSpec:`enum FulfillmentStatus {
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
`}};function l({changes:a}){const[r,o]=d.useState(0),t=d.useMemo(()=>p(a),[a]),i=5,s=r*i,n=Math.min(s+i,t.length);return e.jsxs(e.Fragment,{children:[t.length>i&&e.jsxs("div",{className:"flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-xs text-t2",children:[e.jsxs("span",{role:"status",children:[s+1,"–",n," of ",t.length," changes"]}),e.jsxs("div",{className:"flex gap-3",children:[e.jsx("button",{type:"button","aria-disabled":!r,"aria-label":"Previous changes",className:"py-1 text-accent aria-disabled:text-t3",onClick:()=>r>0&&o(r-1),children:"Previous"}),e.jsx("button",{type:"button","aria-disabled":n===t.length,"aria-label":"Next changes",className:"py-1 text-accent aria-disabled:text-t3",onClick:()=>n<t.length&&o(r+1),children:"Next"})]})]}),e.jsx(u,{changes:t.slice(s,n)},s)]})}export{l as C,g as P};
