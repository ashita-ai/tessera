import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import type { ExploreSession, ServiceGraph } from "@/lib/api";
import { emptyScanHint, exploreCounts, initialScanQuery, missingLinksHint, type exploreNavigation } from "@/lib/explore";
import { reviewBase } from "@/lib/exploreReview";
import { ArrowRightIcon, FolderScanIcon, KubernetesIcon } from "@/components/shared/Icons";
import { ScanResults } from "@/components/discovery/ScanResults";
import { LoadError } from "@/components/shared/EmptyState";
import { Modal } from "@/components/shared/Modal";
import { hasScanResults } from "@/lib/scanReport";
import { ExploreTraces } from "./ExploreTraces";
import { ExploreReviewAction } from "./ExploreReview";

function WorkspaceInputs({ inputs = [] }: Pick<ExploreSession, "inputs">) {
  if (!inputs.length) return null;
  const compact = inputs.length <= 3 && inputs.join("").length <= 72;
  const names = (
    <ul
      aria-label="Workspace inputs"
      tabIndex={compact ? undefined : 0}
      className="flex max-h-36 flex-wrap gap-1 overflow-y-auto font-mono text-[11px] text-t1"
    >
      {inputs.map((name, index) => (
        <li key={index} className="min-w-0 rounded border border-line bg-bg px-1.5">{name}</li>
      ))}
    </ul>
  );
  return compact ? names : (
    <details className="min-w-0">
      <summary className="w-fit cursor-pointer py-1 font-medium text-accent">
        {inputs.length} workspace {inputs.length === 1 ? "input" : "inputs"}
      </summary>
      {names}
    </details>
  );
}

function InitialScanContent({ source }: Pick<ExploreSession, "source">) {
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
    <p className="text-sm text-t2">No services or contracts found. {emptyScanHint(source)}</p>
  );
}

export function InitialScan({ source, head }: { source: ExploreSession["source"]; head?: string }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        type="button"
        aria-haspopup="dialog"
        className="min-h-6 font-medium text-accent hover:underline"
        onClick={() => setOpen(true)}
      >
        View scan report
      </button>
      <Modal
        open={open}
        onClose={() => setOpen(false)}
        title="Initial scan report"
        subtitle={head ? `Git snapshot · Head ${head.slice(0, 12)}` :
          "Captured when this map opened. Restart tessera explore to scan changed files."}
        size="lg"
      >
        <InitialScanContent source={source} />
      </Modal>
    </>
  );
}

interface Props {
  session: ExploreSession;
  graph?: ServiceGraph;
  onWatch: (watching: boolean) => void;
  navigation?: ReturnType<typeof exploreNavigation>;
}

export function ExploreSummary({ session, navigation, onWatch, graph }: Props) {
  const manifests = session.source === "kubernetes";
  const workspace = session.source === "workspace";
  const base = reviewBase(session);
  const head = session.source === "repository" ? session.review_head : undefined;
  const Icon = manifests ? KubernetesIcon : FolderScanIcon;
  const target = navigation?.target;
  const warnings = session.warnings ?? [];
  return (
    <section aria-label="Local preview" className="space-y-1 rounded-xl border border-line bg-bg-raised px-5 py-4 text-xs leading-relaxed text-t2 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0 flex-[1_1_22rem]">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <h2 className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-lg font-semibold text-t1">
              <span className="inline-flex items-center gap-1.5 text-xs font-medium text-accent">
                <Icon className="h-4 w-4 shrink-0" />
                {workspace ? session.name : manifests ? "Kubernetes manifests" : head ? "Git snapshot" : "Local repository"}
              </span>
              {!workspace && <code className="min-w-0">{session.name}</code>}
              {head && <code title={head} className="select-all text-xs font-normal">Head {head.slice(0, 12)}</code>}
            </h2>
            {workspace && <WorkspaceInputs inputs={session.inputs} />}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
            <p>Initial scan · {exploreCounts(session)}</p>
            {!manifests && <InitialScan source={session.source} head={head} />}
          </div>
        </div>
        <div className="flex max-w-full flex-wrap items-center gap-3">
          {base && <ExploreReviewAction graph={graph} key={JSON.stringify([session.session_id, session.name, base, head])} project={session.name} base={base} head={head} />}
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
      </div>
      {!manifests && (
        <Link to="/contracts" className="!my-3 flex flex-wrap items-center justify-between gap-x-4 gap-y-1 rounded-lg border border-accent/30 bg-accent-dim px-3 py-2 hover:border-accent">
          <span className="inline-flex items-center gap-1.5 text-sm font-semibold text-accent">
            Explore contracts <ArrowRightIcon className="h-3.5 w-3.5" />
          </span>
          <span className="text-t1">
            {session.unmatched_routes
              ? <>{session.unmatched_routes} {session.unmatched_routes === 1 ? "route" : "routes"} outside OpenAPI · {session.called_unmatched_routes ?? 0} with callers in source</>
              : "Inspect API files and source routes"}
            {base && <span className="text-t2"> · Test a contract freeze</span>}
          </span>
        </Link>
      )}
      {head && base ? (
        <p>Review changes from base <code title={base}>{base.slice(0, 12)}</code>.
          {" "}Local file edits are excluded. Map edits stay in memory.</p>
      ) : workspace ? (
        <p>The map shows the initial scan. Trace code reads current files. Rerun <code>tessera explore</code> to refresh the map.</p>
      ) : (
        <p>Local preview. The map and edits stay in memory until Tessera stops. Your files stay unchanged.</p>
      )}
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
