import type { GraphEdge, GraphNode, NodeKind, Protocol } from "./api.ts";

export interface PeerLinkSummary {
  serviceId: string;
  serviceName: string;
  operationCount: number;
  operations: string[];
  callSites: string[];
  crossRepo: boolean;
  observedCalls: number;
  sources: string[];
}

export interface NodeImpactSummary {
  node: GraphNode;
  consumers: PeerLinkSummary[];
  dependencies: PeerLinkSummary[];
  consumerCount: number;
  dependencyCount: number;
  incomingOpCount: number;
  exposedOpCount: number;
  workflowCount: number;
  topicCount: number;
}

export interface TopologyImpactSummary {
  hasRuntimeTraffic: boolean;
  serviceCount: number;
  infraCount: number;
  exactOpLinks: number;
  wildcardLinks: number;
  crossRepoEdges: number;
  totalExposedOps: number;
  publishedContractServices: number;
  inferredSurfaceServices: number;
  totalWorkflows: number;
  totalTopics: number;
  topImpactedServices: NodeImpactSummary[];
}

export interface ExposedSurfaceSummary {
  protocols: Protocol[];
  workflowCount: number;
  topicCount: number;
  codeRouteCount: number;
  totalExposedOps: number;
  label: string;
}

function normalizeKind(kind?: string): NodeKind {
  switch ((kind || "").toLowerCase()) {
    case "database":
      return "database";
    case "queue":
      return "queue";
    case "external":
      return "external";
    default:
      return "service";
  }
}

function formatProtocolName(protocol: string): string {
  switch (protocol.toLowerCase()) {
    case "openapi":
      return "OpenAPI";
    case "grpc":
      return "gRPC";
    case "graphql":
      return "GraphQL";
    case "asyncapi":
      return "AsyncAPI";
    case "json_schema":
      return "JSON Schema";
    default:
      return protocol;
  }
}

function pluralize(count: number, singular: string, plural = `${singular}s`): string {
  return `${count} ${count === 1 ? singular : plural}`;
}

interface MutablePeerLink {
  serviceId: string;
  serviceName: string;
  exactOps: Set<string>;
  hasWildcard: boolean;
  callSites: Set<string>;
  crossRepo: boolean;
  observedCalls: number;
  sources: Set<string>;
}

function finalizePeerLinks(map: Map<string, MutablePeerLink>): PeerLinkSummary[] {
  return Array.from(map.values())
    .map((entry): PeerLinkSummary => {
      const exact = Array.from(entry.exactOps).sort((a, b) => a.localeCompare(b));
      const operations = exact.length > 0 ? exact : entry.hasWildcard ? ["*"] : [];
      return {
        serviceId: entry.serviceId,
        serviceName: entry.serviceName,
        operationCount: exact.length,
        operations,
        callSites: Array.from(entry.callSites).sort((a, b) => a.localeCompare(b)),
        crossRepo: entry.crossRepo,
        observedCalls: entry.observedCalls,
        sources: Array.from(entry.sources).sort((a, b) => a.localeCompare(b)),
      };
    })
    .sort((a, b) => {
      if (b.operationCount !== a.operationCount) return b.operationCount - a.operationCount;
      if (b.observedCalls !== a.observedCalls) return b.observedCalls - a.observedCalls;
      return a.serviceName.localeCompare(b.serviceName);
    });
}

export function compareNodeImpact(
  a: { consumerCount: number; incomingOpCount: number; exposedOpCount: number; name: string; isService?: boolean },
  b: { consumerCount: number; incomingOpCount: number; exposedOpCount: number; name: string; isService?: boolean },
): number {
  if (a.isService !== undefined && b.isService !== undefined && a.isService !== b.isService) {
    return a.isService ? -1 : 1;
  }
  if (b.consumerCount !== a.consumerCount) return b.consumerCount - a.consumerCount;
  if (b.incomingOpCount !== a.incomingOpCount) return b.incomingOpCount - a.incomingOpCount;
  if (b.exposedOpCount !== a.exposedOpCount) return b.exposedOpCount - a.exposedOpCount;
  return a.name.localeCompare(b.name);
}

/**
 * Computes per-node downstream consumer and upstream dependency impact metrics directly from
 * topology nodes and edges so the UI works even when optional backend counters are absent.
 */
