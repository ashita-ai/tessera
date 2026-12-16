import assert from "node:assert/strict";
import test from "node:test";
import {
  buildNodeImpactIndex,
  compareNodeImpact,
  describeExposedSurface,
  formatExposedLabel,
  summarizeTopologyImpact,
} from "../src/lib/impactSummary.ts";

function makeNode(overrides) {
  return {
    id: "svc-1",
    name: "orders",
    environment: "production",
    kind: "service",
    tier: "standard",
    protocols: [],
    interface_count: 0,
    operation_count: 0,
    observed_calls: 0,
    observed_errors: 0,
    has_pending_breaking: false,
    ...overrides,
  };
}

function makeEdge(overrides) {
  return {
    consumer_id: "web",
    consumer_name: "web",
    producer_id: "orders",
    producer_name: "orders",
    sources: ["static"],
    operations: [],
    total_calls: 0,
    total_errors: 0,
    max_latency_p99_ms: 0,
    undeclared: false,
    ...overrides,
  };
}

test("buildNodeImpactIndex computes consumers, dependencies, call sites, and cross-repo flags from edges alone", () => {
  const nodes = [
    makeNode({ id: "orders", name: "orders", operation_count: 6, exposed_route_count: 10, workflow_count: 2 }),
    makeNode({ id: "web", name: "web", exposed_route_count: 4 }),
    makeNode({ id: "billing", name: "billing", protocols: ["openapi"], interface_count: 1, operation_count: 5 }),
    makeNode({ id: "pg", name: "orders-db", kind: "database" }),
  ];

  const edges = [
    makeEdge({
      consumer_id: "web",
      consumer_name: "web",
      producer_id: "orders",
      producer_name: "orders",
      cross_repo: true,
      operations: [
        { operation_key: "POST /orders", source: "static", call_site: "web/src/cart.ts:42", call_count: 0, error_count: 0, latency_p99_ms: 0 },
        { operation_key: "GET /orders/{id}", source: "static", call_site: "web/src/order.ts:18", call_count: 0, error_count: 0, latency_p99_ms: 0 },
      ],
    }),
    makeEdge({
      consumer_id: "billing",
      consumer_name: "billing",
      producer_id: "orders",
      producer_name: "orders",
      operations: [
        { operation_key: "GET /orders/{id}", source: "static", call_site: "billing/client.go:91", call_count: 0, error_count: 0, latency_p99_ms: 0 },
      ],
    }),
    makeEdge({
      consumer_id: "orders",
      consumer_name: "orders",
      producer_id: "pg",
      producer_name: "orders-db",
      operations: [
        { operation_key: "*", source: "static", call_count: 0, error_count: 0, latency_p99_ms: 0 },
      ],
    }),
    // Self-edge should be ignored.
    makeEdge({
      consumer_id: "orders",
      consumer_name: "orders",
      producer_id: "orders",
      producer_name: "orders",
      operations: [{ operation_key: "GET /internal", source: "static", call_count: 0, error_count: 0, latency_p99_ms: 0 }],
    }),
  ];

  const index = buildNodeImpactIndex(nodes, edges);

  const orders = index.get("orders");
  assert.ok(orders);
  assert.equal(orders.consumerCount, 2);
  assert.equal(orders.dependencyCount, 1);
  assert.equal(orders.incomingOpCount, 3);
  assert.equal(orders.exposedOpCount, 10);
  assert.equal(orders.workflowCount, 2);
  assert.equal(orders.topicCount, 0);

  // Sorted by operationCount desc -> web (2) before billing (1).
  assert.deepEqual(
    orders.consumers.map((c) => ({
      id: c.serviceId,
      ops: c.operationCount,
      crossRepo: c.crossRepo,
      callSites: c.callSites,
    })),
    [
      { id: "web", ops: 2, crossRepo: true, callSites: ["web/src/cart.ts:42", "web/src/order.ts:18"] },
      { id: "billing", ops: 1, crossRepo: false, callSites: ["billing/client.go:91"] },
    ],
  );

  // Wildcard dependency on database keeps operationCount at 0 and records "*".
  assert.equal(orders.dependencies.length, 1);
  assert.equal(orders.dependencies[0].serviceId, "pg");
  assert.equal(orders.dependencies[0].operationCount, 0);
  assert.deepEqual(orders.dependencies[0].operations, ["*"]);

  const web = index.get("web");
  assert.ok(web);
  assert.equal(web.consumerCount, 0);
  assert.equal(web.dependencyCount, 1);
  assert.equal(web.exposedOpCount, 4);
});

