import assert from "node:assert/strict";
import test from "node:test";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { emptyScanHint, exploreCounts, exploreNavigation, initialScanQuery, missingLinksHint, overviewCounts, serviceContext } from "../src/lib/explore.ts";
import { traceRefreshIntervals, traceSettings, traceStatus } from "../src/lib/traceSetup.ts";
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

test("workspace links from bundles identify consumers without inventing operation callers", () => {
  const link = { ...edges[0], operations: [{ source: "static", operation_key: "*" }] };
  const graph = { nodes, edges: [link] };
  const result = exploreNavigation(graph, "workspace");
  assert.equal(result.groups[0].title, "Mapped consumers");
  assert.equal(result.groups[1].rows[0].detail, "1 consumer");
  assert.equal(result.target.label, "Inspect dependencies for cart");
  assert.equal(result.target.operation, undefined);
  assert.equal(result.traffic.edgeCalls, 0);
  assert.equal(topologySource(nodes, graph.edges, "Workspace scan"), "Workspace scan");
  assert.match(missingLinksHint("workspace"), /client source/);
  assert.match(emptyScanHint("workspace"), /API file/);

  link.operations.push({ source: "static", operation_key: "GET /items" });
  assert.equal(exploreNavigation(graph, "workspace").target.operation, "GET /items");
});

test("preview context replaces lookup environment until a regular server is known", () => {
  assert.equal(serviceContext(undefined, "production"), undefined);
  assert.equal(serviceContext({ explore: { source: "workspace" } }, "production"), "Local workspace");
  assert.equal(serviceContext({ explore: { source: "repository" } }, "staging"), "Local preview");
  assert.equal(serviceContext({ explore: { source: "repository", review_head: "e".repeat(40) } }, "production"),
    "Git snapshot · eeeeeeeeeeee");
  assert.equal(serviceContext({ explore: { source: "kubernetes" } }, "production"), "Local preview");
  assert.equal(serviceContext({ status: "ok" }, "staging"), "staging");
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

test("only an open Explore trace panel polls for updates", () => {
  const off = { traceRefresh: false, statsRefresh: false };
  assert.deepEqual(traceRefreshIntervals(false, false, ""), off);
  assert.deepEqual(traceRefreshIntervals(false, true, "team"), off);
  assert.deepEqual(traceRefreshIntervals(true, false, "team"), off);
  assert.deepEqual(traceRefreshIntervals(true, true, ""), { traceRefresh: 5000, statsRefresh: false });
  assert.deepEqual(traceRefreshIntervals(true, true, "team"), { traceRefresh: 5000, statsRefresh: 5000 });
});

test("overview uses fresh Explore totals and drift rows while keeping team-filtered metrics global", () => {
  const graph = { nodes: [{ id: "svc", name: "web", observed_calls: 12 }], edges: [] };
  const data = {
    stats: { services: 3, active_contracts: 2, pending_changesets: 4, observed_calls: 25, drift_findings: 5 },
    nodes: graph.nodes, traffic: exploreNavigation(graph).traffic, teamFilter: "", drift: { findings: [{}] }, pendingCount: 1,
  };
  assert.deepEqual(overviewCounts(data), {
    services: 1, activeContracts: 2, pendingChangeSets: 4, serverRequests: 12, driftAlerts: 1,
  });
  assert.deepEqual(overviewCounts({ ...data, teamFilter: "team", drift: { findings: [] } }), {
    services: 3, activeContracts: 2, pendingChangeSets: 4, serverRequests: 25, driftAlerts: 0,
  });
  assert.deepEqual(overviewCounts({ ...data, traffic: undefined, drift: undefined }), {
    services: 3, activeContracts: 2, pendingChangeSets: 4, serverRequests: 25, driftAlerts: 5,
  });
  assert.deepEqual(overviewCounts({ ...data, traffic: undefined, stats: undefined }), {
    services: 1, activeContracts: "—", pendingChangeSets: 1, serverRequests: 12, driftAlerts: 1,
  });
});

test("trace counts keep server requests separate from calls between visible nodes", () => {
  const traced = { ...edges[0], total_calls: 17, sources: ["static", "otlp"], operations: [{ call_count: 17 }] };
  const db = { consumer_id: "svc", producer_id: "db", total_calls: 4, sources: ["otlp"] };
  const observed = [nodes[0], { ...nodes[1], observed_calls: 17 }, { ...nodes[2], observed_calls: 1 }];
  assert.deepEqual(exploreNavigation({ nodes, edges }).traffic, { serverRequests: 0, edgeCalls: 0 });
  assert.deepEqual(exploreNavigation({ nodes: observed, edges: [traced, db] }).traffic, { serverRequests: 18, edgeCalls: 21 });
  assert.deepEqual(exploreNavigation({ nodes: observed.slice(1), edges: [traced, db] }).traffic, { serverRequests: 18, edgeCalls: 17 });
  assert.deepEqual(exploreNavigation({ nodes: observed.slice(0, 2), edges: [traced, db] }).traffic, { serverRequests: 17, edgeCalls: 4 });
  const serverOnly = exploreNavigation({ nodes: [observed[2]], edges: [] });
  const clientOnly = exploreNavigation({ nodes, edges: [{ ...db, total_calls: 1 }] });
  assert.equal(traceStatus(serverOnly.traffic), "1 server request · 0 calls between nodes on this map");
  assert.equal(traceStatus(clientOnly.traffic), "0 server requests · 1 call between nodes on this map");
  assert.equal(traceStatus(undefined), "Waiting for map data");
});

test("reopening a report on the same port fetches the current snapshot even inside the cache window", async (t) => {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: 25_000 } } });
  t.after(() => client.clear());
  let project = "first";
  const requests = t.mock.method(globalThis, "fetch", async () => Response.json({ services: [{ name: project }] }));
  const first = new QueryObserver(client, initialScanQuery);
  const close = first.subscribe(() => {});
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(first.getCurrentResult().data.services[0].name, "first");
  close();
  project = "second";
  const second = new QueryObserver(client, initialScanQuery);
  t.after(second.subscribe(() => {}));
  assert.equal(second.getCurrentResult().isFetchedAfterMount, false);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(second.getCurrentResult().isFetchedAfterMount, true);
  assert.equal(second.getCurrentResult().data.services[0].name, "second");
  assert.equal(requests.mock.callCount(), 2);
  const [path, init] = requests.mock.calls[1].arguments;
  assert.equal(path, "/api/v1/explore/scan");
  assert.equal(init.cache, "no-store");
});

