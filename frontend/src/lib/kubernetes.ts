import type { InfraDiscoveryNode, InfraDiscoveryResponse } from "./api";

export const helmPreview = "helm template my-app ./chart | tessera discover k8s --file -";

// Use example names. The server's context can refer to a different
// cluster on the user's workstation, and free-form inputs are not shell code.
export function localKubernetesImport(origin: string) {
  if (!URL.canParse(origin)) return undefined;
  const server = new URL(origin).origin;
  if (!/^https?:\/\/(?:[a-z0-9._-]+|\[[a-f0-9:]+\])(?::\d+)?$/i.test(server)) return undefined;
  return `tessera discover k8s --context dev -n shop --import-local --server ${server}`;
}

export function kubernetesScope(context: string, namespace: string) {
  return {
    context: context.trim() || undefined,
    namespace: namespace.trim() || undefined,
  };
}

export function serviceAliases(node: InfraDiscoveryNode) {
  return [...new Set(node.service_aliases?.filter(Boolean))];
}

export function kubernetesResults(result: InfraDiscoveryResponse, query = "") {
  const nodes = result.nodes ?? [];
  const links = result.edges ?? [];
  const term = query.toLowerCase().trim();
  const matches = (...labels: (string | undefined)[]) =>
    !term || labels.some((label) => label?.toLowerCase().includes(term));

  // Preserve the server's workload identities across namespaces. An alias
  // points to a canonical node and should also find links to that node.
  const visible = nodes.filter((node) => matches(
    node.name, node.namespace, node.workload_kind, node.kind, node.image, ...serviceAliases(node),
  ));
  const names = new Set(visible.map((node) => node.name));
  const edges = links.filter((edge) =>
    names.has(edge.consumer) || names.has(edge.producer) ||
    matches(edge.consumer, edge.producer, edge.evidence, edge.reason, edge.source, edge.operation_key, edge.operation),
  );

  return {
    nodes: visible,
    edges,
    namespaces: new Set(nodes.map((node) => node.namespace).filter(Boolean)).size,
    hasAliases: nodes.some((node) => node.service_aliases?.length),
    hasReferences: nodes.some((node) => node.secret_refs || node.config_map_refs),
  };
}
