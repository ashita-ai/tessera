import assert from "node:assert/strict";
import test from "node:test";
import { exploreCounts, exploreNavigation, missingLinksHint } from "../src/lib/explore.ts";
import { traceSettings } from "../src/lib/traceSetup.ts";
import { topologySource } from "../src/components/graph/topologyLayout.ts";

const nodes = [
  { id: "db", name: "state", kind: "database" },
  { id: "svc", name: "stock", kind: "service", interface_count: 1 },
  { id: "cart web", name: "cart", kind: "service" },
];
const edges = [{ consumer_id: "cart web", producer_id: "svc", sources: ["static"] }];

test("explore distinguishes initial scan totals from graph navigation", () => {
  assert.equal(exploreCounts({ services: 1, contracts: 1, dependencies: 1 }), "1 node · 1 contract · 1 dependency");
  assert.equal(exploreCounts({ services: 2, contracts: 0, dependencies: 3 }), "2 nodes · 0 contracts · 3 dependencies");
  assert.deepEqual(exploreNavigation({ nodes, edges }).target, {
    label: "Inspect dependencies for cart",
    path: "/services/cart%20web?tab=dependencies",
  });
});

test("explore links to an available interface or node when no caller is visible", () => {
  assert.deepEqual(exploreNavigation({ nodes: nodes.slice(0, 2), edges }).target, {
    path: "/services/svc", label: "Inspect interfaces for stock",
  });
  assert.deepEqual(exploreNavigation({ nodes: nodes.slice(0, 1), edges: [] }).target, {
    path: "/services/db", label: "Inspect state",
  });
  assert.equal(exploreNavigation({ nodes: [], edges: [] }).target, null);
});

test("static manifests use accurate source labels and local guidance", () => {
  assert.equal(topologySource(nodes, edges, "Manifest scan"), "Manifest scan");
  assert.equal(topologySource(nodes, edges), "Code scan");
  assert.match(missingLinksHint("kubernetes"), /selectors/);
  assert.match(missingLinksHint("repository"), /calling service/);
});

test("navigation ranks distinct providers and callers without treating operations or traffic as extra links", () => {
  const main = { id: "main", name: "web", kind: "service" };
  const shared = { consumer_id: main.id, producer_id: "svc" };
  const graph = {
    nodes: [...nodes, main],
    edges: [
      ...edges,
      { ...edges[0], total_calls: 5000, operations: [{ operation_key: "GET /stock" }] },
      shared,
      { ...shared, producer_id: "db" },
      { ...shared, producer_id: main.id },
      { ...shared, consumer_id: "outside" },
      { ...shared, producer_id: "outside" },
    ],
  };
  const result = exploreNavigation(graph);
  assert.equal(result.hasLinks, true);
  assert.equal(result.target.path, "/services/main?tab=dependencies");
  const [callers, providers, interfaces] = result.groups;
  assert.deepEqual(callers.rows.map(({ node, detail }) => [node.name, detail]), [
    ["web", "2 providers"], ["cart", "1 provider"],
  ]);
  assert.equal(providers.title, "Shared providers");
  assert.deepEqual(providers.rows.map(({ node, detail }) => [node.name, detail]), [["stock", "2 callers"]]);
  assert.equal(providers.rows[0].path, "/services/svc?tab=dependencies");
  assert.equal(interfaces.rows[0].path, "/services/svc");
  assert.deepEqual(exploreNavigation({ nodes: graph.nodes.toReversed(), edges: graph.edges.toReversed() }), result);
});

test("unlinked maps separate node kinds and prioritize services with inspectable interfaces", () => {
  const inventory = [
    ...nodes,
    { id: "bus", name: "event-bus", kind: "queue" },
    { id: "payment", name: "payment-api", kind: "external" },
    { id: "web", name: "frontend", kind: "service", needs_count: 3 },
  ];
  const result = exploreNavigation({ nodes: inventory, edges: [] });
  assert.equal(result.hasLinks, false);
  assert.equal(result.target.path, "/services/svc");
  assert.deepEqual(result.groups.map((group) => group.title), [
    "Unlinked services", "Unlinked databases", "Unlinked queues", "Unlinked external APIs",
  ]);
  assert.deepEqual(result.groups[0].rows.map(({ node, detail }) => [node.name, detail]), [
    ["stock", "1 interface"], ["frontend", "3 runtime needs"], ["cart", undefined],
  ]);
});

test("mixed graphs keep unlinked nodes distinct from one-to-one dependencies", () => {
  const { groups } = exploreNavigation({ nodes, edges });
  assert.equal(groups[1].title, "Mapped providers");
  assert.equal(groups[1].rows[0].detail, "1 caller");
  assert.equal(groups[2].title, "Unlinked nodes");
  assert.deepEqual(groups[2].rows.map(({ node }) => node.name), ["state"]);
});

test("trace settings use the temporary receiver port and only configure traces", () => {
  assert.equal(traceSettings("http://127.0.0.1:55421"), [
    "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:55421/v1/traces",
    "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf",
  ].join("\n"));
});

test("local trace count uses each visible pair once, including mixed evidence", () => {
  const traced = { ...edges[0], total_calls: 17, sources: ["static", "otlp"], operations: [{ call_count: 17 }] };
  const db = { consumer_id: "svc", producer_id: "db", total_calls: 4, sources: ["otlp"] };
  assert.equal(exploreNavigation({ nodes, edges }).observedCalls, 0);
  assert.equal(exploreNavigation({ nodes, edges: [traced, db] }).observedCalls, 21);
  assert.equal(exploreNavigation({ nodes: nodes.slice(1), edges: [traced, db] }).observedCalls, 17);
});

test("preview only includes a source match count when evidence exists", () => {
  const base = { services: 1, contracts: 1, dependencies: 0 };
  assert.match(exploreCounts({ ...base, route_match_count: 177 }), /177 source routes matched to OpenAPI/);
  assert.match(exploreCounts({ ...base, route_match_count: 1 }), /1 source route matched to OpenAPI/);
  assert.equal(exploreCounts({ ...base, route_match_count: 0 }), exploreCounts(base));
});
