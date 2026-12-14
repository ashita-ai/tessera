import assert from "node:assert/strict";
import test from "node:test";
import {
  directNeighbors, edgePath, fitBoxes, layoutGraph, matchesNode, topologySource, wrapNodeName,
} from "../src/components/graph/topologyLayout.ts";

function graph(count) {
  const nodes = Array.from({ length: count }, (_, i) => ({
    id: String(i), name: `service-${i}-with-a-long-but-distinct-label`,
    kind: "service", observed_calls: 0,
  }));
  const links = [];
  for (let i = 1; i < count - 2; i++) {
    links.push([i, 0]);
    if (i > 1) links.push([i - 1, i]);
  }
  if (count > 3) links.push([0, 1]);
  const edges = links.map(([a, b]) => ({ consumer_id: String(a), producer_id: String(b), sources: ["static"], total_calls: 0 }));
  return { nodes, edges };
}

function verifyFit(layout, width) {
  const { boxes, height } = layout;
  const { x, y, k } = fitBoxes(boxes, width, height);
  assert.ok(k > 0 && Number.isFinite(k));
  for (const box of boxes) {
    assert.ok(x + (box.x - box.width / 2) * k >= 11.99);
    assert.ok(y + (box.y - box.height / 2) * k >= 11.99);
    assert.ok(x + (box.x + box.width / 2) * k <= width - 11.99);
    assert.ok(y + (box.y + box.height / 2) * k <= height - 11.99);
    for (const other of boxes) {
      if (other === box) continue;
      assert.ok(
        Math.abs(box.x - other.x) >= (box.width + other.width) / 2 + 4 ||
        Math.abs(box.y - other.y) >= (box.height + other.height) / 2 + 4,
        "card bounds must not overlap",
      );
    }
  }
}

for (const mode of ["flow", "force"]) {
  test(`${mode} contains full cards across mobile and desktop, including cycles and isolates`, () => {
    for (const count of [0, 1, 15, 30, 120]) {
      const { nodes, edges } = graph(count);
      const original = structuredClone({ nodes, edges });
      for (const width of [320, 640, 1280]) {
        const layout = layoutGraph(nodes, edges, width, 540, mode);
        assert.equal(layout.boxes.length, nodes.length);
        verifyFit(layout, width);
        if (count <= 30) {
          const fitted = fitBoxes(layout.boxes, width, layout.height);
          assert.ok(fitted.k >= 0.8, "common maps should keep readable text");
        }
      }
      assert.deepEqual({ nodes, edges }, original, "layout mutates no API data");
    }
  });
}

test("a disconnected map uses multiple rows and columns", () => {
  const { nodes } = graph(28);
  const layout = layoutGraph(nodes, [], 900, 540, "flow");
  verifyFit(layout, 900);
  assert.ok(new Set(layout.boxes.map((b) => b.x)).size > 1);
  assert.ok(new Set(layout.boxes.map((b) => b.y)).size > 1);
});

test("focus includes immediate callers and dependencies, excluding indirect services", () => {
  const links = [
    { consumer_id: "a", producer_id: "b" },
    { consumer_id: "b", producer_id: "c" },
    { consumer_id: "c", producer_id: "d" },
  ];
  assert.deepEqual(directNeighbors("b", links), new Set(["a", "b", "c"]));
});

test("map evidence distinguishes code scans, declarations and measured traffic", () => {
  const { nodes, edges } = graph(6);
  assert.equal(topologySource(nodes, edges), "Code scan");
  edges[0].sources.push("declared");
  assert.equal(topologySource(nodes, edges), "Code scan · Declared dependencies");
  nodes[0].observed_calls = 1;
  assert.match(topologySource(nodes, edges), /OTLP traffic/);
  assert.equal(topologySource([], []), "No mapped dependencies");
});

test("search matches full names and ownership when the visible label is abbreviated", () => {
  const node = { name: "catalog-" + "x".repeat(100) + "-staging", inferred_owners: ["Example Team"] };
  const lines = wrapNodeName(node.name, 14);
  assert.equal(lines.length, 3);
  assert.ok(lines.every((line) => line.length <= 14));
  assert.ok(lines.at(-1).endsWith("staging"));
  assert.ok(matchesNode(node, " staging "));
  assert.ok(matchesNode(node, "TEAM"));
  assert.equal(matchesNode(node, "production"), false);
});

test("same-column, self and reverse edges all produce finite coordinates", () => {
  const { nodes, edges } = graph(14);
  const { boxes, pitchY, gap } = layoutGraph(nodes, edges, 650, 540, "flow");
  for (const source of boxes) {
    for (const target of boxes) {
      const path = edgePath(source, target, gap, pitchY, false);
      assert.doesNotMatch(path, /NaN|Infinity/);
    }
  }
});
