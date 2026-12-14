import assert from "node:assert/strict";
import test from "node:test";
import {
  directNeighbors, edgeRoute, filterLinks, fitBoxes, keyboardTarget, layoutGraph, matchesNode, matchingNodes,
  operationPreview, topologySource, wrapNodeName,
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
  assert.ok(matchesNode({ ...node, service_aliases: ["public-web"] }, "PUBLIC-Web"));
  assert.ok(matchesNode(node, " staging "));
  assert.ok(matchesNode(node, "TEAM"));
  assert.equal(matchesNode(node, "production"), false);
});

test("preview search ignores default environments and keeps service name matches", () => {
  const nodes = [
    { id: "one", name: "app", environment: "production" },
    { id: "two", name: "production-lines", environment: "staging" },
  ];
  assert.deepEqual(matchingNodes(nodes, [], "production", false), [nodes[1]]);
  assert.deepEqual(matchingNodes(nodes, [], "production"), [nodes[1], nodes[0]]);
});

test("labels balance whole words and avoid leaving an orphan letter", () => {
  assert.deepEqual(wrapNodeName("gateway-doc-processor", 20), ["gateway-doc-", "processor"]);
  assert.deepEqual(wrapNodeName("shipping-transactionhistory", 20), ["shipping-", "transactionhistory"]);
  for (const capacity of [13, 15, 20, 22]) {
    for (let size = 1; size <= capacity * 3; size++) {
      const name = "𐐀".repeat(size);
      const lines = wrapNodeName(name, capacity);
      assert.equal(lines.join(""), name);
      assert.equal(lines.length, Math.ceil(size / capacity));
      assert.ok(lines.every((line) => Array.from(line).length <= capacity));
      if (size > capacity) assert.ok(Array.from(lines.at(-1)).length > 1);
    }
  }
});

test("same-column, self and reverse edges all produce finite coordinates", () => {
  const { nodes, edges } = graph(14);
  const { boxes, pitchY, gap } = layoutGraph(nodes, edges, 650, 540, "flow");
  for (const source of boxes) {
    for (const target of boxes) {
      const { path, anchor } = edgeRoute(source, target, gap, pitchY, false);
      if (source === target) assert.equal(anchor, undefined);
      else assert.ok(Number.isFinite(anchor.x) && Number.isFinite(anchor.y));
      assert.doesNotMatch(path, /NaN|Infinity/);
    }
  }
});

test("search ranks exact names first and uses operation evidence from both endpoints", () => {
  const nodes = [
    { id: "a", name: "legacy-catalog" },
    { id: "b", name: "catalog-worker", tags: ["nightly"] },
    { id: "c", name: "catalog", protocols: ["grpc"] },
    { id: "d", name: "gateway", environment: "test" },
  ];
  const links = [
    { consumer_id: "d", producer_id: "c", operations: [{ operation_key: "Shop/GetItem" }] },
    { consumer_id: "a", producer_id: "c", operations: [{ operation_key: "*" }] },
  ];
  const ids = (query) => matchingNodes(nodes, links, query).map((node) => node.id);
  assert.deepEqual(ids(" catalog "), ["c", "b", "a"]);
  assert.deepEqual(ids("getitem"), ["c", "d"]);
  assert.deepEqual(ids("*"), []);
  assert.deepEqual(ids("gRPC"), ["c"]);
  assert.deepEqual(ids("NIGHTLY"), ["b"]);
  assert.deepEqual(ids("test"), ["d"]);
});

test("the inspector follows the same operation from either endpoint without exposing free text or trace paths", () => {
  const operation = "GET /items/{id}";
  const traced = "GET /items/123";
  const edge = {
    consumer_id: "web shop", consumer_name: "shop", producer_id: "p", producer_name: "catalog",
    operations: [
      { source: "declared", operation_key: operation }, { source: "static", operation_key: operation },
      { source: "otlp", operation_key: traced }, { source: "static", operation_key: "*" },
    ],
  };
  for (const id of ["web shop", "p"]) {
    const exact = operationPreview([edge], id, "  get /items/{id} ");
    assert.deepEqual(exact.links, [{ caller: "shop", provider: "catalog", operation }]);
    assert.equal(exact.to, `/services/${encodeURIComponent(id)}?tab=dependencies&operation=GET%20%2Fitems%2F%7Bid%7D`);
    assert.equal(exact.state, undefined);
    const partial = operationPreview([edge], id, " ITEMS ");
    assert.equal(partial.links.length, 2);
    assert.equal(partial.state.relationshipQuery, "ITEMS");
    const live = operationPreview([edge], id, traced);
    assert.equal(live.to, `/services/${encodeURIComponent(id)}?tab=dependencies`);
    assert.equal(live.state.relationshipQuery, traced);
  }
  assert.equal(operationPreview([edge], "other", operation), undefined);
  for (const term of ["shop", " ", "*", "no operation"]) assert.equal(operationPreview([edge], "p", term), undefined);
});