test("buildNodeImpactIndex preserves backend counters when edges are omitted or partial", () => {
  const nodes = [
    makeNode({
      id: "hub",
      name: "workflow-engine",
      consumer_count: 5,
      dependency_count: 2,
      incoming_op_count: 9,
      exposed_route_count: 40,
      workflow_count: 40,
      topic_count: 3,
    }),
  ];

  const index = buildNodeImpactIndex(nodes, []);
  const hub = index.get("hub");
  assert.ok(hub);
  assert.equal(hub.consumerCount, 5);
  assert.equal(hub.dependencyCount, 2);
  assert.equal(hub.incomingOpCount, 9);
  assert.equal(hub.exposedOpCount, 40);
  assert.equal(hub.workflowCount, 40);
  assert.equal(hub.topicCount, 3);
});

test("summarizeTopologyImpact classifies static vs runtime graphs and ranks top impacted services", () => {
  const nodes = [
    makeNode({ id: "alpha", name: "alpha-api", protocols: ["openapi"], interface_count: 1, operation_count: 8 }),
    makeNode({ id: "beta", name: "beta-worker", exposed_route_count: 40, workflow_count: 40 }),
    makeNode({ id: "gamma", name: "gamma-bus", kind: "queue", exposed_route_count: 3, topic_count: 3 }),
    makeNode({ id: "edge", name: "edge-gateway", exposed_route_count: 5 }),
    makeNode({ id: "unused", name: "cron-job" }),
  ];

  const edges = [
    makeEdge({
      consumer_id: "edge",
      consumer_name: "edge-gateway",
      producer_id: "alpha",
      producer_name: "alpha-api",
      cross_repo: true,
      operations: [
        { operation_key: "GET /v1/items", source: "static", call_count: 0, error_count: 0, latency_p99_ms: 0 },
        { operation_key: "POST /v1/items", source: "static", call_count: 0, error_count: 0, latency_p99_ms: 0 },
      ],
    }),
    makeEdge({
      consumer_id: "beta",
      consumer_name: "beta-worker",
      producer_id: "alpha",
      producer_name: "alpha-api",
      operations: [
        { operation_key: "GET /v1/items", source: "static", call_count: 0, error_count: 0, latency_p99_ms: 0 },
      ],
    }),
    makeEdge({
      consumer_id: "edge",
      consumer_name: "edge-gateway",
      producer_id: "beta",
      producer_name: "beta-worker",
      operations: [
        { operation_key: "WORKFLOW SyncInventory", source: "static", call_count: 0, error_count: 0, latency_p99_ms: 0 },
      ],
    }),
    makeEdge({
      consumer_id: "beta",
      consumer_name: "beta-worker",
      producer_id: "gamma",
      producer_name: "gamma-bus",
      operations: [{ operation_key: "*", source: "static", call_count: 0, error_count: 0, latency_p99_ms: 0 }],
    }),
  ];

  const summary = summarizeTopologyImpact(nodes, edges);
  assert.equal(summary.hasRuntimeTraffic, false);
  assert.equal(summary.serviceCount, 4);
  assert.equal(summary.infraCount, 1);
  assert.equal(summary.exactOpLinks, 4);
  assert.equal(summary.wildcardLinks, 1);
  assert.equal(summary.crossRepoEdges, 1);
  assert.equal(summary.totalExposedOps, 8 + 40 + 3 + 5);
  assert.equal(summary.publishedContractServices, 1);
  assert.equal(summary.inferredSurfaceServices, 3);
  assert.equal(summary.totalWorkflows, 40);
  assert.equal(summary.totalTopics, 3);

  // Ranking prioritizes actual services with consumers: alpha (2 callers, 3 ops) -> beta (1 caller, 1 op, 40 exposed).
  // Infra nodes (gamma queue) don't crowd out application services when services have callers, and 0-caller nodes are excluded.
  assert.deepEqual(
    summary.topImpactedServices.map((s) => s.node.id),
    ["alpha", "beta"],
  );

  // Runtime traffic detection triggers on either node observed_calls or edge total_calls.
  const withNodeTraffic = summarizeTopologyImpact(
    [{ ...nodes[0], observed_calls: 12 }, ...nodes.slice(1)],
    edges,
  );
  assert.equal(withNodeTraffic.hasRuntimeTraffic, true);

  const withEdgeTraffic = summarizeTopologyImpact(
    nodes,
    [{ ...edges[0], total_calls: 5 }, ...edges.slice(1)],
  );
  assert.equal(withEdgeTraffic.hasRuntimeTraffic, true);
});

