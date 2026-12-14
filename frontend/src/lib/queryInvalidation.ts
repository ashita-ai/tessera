import type { Query, QueryClient } from "@tanstack/react-query";

// React Query already checks visibility, freshness and active observers.
// Leave open forms alone and avoid replaying a long paginated history on focus.
export function refreshOnReturn(query: Query) {
  if (document.querySelector('[aria-modal="true"]')) return false;
  const data = query.state.data;
  return !(data && typeof data === "object" && "pages" in data &&
    Array.isArray(data.pages) && data.pages.length > 1);
}

export function refreshView(client: QueryClient) {
  return client.refetchQueries({ type: "active" }, { cancelRefetch: false, throwOnError: true });
}

// A changed dependency affects both ends of an edge and may add reviewers
// to an already-open proposal. Invalidate every cached view of that impact.
const dependencyViews = ["service", "topology", "drift", "stats", "blast-radius", "audit", "changeset"];
const contractViews = [...dependencyViews, "changesets", "contracts"];

export function invalidateDependencies(client: QueryClient) {
  return client.invalidateQueries({ predicate: (q) => dependencyViews.includes(String(q.queryKey[0])) });
}

export function invalidateContracts(client: QueryClient, currentReviewId?: string) {
  return client.invalidateQueries({
    predicate: ({ queryKey: [view, id] }) =>
      contractViews.includes(String(view)) && !(currentReviewId && view === "changeset" && id === currentReviewId),
  }, { cancelRefetch: !currentReviewId });
}