test("source filters limit both search and inspector operations on a shared link", () => {
  const original = {
    nodes: [{ id: "a", name: "shop" }, { id: "b", name: "api" }],
    edges: [{
      consumer_id: "a", producer_id: "b", sources: ["declared", "static", "otlp"],
      operations: [
        { source: "declared", operation_key: "GET /declared" },
        { source: "static", operation_key: "GET /inferred" },
        { source: "otlp", operation_key: "GET /observed" },
      ],
    }],
  };
  for (const source of ["declared", "static", "otlp"]) {
    const { nodes, edges } = filterLinks(original, source);
    for (const op of original.edges[0].operations) {
      const include = source === op.source;
      assert.equal(matchingNodes(nodes, edges, op.operation_key).length, include ? 2 : 0);
      assert.equal(!!operationPreview(edges, "a", op.operation_key), include);
    }
  }
  assert.equal(original.edges[0].operations.length, 3);
});

test("undeclared search uses uncovered OTLP operations only, falling back for older servers", () => {
  const nodes = [{ id: "a", name: "shop" }, { id: "b", name: "catalog" }];
  const mixed = {
    consumer_id: "a", producer_id: "b", sources: ["declared", "otlp"], undeclared: true,
    operations: [
      { source: "declared", operation_key: "GET /private", undeclared: false },
      { source: "otlp", operation_key: "GET /orders", interface_id: "public", undeclared: false },
      { source: "otlp", operation_key: "GET /orders", interface_id: "staff", undeclared: true },
      { source: "otlp", operation_key: "GET /covered", undeclared: false },
      { source: "otlp", operation_key: "GET /unknown" },
    ],
  };
  const { edges } = filterLinks({ nodes, edges: [mixed] }, "undeclared");
  assert.deepEqual(edges[0].operations, [mixed.operations[2]]);
  assert.equal(matchingNodes(nodes, edges, "orders").length, 2);
  for (const query of ["covered", "private", "unknown"]) {
    assert.equal(matchingNodes(nodes, edges, query).length, 0);
    assert.equal(operationPreview(edges, "a", query), undefined);
  }
  const legacy = { ...mixed, operations: [{ source: "otlp", operation_key: "GET /legacy" }] };
  assert.deepEqual(filterLinks({ nodes, edges: [legacy] }, "undeclared").edges, [legacy]);
  assert.equal(mixed.operations.length, 5);
});

test("connection filters keep candidates distinct and only include links between visible nodes", () => {
  const data = graph(9);
  const one = data.edges[0];
  one.sources = ["otlp"];
  one.undeclared = true;
  const connected = filterLinks(data, "connected");
  const isolated = filterLinks(data, "isolated");
  assert.equal(connected.nodes.length + isolated.nodes.length, data.nodes.length);
  assert.equal(isolated.nodes.length, 2);
  assert.equal(isolated.edges.length, 0);
  assert.deepEqual(filterLinks(data, "otlp").edges, [one]);
  assert.deepEqual(filterLinks(data, "undeclared").edges, [one]);
  assert.equal(filterLinks(data, "declared").nodes.length, 0);
  assert.equal(filterLinks(data, "all"), data);
});

test("arrow keys move by visual position independent of API order", () => {
  const boxes = [{ x: 20, y: 10 }, { x: 10, y: 10 }, { x: 10, y: 0 }, { x: 20, y: 0 }];
  assert.equal(keyboardTarget(boxes, boxes[0], "ArrowLeft"), 1);
  assert.equal(keyboardTarget(boxes, boxes[0], "ArrowUp"), 3);
  assert.equal(keyboardTarget(boxes, boxes[0], "ArrowRight"), -1);
  assert.equal(keyboardTarget(boxes, boxes[0], "Enter"), -1);
});

test("traffic counts follow routed edges around intervening nodes", () => {
  const source = { x: 0, y: 0, width: 156, height: 48 };
  const gap = 80;
  const rowHeight = 120;
  const bypass = edgeRoute(source, { ...source, x: 472 }, gap, rowHeight, false);
  assert.equal(bypass.anchor.y, rowHeight / 2);
  assert.ok(Math.abs(bypass.anchor.x - 236) < 2);
  const vertical = edgeRoute(source, { ...source, y: 120 }, gap, rowHeight, false);
  assert.ok(vertical.anchor.x > source.width / 2);
  assert.equal(vertical.anchor.y, 60);
  const adjacent = edgeRoute(source, { ...source, x: 236 }, gap, rowHeight, false);
  assert.equal(adjacent.anchor.y, 0);
  assert.ok(Math.abs(adjacent.anchor.x - 118) < 2);
  const free = edgeRoute(source, { ...source, x: 472, y: 120 }, gap, rowHeight, true);
  assert.deepEqual(free.anchor, { x: 236, y: 60 });
});
