import assert from "node:assert/strict";
import test from "node:test";
import { exploreCounts, exploreTarget, missingLinksHint } from "../src/lib/explore.ts";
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
  assert.deepEqual(exploreTarget({ nodes, edges }), {
    label: "Inspect dependencies for cart",
    path: "/services/cart%20web?tab=dependencies",
  });
});

test("explore links to an available interface or node when no caller is visible", () => {
  assert.deepEqual(exploreTarget({ nodes: nodes.slice(0, 2), edges }), {
    path: "/services/svc", label: "Inspect interfaces for stock",
  });
  assert.deepEqual(exploreTarget({ nodes: nodes.slice(0, 1), edges: [] }), {
    path: "/services/db", label: "Inspect state",
  });
  assert.equal(exploreTarget({ nodes: [], edges: [] }), null);
});

test("static manifests use accurate source labels and local guidance", () => {
  assert.equal(topologySource(nodes, edges, "Manifest scan"), "Manifest scan");
  assert.equal(topologySource(nodes, edges), "Code scan");
  assert.match(missingLinksHint("kubernetes"), /selectors/);
  assert.match(missingLinksHint("repository"), /calling service/);
});
