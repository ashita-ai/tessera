import type { QueryClient } from "@tanstack/react-query";

// A changed dependency affects both ends of an edge and may add reviewers
// to an already-open proposal. Invalidate every cached view of that impact.
export function invalidateDependencies(client: QueryClient) {
  return Promise.all(
    ["service", "topology", "drift", "stats", "blast-radius", "audit", "changeset"].map(
      (key) => client.invalidateQueries({ queryKey: [key] }),
    ),
  );
}

export function invalidateContracts(client: QueryClient) {
  return Promise.all([
    invalidateDependencies(client),
    client.invalidateQueries({ queryKey: ["changesets"] }),
    client.invalidateQueries({ queryKey: ["contracts"] }),
  ]);
}