export function buildNodeImpactIndex(
  nodes: readonly GraphNode[],
  edges: readonly GraphEdge[],
): Map<string, NodeImpactSummary> {
  const nodeById = new Map<string, GraphNode>();
  const consumersByProducer = new Map<string, Map<string, MutablePeerLink>>();
  const depsByConsumer = new Map<string, Map<string, MutablePeerLink>>();
  const incomingOpsByProducer = new Map<string, number>();

  for (const node of nodes) {
    nodeById.set(node.id, node);
    consumersByProducer.set(node.id, new Map());
    depsByConsumer.set(node.id, new Map());
    incomingOpsByProducer.set(node.id, 0);
  }

  for (const edge of edges) {
    if (!edge.consumer_id || !edge.producer_id || edge.consumer_id === edge.producer_id) {
      continue;
    }

    const consumerName = edge.consumer_name || nodeById.get(edge.consumer_id)?.name || edge.consumer_id;
    const producerName = edge.producer_name || nodeById.get(edge.producer_id)?.name || edge.producer_id;

    const addEdgeToBucket = (
      bucket: Map<string, MutablePeerLink> | undefined,
      peerId: string,
      peerName: string,
    ) => {
      if (!bucket) return;
      let entry = bucket.get(peerId);
      if (!entry) {
        entry = {
          serviceId: peerId,
          serviceName: peerName,
          exactOps: new Set(),
          hasWildcard: false,
          callSites: new Set(),
          crossRepo: false,
          observedCalls: 0,
          sources: new Set(),
        };
        bucket.set(peerId, entry);
      }
      entry.crossRepo = entry.crossRepo || Boolean(edge.cross_repo);
      entry.observedCalls += edge.total_calls ?? 0;
      for (const src of edge.sources ?? []) {
        if (src) entry.sources.add(src);
      }
      const ops = edge.operations ?? [];
      if (ops.length === 0) {
        entry.hasWildcard = true;
      }
      for (const op of ops) {
        if (op.source) entry.sources.add(op.source);
        if (op.call_site) entry.callSites.add(op.call_site);
        if (op.operation_key && op.operation_key !== "*") {
          entry.exactOps.add(op.operation_key);
        } else {
          entry.hasWildcard = true;
        }
      }
    };

    addEdgeToBucket(consumersByProducer.get(edge.producer_id), edge.consumer_id, consumerName);
    addEdgeToBucket(depsByConsumer.get(edge.consumer_id), edge.producer_id, producerName);

    if (incomingOpsByProducer.has(edge.producer_id)) {
      let exactCount = 0;
      for (const op of edge.operations ?? []) {
        if (op.operation_key && op.operation_key !== "*") {
          exactCount += 1;
        }
      }
      incomingOpsByProducer.set(
        edge.producer_id,
        (incomingOpsByProducer.get(edge.producer_id) ?? 0) + exactCount,
      );
    }
  }

  const index = new Map<string, NodeImpactSummary>();
  for (const node of nodes) {
    const consumers = finalizePeerLinks(consumersByProducer.get(node.id) ?? new Map());
    const dependencies = finalizePeerLinks(depsByConsumer.get(node.id) ?? new Map());
    const edgeIncoming = incomingOpsByProducer.get(node.id) ?? 0;
    const exposedOpCount = Math.max(node.operation_count ?? 0, node.exposed_route_count ?? 0);

    index.set(node.id, {
      node,
      consumers,
      dependencies,
      consumerCount: Math.max(consumers.length, node.consumer_count ?? 0),
      dependencyCount: Math.max(dependencies.length, node.dependency_count ?? 0),
      incomingOpCount: Math.max(edgeIncoming, node.incoming_op_count ?? 0),
      exposedOpCount,
      workflowCount: node.workflow_count ?? 0,
      topicCount: node.topic_count ?? 0,
    });
  }

  return index;
}

/**
 * Aggregates high-level static and runtime topology impact metrics for overview cards and panels.
 */
