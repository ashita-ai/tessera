import { useMemo } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { api } from "./api";
import type { ReviewFilter } from "./reviewSearch";

const pageSize = 100;

// Filter on the server so older pending reviews stay visible after a busy release.
export function useChangeSets(status: ReviewFilter, search = "") {
  const query = useInfiniteQuery({
    queryKey: ["changesets", status, search],
    initialPageParam: 0,
    queryFn: ({ pageParam }) => api.listChangeSets({
      status: status === "all" ? undefined : status,
      q: search || undefined,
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
