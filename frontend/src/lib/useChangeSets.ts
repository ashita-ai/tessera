import { useMemo } from "react";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { reviewsForService, type ReviewFilter } from "./reviewSearch";

const pageSize = 100;

// Filter on the server so older pending reviews stay visible after a busy release.
export function useChangeSets(status: ReviewFilter, search = "", participant = "") {
  const query = useInfiniteQuery({
    queryKey: ["changesets", status, search, participant],
    initialPageParam: 0,
    queryFn: ({ pageParam }) => api.listChangeSets({
      status: status === "all" ? undefined : status,
      q: search || undefined,
      participant_id: participant || undefined,
      offset: pageParam,
      limit: pageSize + 1,
    }),
    getNextPageParam: (page, _pages, offset) =>
      page.changesets?.length > pageSize ? offset + pageSize : undefined,
    staleTime: 20_000,
    gcTime: search ? 30_000 : undefined,
  });

  const changesets = useMemo(() => {
    // New proposals can shift offsets between requests.
    const all = query.data?.pages.flatMap((page) => page.changesets?.slice(0, pageSize) ?? []) ?? [];
    return [...new Map(all.map((change) => [change.id, change])).values()];
  }, [query.data]);

  return { ...query, changesets };
}

// The sidebar already loads pending reviews. For long queues, fetch just
// enough participant matches to populate the preview and its "view all" link.
export function usePendingReviews(serviceId?: string) {
  const queue = useChangeSets("pending");
  const partial = queue.hasNextPage || queue.isError;
  const preview = useQuery({
    queryKey: ["changesets", "participant", serviceId],
    queryFn: () => api.listChangeSets({ status: "pending", participant_id: serviceId, limit: 4 }),
    enabled: !!serviceId && partial,
    staleTime: 20_000,
  });
  const matches = serviceId ? reviewsForService(queue.changesets, serviceId) : [];
  return {
    queue,
    reviews: partial ? preview.data?.changesets ?? matches : matches,
    partial,
    error: partial && preview.error,
  };
}
