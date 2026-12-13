import { Fragment, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { EmptyState, Skeleton } from "@/components/shared/EmptyState";
import { ChevronDownIcon, SearchIcon } from "@/components/shared/Icons";
import { cn, formatTimestamp } from "@/lib/utils";

const ENTITY_TYPES = ["", "service", "contract", "changeset", "dependency", "team", "repository", "api_key"];

export function AuditPage() {
  const [entityType, setEntityType] = useState("");
  const [actionFilter, setActionFilter] = useState("");
  const [expandedId, setExpandedId] = useState<string | null>(null);

  const { data, isLoading } = useQuery({
    queryKey: ["audit", entityType, actionFilter],
    queryFn: () =>
      api.listAudit({
        entity_type: entityType || undefined,
        action: actionFilter.trim() || undefined,
        limit: 150,
      }),
  });

  const events = data?.events ?? [];

  const uniqueActions = useMemo(() => {
    const s = new Set<string>();
    for (const ev of events) s.add(ev.action);
    return Array.from(s).sort();
  }, [events]);

  return (
    <div className="space-y-5 animate-enter">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold text-t1">Audit Log</h1>
          <p className="text-xs text-t3">
            Immutable append-only record of every contract publish, ChangeSet review, override, and discovery event.
          </p>
        </div>
        <span className="font-mono text-[11px] text-t3">{events.length} events shown</span>
      </div>

      {/* Filters */}
      <div className="flex flex-wrap items-center gap-2.5 rounded-xl border border-line bg-bg-raised p-3">
        <select
          value={entityType}
          onChange={(e) => setEntityType(e.target.value)}
          className="rounded-md border border-line bg-bg px-3 py-1.5 font-mono text-xs text-t1"
        >
          <option value="">All Entity Types</option>
          {ENTITY_TYPES.filter(Boolean).map((et) => (
            <option key={et} value={et}>
              {et}
            </option>
          ))}
        </select>

        <div className="relative min-w-[240px] flex-1">
          <SearchIcon className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-t3" />
          <input
            type="text"
            list="audit-actions"
            value={actionFilter}
            onChange={(e) => setActionFilter(e.target.value)}
            placeholder="Filter by action (e.g. contract.published, changeset.force_published)..."
            className="w-full rounded-md border border-line bg-bg py-1.5 pl-8 pr-3 font-mono text-xs text-t1 placeholder:text-t3"
          />
          <datalist id="audit-actions">
            {uniqueActions.map((a) => (
              <option key={a} value={a} />
            ))}
          </datalist>
        </div>

        {(entityType || actionFilter) && (
          <button
            type="button"
            onClick={() => {
              setEntityType("");
              setActionFilter("");
            }}
            className="rounded-md border border-line px-2.5 py-1.5 font-mono text-[11px] text-t2 hover:text-t1"
          >
            Reset
          </button>
        )}
      </div>

      {/* Audit Table */}
      {isLoading ? (
        <Skeleton className="h-64 w-full rounded-xl" />
      ) : events.length === 0 ? (
        <EmptyState
          title="No audit events match this filter"
          description="State transitions across services, contracts, and ChangeSets appear here automatically."
        />
      ) : (
        <div className="overflow-hidden rounded-xl border border-line bg-bg-raised">
          <div className="overflow-x-auto">
            <table className="w-full text-left font-mono text-xs">
              <thead>
                <tr className="border-b border-line bg-bg/60 text-[10px] uppercase tracking-wider text-t3">
                  <th className="w-8 px-3 py-3" />
                  <th className="px-4 py-3 font-medium">Timestamp</th>
                  <th className="px-4 py-3 font-medium">Action</th>
                  <th className="px-4 py-3 font-medium">Entity</th>
                  <th className="px-4 py-3 font-medium">Actor</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line/60">
                {events.map((ev) => {
                  const expanded = expandedId === ev.id;
                  const hasPayload = ev.payload && Object.keys(ev.payload).length > 0;
                  const isDanger =
                    ev.action.includes("force") ||
                    ev.action.includes("delete") ||
                    ev.action.includes("block");

                  return (
                    <Fragment key={ev.id}>
                      <tr
                        onClick={() => hasPayload && setExpandedId(expanded ? null : ev.id)}
                        className={cn(
                          "transition-colors hover:bg-bg-hover/50",
                          hasPayload && "cursor-pointer",
                        )}
                      >
                        <td className="px-3 py-2.5 text-t3">
                          {hasPayload && (
                            <ChevronDownIcon
                              className={cn(
                                "h-3.5 w-3.5 transition-transform",
                                !expanded && "-rotate-90",
                              )}
                            />
                          )}
                        </td>
                        <td className="whitespace-nowrap px-4 py-2.5 text-[11px] text-t3">
                          {formatTimestamp(ev.occurred_at)}
                        </td>
                        <td className="px-4 py-2.5">
                          <span
                            className={cn(
                              "rounded border px-1.5 py-0.5 text-[10.5px]",
                              isDanger
                                ? "border-red/30 bg-red-dim text-red"
                                : "border-accent/25 bg-accent-dim text-accent",
                            )}
                          >
                            {ev.action}
                          </span>
                        </td>
                        <td className="px-4 py-2.5 text-[11px] text-t2">
                          <span className="text-t3">{ev.entity_type}:</span>
                          {ev.entity_id.slice(0, 12)}
                        </td>
                        <td className="px-4 py-2.5 text-[11px] text-t2">
                          <span>{ev.actor || "system"}</span>
                          {ev.actor_type === "agent" && (
                            <span className="ml-1.5 rounded bg-accent-dim px-1 py-px text-[9.5px] text-accent">
                              agent
                            </span>
                          )}
                        </td>
                      </tr>
                      {expanded && hasPayload && (
                        <tr className="bg-bg">
                          <td colSpan={5} className="px-6 py-3">
                            <pre className="max-h-64 overflow-auto rounded-lg border border-line bg-bg-raised p-3 text-[11px] leading-relaxed text-t2">
                              {JSON.stringify(ev.payload, null, 2)}
                            </pre>
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </div>
  );
}