export function summarizeTopologyImpact(
  nodes: readonly GraphNode[],
  edges: readonly GraphEdge[],
): TopologyImpactSummary {
  const index = buildNodeImpactIndex(nodes, edges);

  let hasRuntimeTraffic = false;
  let serviceCount = 0;
  let infraCount = 0;
  let totalExposedOps = 0;
  let publishedContractServices = 0;
  let inferredSurfaceServices = 0;
  let totalWorkflows = 0;
  let totalTopics = 0;

  for (const node of nodes) {
    if ((node.observed_calls ?? 0) > 0) {
      hasRuntimeTraffic = true;
    }
    if (normalizeKind(node.kind) === "service") {
      serviceCount += 1;
    } else {
      infraCount += 1;
    }
    const impact = index.get(node.id)!;
    totalExposedOps += impact.exposedOpCount;
    totalWorkflows += impact.workflowCount;
    totalTopics += impact.topicCount;

    const hasPublished = (node.interface_count ?? 0) > 0 || (node.protocols?.length ?? 0) > 0;
    if (hasPublished) {
      publishedContractServices += 1;
    } else if (
      (node.exposed_route_count ?? 0) > 0 ||
      impact.workflowCount > 0 ||
      impact.topicCount > 0
    ) {
      inferredSurfaceServices += 1;
    }
  }

  let exactOpLinks = 0;
  let wildcardLinks = 0;
  let crossRepoEdges = 0;

  for (const edge of edges) {
    if ((edge.total_calls ?? 0) > 0) {
      hasRuntimeTraffic = true;
    }
    if (!edge.consumer_id || !edge.producer_id || edge.consumer_id === edge.producer_id) {
      continue;
    }
    if (edge.cross_repo) {
      crossRepoEdges += 1;
    }
    const ops = edge.operations ?? [];
    if (ops.length === 0) {
      wildcardLinks += 1;
      continue;
    }
    for (const op of ops) {
      if (op.operation_key && op.operation_key !== "*") {
        exactOpLinks += 1;
      } else {
        wildcardLinks += 1;
      }
    }
  }

  const impactedAll = Array.from(index.values()).filter((item) => item.consumerCount > 0);
  const impactedServices = impactedAll.filter((item) => normalizeKind(item.node.kind) === "service");
  const topImpactedServices = (impactedServices.length > 0 ? impactedServices : impactedAll)
    .sort((a, b) =>
      compareNodeImpact(
        {
          consumerCount: a.consumerCount,
          incomingOpCount: a.incomingOpCount,
          exposedOpCount: a.exposedOpCount,
          name: a.node.name,
        },
        {
          consumerCount: b.consumerCount,
          incomingOpCount: b.incomingOpCount,
          exposedOpCount: b.exposedOpCount,
          name: b.node.name,
        },
      ),
    );

  return {
    hasRuntimeTraffic,
    serviceCount,
    infraCount,
    exactOpLinks,
    wildcardLinks,
    crossRepoEdges,
    totalExposedOps,
    publishedContractServices,
    inferredSurfaceServices,
    totalWorkflows,
    totalTopics,
    topImpactedServices,
  };
}

/**
 * Classifies a node's exposed protocols, workflows, topics, and code routes into a structured
 * summary and clean display label instead of misleading "no contracts" text.
 */
export function describeExposedSurface(
  node?: Partial<
    Pick<
      GraphNode,
      "kind" | "protocols" | "operation_count" | "exposed_route_count" | "workflow_count" | "topic_count"
    >
  >,
  exposedRoutes?: readonly string[],
): ExposedSurfaceSummary {
  const protocols = node?.protocols ?? [];
  const routes = exposedRoutes ?? [];
  let routeWorkflows = 0;
  let routeTopics = 0;
  for (const route of routes) {
    if (route.startsWith("WORKFLOW ") || route.startsWith("ACTIVITY ")) {
      routeWorkflows += 1;
    } else if (route.startsWith("TOPIC ") || route.startsWith("QUEUE ")) {
      routeTopics += 1;
    }
  }

  const workflowCount = Math.max(node?.workflow_count ?? 0, routeWorkflows);
  const topicCount = Math.max(node?.topic_count ?? 0, routeTopics);
  const totalRoutes = Math.max(node?.exposed_route_count ?? 0, routes.length);
  const codeRouteCount = Math.max(0, totalRoutes - workflowCount - topicCount);
  const totalExposedOps = Math.max(node?.operation_count ?? 0, totalRoutes);

  const parts: string[] = [];
  for (const protocol of protocols) {
    parts.push(formatProtocolName(protocol));
  }
  if (workflowCount > 0) {
    parts.push(pluralize(workflowCount, "workflow"));
  }
  if (topicCount > 0) {
    parts.push(pluralize(topicCount, "topic"));
  }
  if (codeRouteCount > 0 && protocols.length === 0) {
    parts.push(pluralize(codeRouteCount, "code route"));
  }

  const kind = normalizeKind(node?.kind);
  const label = parts.length > 0 ? parts.join(" · ") : kind === "service" ? "no contracts" : kind;

  return {
    protocols,
    workflowCount,
    topicCount,
    codeRouteCount,
    totalExposedOps,
    label,
  };
}

export function formatExposedLabel(
  node?: Partial<
    Pick<
      GraphNode,
      "kind" | "protocols" | "operation_count" | "exposed_route_count" | "workflow_count" | "topic_count"
    >
  >,
  exposedRoutes?: readonly string[],
): string {
  return describeExposedSurface(node, exposedRoutes).label;
}
