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

export function pendingReviewsPath(serviceId: string) {
  return `/changesets?status=pending&participant_id=${encodeURIComponent(serviceId)}`;
}

export function reviewPath(id: string, consumerId?: string) {
  const path = `/changesets/${encodeURIComponent(id)}`;
  return consumerId ? path + "?consumer_id=" + encodeURIComponent(consumerId) : path;
}

export function participantReviewPath(change: ChangeSet, serviceId: string) {
  return reviewPath(change.id, change.status === "pending" && change.service_id !== serviceId ? serviceId : undefined);
}

export function participantLabel(changes: ChangeSet[], id: string) {
  for (const change of changes) {
    if (change.service_id === id) return change.service_name;
    const consumer = change.affected_services?.find((svc) => svc.service_id === id);
    if (consumer) return consumer.service_name;
  }
  return id;
}
