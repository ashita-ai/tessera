import assert from "node:assert/strict";
import test from "node:test";
import { helmPreview, kubernetesResults, kubernetesScope, localKubernetesImport, serviceAliases } from "../src/lib/kubernetes.ts";

const result = {
  nodes: [
    { name: "cart.blue", namespace: "blue", workload_kind: "Deployment", service_aliases: ["cart-api", "cart-api"], secret_refs: 2 },
    { name: "cart.green", namespace: "green", workload_kind: "Deployment", service_aliases: ["cart-api"], config_map_refs: 1 },
    { name: "catalog", namespace: "blue", workload_kind: "StatefulSet" },
  ],
  edges: [
    { consumer: "cart.blue", producer: "catalog", source: "kubernetes:env", evidence: "env:CATALOG_HOST" },
    { consumer: "cart.green", producer: "catalog", source: "kubernetes:env", evidence: "env:STORE_ADDR" },
  ],
};

test("explicit scope is trimmed and blank values use server defaults", () => {
  assert.deepEqual(kubernetesScope(" preview ", " orders "), { context: "preview", namespace: "orders" });
  assert.equal(JSON.stringify(kubernetesScope("", "  ")), "{}");
  assert.equal(JSON.stringify(kubernetesScope("", "orders")), '{"namespace":"orders"}');
  assert.equal(helmPreview, "helm template my-app ./chart | tessera discover k8s --file -");
});

test("aliases find workload links without creating nodes or merging namespaces", () => {
  const all = kubernetesResults(result);
  assert.equal(all.namespaces, 2);
  assert.equal(all.nodes.length, 3);
  assert.equal(all.hasReferences, true);
  assert.equal(all.hasAliases, true);
  assert.deepEqual(serviceAliases(result.nodes[0]), ["cart-api"]);
  const byAlias = kubernetesResults(result, " CART-API ");
  assert.deepEqual(byAlias.nodes.map((node) => node.name), ["cart.blue", "cart.green"]);
  assert.equal(byAlias.edges.length, 2);
  const green = kubernetesResults(result, "green");
  assert.equal(green.nodes[0].config_map_refs, 1);
  assert.deepEqual(green.edges, [result.edges[1]]);
});

test("links are searchable by evidence and preserve endpoints", () => {
  assert.deepEqual(kubernetesResults(result, "catalog_host").edges, [result.edges[0]]);
  assert.deepEqual(kubernetesResults(result, "StatefulSet").edges, result.edges);
  assert.deepEqual(kubernetesResults(result, "nothing").edges, []);
});

test("a legacy or empty preview never invents a reference count", () => {
  const empty = kubernetesResults({ nodes: null, edges: null });
  assert.equal(empty.namespaces, 0);
  assert.equal(empty.hasReferences, false);
  assert.deepEqual(empty.edges, []);
  const unscoped = kubernetesResults({ nodes: [{ name: "app" }], edges: [] });
  assert.equal(unscoped.nodes.length, 1);
  assert.equal(unscoped.hasAliases, false);
  assert.equal(unscoped.hasReferences, false);
});

test("workstation imports target only the displayed server origin", () => {
  assert.equal(localKubernetesImport("https://example.org:9440/discovery?x=private"),
    "tessera discover k8s --context dev -n shop --import-local --server https://example.org:9440");
  assert.match(localKubernetesImport("http://[::1]:9440"), /--server http:\/\/\[::1\]:9440$/);
  assert.equal(localKubernetesImport("https://example.org;cmd"), undefined);
  assert.equal(localKubernetesImport("null"), undefined);
});
