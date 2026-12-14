import { useMemo, useState } from "react";
import type { ServiceGraph } from "@/lib/api";
import { normalizeNodeKind } from "@/lib/utils";
import { directNeighbors, filterLinks } from "./topologyLayout";

// The map, operation search and inspector must all see the same links.
export function useTopologyView(graph: ServiceGraph, selection?: string) {
  const [kind, setKind] = useState("all");
  const [source, setSource] = useState("all");
  const [focusId, setFocus] = useState<string>();
  const focus = selection && graph.nodes.some((node) => node.id === focusId) ? focusId : undefined;
  const { nodes, edges } = useMemo(() => {
    const filtered = filterLinks(graph, source);
    const eligible = filtered.nodes.filter((node) => kind === "all" || normalizeNodeKind(node.kind) === kind);
    const ids = new Set(eligible.map((node) => node.id));
    const links = filtered.edges.filter((edge) => ids.has(edge.consumer_id) && ids.has(edge.producer_id));
    if (!focus) return { nodes: eligible, edges: links };
    const visible = directNeighbors(focus, links);
    return {
      nodes: eligible.filter((node) => visible.has(node.id)),
      edges: links.filter((edge) => edge.consumer_id === focus || edge.producer_id === focus),
    };
  }, [graph, kind, source, focus]);

  const reset = () => {
    setKind("all");
    setSource("all");
    setFocus(undefined);
  };
  return { nodes, edges, kind, setKind, source, setSource, focus, setFocus, reset };
}
