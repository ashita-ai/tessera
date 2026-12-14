import type { ChangeSet } from "./api";

export const reviewFilters = ["all", "pending", "published", "withdrawn"] as const;
export type ReviewFilter = (typeof reviewFilters)[number];

export function reviewFilter(value: string | null): ReviewFilter {
  return reviewFilters.find((status) => status === value) ?? "all";
}

export function reviewsForService(changes: ChangeSet[], serviceId: string) {
  return changes.filter((change) =>
    change.service_id === serviceId ||
    change.affected_services?.some((svc) => svc.service_id === serviceId),
  );
}
