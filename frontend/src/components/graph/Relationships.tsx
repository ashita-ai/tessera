import { useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, loadServiceCatalog, type ServiceDependency, type ServiceDetailResponse } from "@/lib/api";
import { invalidateDependencies } from "@/lib/queryInvalidation";
import { matchingRelationships, providerOperation, relationship, type Promote } from "@/lib/relationships";
import { extractErrorMessage, formatCompact, formatLatency } from "@/lib/utils";
import { SourceBadge } from "@/components/shared/Badges";
import { SearchIcon, TrashIcon } from "@/components/shared/Icons";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { ReleaseConditionModal } from "./ReleaseConditionModal";

export function Relationships({ detail, onRegister, onPromote, initialQuery = "", initialDependencyId }: {
  detail: ServiceDetailResponse;
  initialQuery?: string;
  initialDependencyId?: string;
  onRegister: (dep?: ServiceDependency) => void;
  onPromote?: Promote;
}) {
  const [query, setQuery] = useState(initialQuery);
  const [dependencyId, setDependencyId] = useState(initialDependencyId);
  const search = useRef<HTMLInputElement>(null);
  const [removal, setRemoval] = useState<{ dep: ServiceDependency; label: string } | null>(null);
  const [condition, setCondition] = useState<{ dep: ServiceDependency; label: string } | null>(null);
  // Older API responses omit peer names. Fetch the catalog only for those rows.
  const { data: catalog } = useQuery({
    queryKey: ["services"], queryFn: loadServiceCatalog,
    enabled: !!(detail.upstream?.some((d) => !d.producer_service_name) ||
      detail.downstream?.some((d) => !d.consumer_service_name)),
  });
  const qc = useQueryClient();
  const toast = useToast();
  const service = detail.service.name;
  const groups = useMemo(() => {
    const services = new Map(catalog?.services.map((s) => [s.id, s.name]));
    const interfaces = new Map(detail.interfaces.map((i) => [i.id, i.name]));
    return (["upstream", "downstream"] as const).map((direction) => ({
      direction,
      rows: (detail[direction] ?? []).map((dep) => relationship(dep, direction, services, interfaces)),
    }));
  }, [catalog, detail]);
  const matches = groups.map((group) => ({ ...group, visible: matchingRelationships(group.rows, query, dependencyId) }));
  const total = groups.reduce((sum, group) => sum + group.rows.length, 0);
  const count = matches.reduce((sum, group) => sum + group.visible.length, 0);

  const remove = useMutation({
    mutationFn: api.deleteDependency,
    onSuccess: () => {
      invalidateDependencies(qc);
      toast.success("Dependency removed");
    },
    onError: (err) => {
      if (err instanceof ApiError && (err.status === 409 || err.status === 404)) invalidateDependencies(qc);
      toast.error("Failed to remove dependency", extractErrorMessage(err));
    },
  });
  return (
    <div className="space-y-3">
      {dependencyId ? (
        <div className="flex flex-wrap items-center gap-3 text-xs text-t2">
          {count ? "Showing the selected dependency." : "The selected dependency is no longer available."}
          <button type="button" className="text-accent hover:underline" onClick={() => setDependencyId(undefined)}>
            Show all links
          </button>
        </div>
      ) : total > 0 && (
        <div className="flex flex-wrap items-center gap-3">
          <label className="relative w-full max-w-md">
            <span className="sr-only">Search dependencies and consumers by service, operation, interface, field, source or file</span>
            <SearchIcon className="pointer-events-none absolute left-2.5 top-2 h-3.5 w-3.5 text-t3" />
            <input ref={search} type="search" value={query} onChange={(event) => setQuery(event.target.value)}
              placeholder="Search services, operations, fields or files…"
              className="w-full rounded-md border border-line bg-bg-raised py-1.5 pl-8 pr-3 text-xs text-t1 placeholder:text-t3" />
          </label>
          <span role="status" className="font-mono text-[11px] text-t2">
            {count} of {total} {total === 1 ? "link" : "links"}
          </span>
          {query && (
            <button type="button" className="text-xs text-accent hover:underline"
              onClick={() => { setQuery(""); search.current?.focus(); }}>
              Clear search
            </button>
          )}
        </div>
      )}
      <div className="grid gap-5 lg:grid-cols-2">
        {matches.map(({ direction, visible, rows }) => {
          const upstream = direction === "upstream";
          if (dependencyId && !visible.length) return null;
          return (
            <section key={direction} className="min-w-0 rounded-xl border border-line bg-bg-raised p-4">
              <div className="mb-3 flex items-center justify-between gap-2">
                <div>
                  <h2 className="text-xs font-semibold uppercase tracking-wider text-t1">
                    {upstream ? "Upstream Dependencies" : "Downstream Consumers"}
                  </h2>
                  <p className="text-[11px] text-t2">
                    {upstream ? `What ${service} depends on` : `Services that depend on ${service}`}
                  </p>
                </div>
                {upstream && (
                  <button type="button" onClick={() => onRegister()}
                    className="shrink-0 rounded border border-line-strong bg-bg px-2 py-1 font-mono text-[11px] text-t2 hover:text-accent">
                    + Add<span className="sr-only"> dependency</span>
                  </button>
                )}
              </div>
              {!visible.length && (
                <p className="py-6 text-center text-xs text-t2">
                  {rows.length ? `No matching ${direction} links.` : upstream ? "No upstream dependencies recorded." : (
                    <>No downstream consumers recorded.{" "}
                      <Link to="/discovery#otlp" className="text-accent hover:underline">Connect traces</Link>{" "}
                      or register a dependency from the calling service.</>
                  )}
                </p>
              )}
              <ul className="divide-y divide-line/60">
                {visible.map(({ dep, peerId, peerName, operation, scope, site, allFields, promotion }) => {
                  const target = upstream && providerOperation(dep);
                  const pair = upstream ? `${service} → ${peerName}` : `${peerName} → ${service}`;
                  const label = [pair, operation, scope, dep.source].filter(Boolean).join(" · ");
                  return (
                    <li key={dep.id} className="space-y-1 py-3 text-[11px] text-t2 first:pt-0 last:pb-0">
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                        <Link to={`/services/${encodeURIComponent(peerId)}`}
                          className="font-mono text-xs font-semibold text-t1 hover:text-accent hover:underline">
                          {peerName}
                        </Link>
                        <SourceBadge source={dep.source} />
                        {promotion?.status === "covered" && (
                          <span className="text-accent">{promotion.message}</span>
                        )}
                        <div className="ml-auto flex items-center gap-1.5">
                          {upstream && dep.source === "declared" && (
                            <button type="button" aria-label={`Edit dependency ${label}`}
                              onClick={() => onRegister(dep)}
                              className="rounded border border-line px-2 py-1 text-xs hover:bg-bg-hover">
                              Edit
                            </button>
                          )}
                          {promotion?.status === "available" && (
                            <button type="button" aria-label={`Promote dependency ${label}`}
                              onClick={() => onPromote?.(promotion.request)} disabled={!onPromote}
                              className="rounded border border-accent/30 bg-accent-dim px-2 py-1 text-accent hover:bg-accent-mid disabled:opacity-50">
                              Promote
                            </button>
                          )}
                          <button type="button" aria-label={`Delete dependency ${label}`}
                            title={dep.release_condition ? "Remove the release condition first" : "Delete dependency"}
                            onClick={() => setRemoval({ dep, label })} disabled={remove.isPending || !!dep.release_condition}
                            className="rounded p-1.5 text-t3 hover:bg-red-dim hover:text-red disabled:opacity-40">
                            <TrashIcon className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </div>
                      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-accent">
                        <code>{operation}</code>
                        {target && (
                          <Link {...target} aria-label={`Find operation ${operation} on ${peerName}`}
                            className="py-1 font-medium underline underline-offset-2">
                            Find operation →
                          </Link>
                        )}
                      </div>
                      {scope && <p>{dep.interface_id && "Interface · "}<code>{scope}</code>{allFields && ` · ${allFields}`}</p>}
                      {promotion?.status === "blocked" && (
                        <p className="text-amber">Cannot promote · {promotion.message}</p>
                      )}
                      {site && <p>{dep.operation_key === "*" ? "Source" : "Call site"} · <code>{site}</code></p>}
                      {dep.source === "declared" && dep.interface_id && dep.operation_key !== "*" && (
                        <div className="flex flex-wrap items-center gap-2">
                          {dep.release_condition && (
                            <span className="text-amber">
                              Requires approval on {dep.release_condition.trigger.endsWith("interface_change") ? "interface" : "operation"} changes
                              {dep.release_condition.verification_key && (
                                <span className="block break-all">
                                  Signed check · {dep.release_condition.verification_key}<br />
                                  Manage with the CLI using condition ID {dep.release_condition.id}
                                </span>
                              )}
                            </span>
                          )}
                          {upstream && dep.updated_at && !dep.release_condition?.verification_key && (
                            <button type="button" className="py-1 font-medium text-accent underline underline-offset-2"
                              onClick={() => setCondition({ dep, label })}>
                              {dep.release_condition ? "Edit release condition" : "Set release condition"}
                            </button>
                          )}
                        </div>
                      )}
                      {!!dep.used_fields?.length && (
                        <div className="flex flex-wrap items-center gap-1">
                          Used fields
                          {dep.used_fields.map((field) => (
                            <code key={field} className="rounded bg-bg-surface px-1.5 py-0.5">{field}</code>
                          ))}
                        </div>
                      )}
                      {dep.call_count > 0 && (
                        <p className="font-mono">
                          {formatCompact(dep.call_count)} observed {dep.call_count === 1 ? "call" : "calls"}
                          {dep.latency_p99_ms > 0 && <> · p99 {formatLatency(dep.latency_p99_ms)}</>}
                        </p>
                      )}
                    </li>
                  );
                })}
              </ul>
            </section>
          );
        })}
      </div>
      {condition && <ReleaseConditionModal {...condition} onClose={() => setCondition(null)} />}
      {removal && (
        <Modal open onClose={() => setRemoval(null)} size="sm" title="Delete dependency?" subtitle={removal.label}>
          {!!removal.dep.used_fields?.length && (
            <p className="mb-2 break-words text-xs text-t2">Used fields · <code>{removal.dep.used_fields.join(", ")}</code></p>
          )}
          <p className="text-xs text-t2">Removing this link can change which consumers are included in future reviews.</p>
          <div className="mt-4 flex justify-end gap-2 text-xs">
            <button type="button" className="rounded border border-line px-3 py-2 text-t1" onClick={() => setRemoval(null)}>
              Cancel
            </button>
            <button type="button" className="rounded bg-red-dim px-3 py-2 text-red" onClick={() => {
              remove.mutate(removal.dep);
              setRemoval(null);
            }}>
              Delete dependency
            </button>
          </div>
        </Modal>
      )}
    </div>
  );
}