test("closing a slow report cancels its request before a new session opens", async (t) => {
  const client = new QueryClient();
  t.after(() => client.clear());
  const slow = Promise.withResolvers();
  const requests = t.mock.method(globalThis, "fetch", () => slow.promise);
  const first = new QueryObserver(client, initialScanQuery);
  const close = first.subscribe(() => {});
  const signal = requests.mock.calls[0].arguments[1].signal;
  close();
  assert.equal(signal.aborted, true);
  requests.mock.mockImplementation(async () => Response.json({ services: [] }));
  const second = new QueryObserver(client, initialScanQuery);
  t.after(second.subscribe(() => {}));
  slow.resolve(Response.json({ services: [{ name: "old" }] }));
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(second.getCurrentResult().data, { services: [] });
});

test("preview only includes a source match count when evidence exists", () => {
  const base = { services: 1, contracts: 1, dependencies: 0 };
  assert.match(exploreCounts({ ...base, route_match_count: 177 }), /177 source routes matched to OpenAPI/);
  assert.match(exploreCounts({ ...base, route_match_count: 1 }), /1 source route matched to OpenAPI/);
  assert.equal(exploreCounts({ ...base, route_match_count: 0 }), exploreCounts(base));
});

test("the first inspection opens a named source operation ahead of broader deployment hints", () => {
  const graph = {
    nodes: [...nodes, { id: "many", name: "scheduler" }],
    edges: [
      { consumer_id: "many", producer_id: "db", operations: [{ source: "static", operation_key: "*" }] },
      { consumer_id: "many", producer_id: "svc", operations: [
        { source: "otlp", operation_key: "GET /42" }, { source: "static", operation_key: "GET /ready" },
      ] },
      { ...edges[0], operations: [
        { source: "static", operation_key: "POST /adjust-stock" },
        { source: "static", operation_key: "GET /sku/{id}" },
      ] },
    ],
  };
  const result = exploreNavigation(graph);
  assert.equal(result.groups[0].rows[0].node.id, "many");
  assert.deepEqual(result.target, {
    path: "/services/cart%20web?tab=dependencies&operation=GET%20%2Fsku%2F%7Bid%7D",
    label: "Follow cart → stock",
    operation: "GET /sku/{id}",
  });
  graph.edges[2].operations.reverse();
  assert.deepEqual(exploreNavigation({ ...graph, edges: graph.edges.toReversed() }).target, result.target);
  assert.equal(exploreNavigation({ ...graph, edges: graph.edges.slice(0, 2) }).target.path,
    "/services/many?tab=dependencies");
});
