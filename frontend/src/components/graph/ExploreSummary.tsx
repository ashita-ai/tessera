import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import type { ExploreSession } from "@/lib/api";
import { exploreCounts, initialScanQuery, missingLinksHint, type exploreNavigation } from "@/lib/explore";
import { reviewBase } from "@/lib/exploreReview";
import { ArrowRightIcon, FolderScanIcon, KubernetesIcon } from "@/components/shared/Icons";
import { ScanResults } from "@/components/discovery/ScanResults";
import { LoadError } from "@/components/shared/EmptyState";
import { Modal } from "@/components/shared/Modal";
import { hasScanResults } from "@/lib/scanReport";
import { ExploreTraces } from "./ExploreTraces";
import { ExploreReviewAction } from "./ExploreReview";

function InitialScanContent() {
  const { data, error, refetch, isFetchedAfterMount, isFetching } = useQuery(initialScanQuery);
  if (error && !isFetching) {
    return <LoadError resource="scan report" error={error} retry={() => void refetch()} />;
  }
  if (error || !isFetchedAfterMount || !data) {
    return <p role="status" className="text-sm text-t2">Loading scan report…</p>;
  }
  return hasScanResults(data) ? (
    <ScanResults result={data} />
  ) : (
    <p className="text-sm text-t2">No services or contracts found. Try the project root or add a tessera.yaml file.</p>
  );
}

function InitialScan() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        type="button"
        aria-haspopup="dialog"
        className="font-medium text-accent hover:underline"
        onClick={() => setOpen(true)}
      >
        View scan report
      </button>
      <Modal
        open={open}
        onClose={() => setOpen(false)}
        title="Initial scan report"
        subtitle="Captured when this map opened. Restart tessera explore to scan changed files."
        size="lg"
      >
        <InitialScanContent />
      </Modal>
    </>
  );
}

interface Props {
  session: ExploreSession;
  onWatch: (watching: boolean) => void;
  navigation?: ReturnType<typeof exploreNavigation>;
}

export function ExploreSummary({ session, navigation, onWatch }: Props) {
  const manifests = session.source === "kubernetes";
  const base = reviewBase(session);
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
          <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
            <p>Initial scan · {exploreCounts(session)}</p>
            {!manifests && <InitialScan />}
            {base && <ExploreReviewAction key={JSON.stringify([session.name, base])} project={session.name} base={base} />}
          </div>
        </div>
        {target && (
          <Link to={target.path} className="inline-flex max-w-full items-center gap-1.5 rounded-md border border-accent/30 bg-accent-dim px-3 py-1.5 font-medium text-accent hover:border-accent">
            <span className="min-w-0">
              {target.label}
              {target.operation && <code className="mt-0.5 block max-w-xs text-[11px] text-t2">{target.operation}</code>}
            </span>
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
      <ExploreTraces traffic={navigation?.traffic} manifests={manifests} onWatch={onWatch} />
    </section>
  );
}
