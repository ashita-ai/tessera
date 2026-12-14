import { ExploreTraces } from "./ExploreTraces";
import { Link } from "react-router-dom";
import type { ExploreSession } from "@/lib/api";
import { exploreCounts, missingLinksHint, type exploreNavigation } from "@/lib/explore";
import { ArrowRightIcon, FolderScanIcon, KubernetesIcon } from "@/components/shared/Icons";

interface Props {
  session: ExploreSession;
  onWatch: (watching: boolean) => void;
  navigation?: ReturnType<typeof exploreNavigation>;
}

export function ExploreSummary({ session, navigation, onWatch }: Props) {
  const manifests = session.source === "kubernetes";
  const Icon = manifests ? KubernetesIcon : FolderScanIcon;
  const target = navigation?.target;
  const warnings = session.warnings ?? [];
  return (
    <section aria-label="Local preview" className="space-y-2 rounded-xl border border-line-strong bg-bg-raised p-4 text-xs leading-relaxed text-t2 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <h2 className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm font-semibold text-t1">
            <span className="inline-flex items-center gap-1.5 text-xs font-medium text-accent">
              <Icon className="h-4 w-4 shrink-0" />
              {manifests ? "Kubernetes manifests" : "Local repository"}
            </span>
            <code className="min-w-0">{session.name}</code>
          </h2>
          <p className="mt-1">Initial scan · {exploreCounts(session)}</p>
        </div>
        {target && (
          <Link to={target.path} className="inline-flex max-w-full items-center gap-1.5 rounded-md border border-accent/30 bg-accent-dim px-3 py-1.5 font-medium text-accent hover:border-accent">
            <span className="min-w-0">{target.label}</span>
            <ArrowRightIcon className="h-3 w-3 shrink-0" />
          </Link>
        )}
      </div>
      <p>Local preview. The map and edits stay in memory until Tessera stops. Your files stay unchanged.</p>
      {target && !navigation.hasLinks && session.dependencies === 0 && (
        <p><span className="font-medium text-t1">No links inferred.</span> {missingLinksHint(session.source)}</p>
      )}
      {warnings.length === 1 && warnings[0].length <= 160 ? (
        <p className="text-amber">Scan warning · {warnings[0]}</p>
      ) : warnings.length > 0 && (
        <details className="text-amber">
          <summary className="cursor-pointer py-1 font-medium">
            {warnings.length} scan {warnings.length === 1 ? "warning" : "warnings"}
          </summary>
          <ul className="max-h-44 list-disc space-y-1 overflow-y-auto pl-5 text-t2" tabIndex={0} aria-label="Scan warnings">
            {warnings.map((warning, i) => <li key={i}>{warning}</li>)}
          </ul>
        </details>
      )}
      <ExploreTraces calls={navigation?.observedCalls} manifests={manifests} onWatch={onWatch} />
    </section>
  );
}