test("compareNodeImpact breaks ties by consumerCount, incomingOpCount, exposedOpCount, then name", () => {
  const items = [
    { name: "z-svc", consumerCount: 1, incomingOpCount: 2, exposedOpCount: 10 },
    { name: "a-svc", consumerCount: 1, incomingOpCount: 2, exposedOpCount: 10 },
    { name: "rich-svc", consumerCount: 1, incomingOpCount: 2, exposedOpCount: 25 },
    { name: "busy-svc", consumerCount: 1, incomingOpCount: 5, exposedOpCount: 1 },
    { name: "hub-svc", consumerCount: 3, incomingOpCount: 1, exposedOpCount: 1 },
  ];

  const sorted = [...items].sort(compareNodeImpact).map((i) => i.name);
  assert.deepEqual(sorted, ["hub-svc", "busy-svc", "rich-svc", "a-svc", "z-svc"]);
});

test("formatExposedLabel and describeExposedSurface classify contracts, workflows, topics, and code routes", () => {
  assert.equal(formatExposedLabel({ kind: "service", protocols: ["openapi"] }), "OpenAPI");
  assert.equal(
    formatExposedLabel({ kind: "service", protocols: [], exposed_route_count: 40, workflow_count: 40 }),
    "40 workflows",
  );
  assert.equal(
    formatExposedLabel({ kind: "service", protocols: [], exposed_route_count: 3, topic_count: 3 }),
    "3 topics",
  );
  assert.equal(
    formatExposedLabel({ kind: "service", protocols: [], exposed_route_count: 12 }),
    "12 code routes",
  );
  assert.equal(
    formatExposedLabel(
      { kind: "service", protocols: [] },
      ["WORKFLOW ProvisionAccount", "ACTIVITY SendEmail", "TOPIC account.created", "GET /health"],
    ),
    "2 workflows · 1 topic · 1 code route",
  );
  assert.equal(
    formatExposedLabel(
      { kind: "service", protocols: ["openapi", "grpc"], workflow_count: 4, exposed_route_count: 10 },
    ),
    "OpenAPI · gRPC · 4 workflows",
  );
  assert.equal(formatExposedLabel({ kind: "service", protocols: [] }), "no contracts");
  assert.equal(formatExposedLabel({ kind: "database", protocols: [] }), "database");

  const surface = describeExposedSurface(
    { kind: "service", protocols: [], operation_count: 2, exposed_route_count: 40, workflow_count: 40 },
  );
  assert.equal(surface.totalExposedOps, 40);
  assert.equal(surface.workflowCount, 40);
  assert.equal(surface.codeRouteCount, 0);
});
