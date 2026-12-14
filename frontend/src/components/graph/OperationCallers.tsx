import { useState } from "react";
import { Link } from "react-router-dom";
import type { ServiceDetailResponse } from "@/lib/api";
import { operationCallers } from "@/lib/relationships";
import { formatCompact } from "@/lib/utils";
import { SourceBadge } from "@/components/shared/Badges";

export function OperationCallers({ detail, operation, interfaceId }: {
  detail: ServiceDetailResponse;
  operation: string;
  interfaceId?: string;
}) {
  const [expanded, setExpanded] = useState(false);
  const names = new Map(detail.interfaces.filter((i) =>
    (!interfaceId || interfaceId === i.id) && i.active_contract?.operations?.some((op) => op.key === operation),
  ).map((i) => [i.id, i.name]));
  const callers = operationCallers(detail.downstream ?? [], operation, names, interfaceId);
  const limit = 4;
  const visible = [...callers].slice(0, expanded ? callers.size : limit);
  return (
    <section aria-label="Operation callers" className="mt-3 border-t border-line pt-3">
      <h3 className="text-xs font-semibold text-t1">Who depends on this operation?</h3>
      {!callers.size ? (
        <p className="mt-1">No matching callers found. Calls can be missing from the available code, declarations and traces.</p>
      ) : (
        <>
          <ul className="mt-1 divide-y divide-line/60">
            {visible.map(([id, rows]) => (
              <li key={id} className="grid gap-1 py-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,3fr)]">
                <span className="font-mono font-medium text-t1">{rows[0].peerName}</span>
                <div className="space-y-1">
                  {rows.map(({ dep, site, scope, allFields, peerName }) => (
                    <div key={dep.id} className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px]">
                      <SourceBadge source={dep.source} />
                      {dep.status === "unverified" && <span className="text-amber">Unverified</span>}
                      {scope && <span>{scope}</span>}
                      {!scope && detail.interfaces.length > 1 && <span>{dep.operation_key !== "*" && names.size === 1 && !interfaceId ? "One matching interface" : "Interface unspecified"}</span>}
                      {dep.operation_key === "*" && <span>All operations</span>}
                      {site && <code>{site}</code>}
                      {dep.source === "otlp" && <span>{formatCompact(dep.call_count)} observed {dep.call_count === 1 ? "call" : "calls"}</span>}
                      {allFields && <span>{allFields}</span>}
                      {!!dep.used_fields?.length && <span>Uses <code>{dep.used_fields.join(", ")}</code></span>}
                      <Link to={`/services/${encodeURIComponent(id)}?tab=dependencies`}
                        state={{ dependencyId: dep.id }}
                        aria-label={`Inspect ${dep.source} dependency from ${peerName} to ${detail.service.name}`}
                        className="ml-auto py-1 text-accent underline underline-offset-2">
                        Inspect link →
                      </Link>
                    </div>
                  ))}
                </div>
              </li>
            ))}
          </ul>
          {callers.size > limit && (
            <button type="button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}
              className="py-1 text-accent hover:underline">
              {expanded ? "Show fewer callers" : `Show all ${callers.size} callers`}
            </button>
          )}
        </>
      )}
    </section>
  );
}
