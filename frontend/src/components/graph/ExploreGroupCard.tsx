import { useState } from "react";
import { Link } from "react-router-dom";
import type { ExploreGroup } from "@/lib/explore";
import { getNodeColor, nodeKindLabel, normalizeNodeKind } from "@/lib/utils";
import { ArrowRightIcon } from "@/components/shared/Icons";
import { nodeIcons } from "./TopologyCanvas";

const previewSize = 4;

export function ExploreGroupCard({ group }: { group: ExploreGroup }) {
  const [expanded, setExpanded] = useState(false);
  const { title, rows } = group;
  const canExpand = rows.length > previewSize;
  const showAll = expanded && canExpand;
  return (
    <section aria-label={title} className="min-w-0 rounded-xl border border-line bg-bg-raised p-4">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-xs font-semibold uppercase tracking-wider text-t2">{title}</h2>
        {canExpand && (
          <button
            type="button"
            className="py-1 text-[11px] text-accent hover:underline"
            aria-expanded={showAll}
            onClick={() => setExpanded(!expanded)}
          >
            {showAll ? "Show fewer" : `Show all ${rows.length}`}
          </button>
        )}
      </div>
      <ul className="max-h-80 divide-y divide-line overflow-y-auto">
        {(showAll ? rows : rows.slice(0, previewSize)).map(({ node, path, detail }) => {
          const Icon = nodeIcons[normalizeNodeKind(node.kind)];
          return (
            <li key={node.id}>
              <Link to={path} className="group flex items-center gap-2 rounded py-2.5 text-xs focus-visible:-outline-offset-1">
                <span className="shrink-0" style={{ color: getNodeColor(node) }}>
                  <Icon className="h-3.5 w-3.5" />
                  <span className="sr-only">{nodeKindLabel(node.kind)} </span>
                </span>
                <span className="min-w-0 flex-1 font-mono text-t1 group-hover:text-accent [overflow-wrap:anywhere]">
                  {node.name}
                </span>
                {detail && <span className="shrink-0 text-[11px] tabular-nums text-t2">{detail}</span>}
                <ArrowRightIcon className="h-3 w-3 shrink-0 text-t3 group-hover:text-accent" />
              </Link>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
