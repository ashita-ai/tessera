import { useEffect, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, type ExploreReview, type ExploreSession, type ServiceGraph } from "@/lib/api";
import { initialScanQuery } from "@/lib/explore";
import { freezeMatchesSession, reviewBase } from "@/lib/exploreReview";
import { extractErrorMessage } from "@/lib/utils";
import { Comparison } from "@/components/graph/ExploreReview";
import { ContractInventory } from "@/components/graph/ContractInventory";
import { EmptyState, LoadError } from "@/components/shared/EmptyState";
import { Modal } from "@/components/shared/Modal";
import { GitBranchIcon } from "@/components/shared/Icons";

type FreezeResult = { status: "pending" } | { status: "failed"; message: string } | { status: "done"; data: ExploreReview };

function Freeze({ sessionId, base, head, graph }: { sessionId: string; base: string; head?: string; graph?: ServiceGraph }) {
  const [result, setResult] = useState<FreezeResult>();
  const [pinned, setPinned] = useState<string>();
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  const close = () => {
    request.current?.abort();
    request.current = null;
    setResult(undefined);
  };
  const run = async () => {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    setResult({ status: "pending" });
    try {
      const data = await api.exploreFreeze(controller.signal, sessionId);
      if (controller.signal.aborted) return;
      if (!freezeMatchesSession(data, base, head, pinned)) {
        throw new Error("Could not verify the freeze policy or Git comparison. Reload the map before checking again.");
      }
      setPinned(data.base_commit);
      setResult({ status: "done", data });
    } catch (error) {
      if (!controller.signal.aborted) setResult({ status: "failed", message: extractErrorMessage(error) });
    } finally {
      if (request.current === controller) request.current = null;
    }
  };

  const range = head ? `${base.slice(0, 12)} → ${head.slice(0, 12)}` :
    `${pinned?.slice(0, 12) ?? base} → tracked working tree`;
  return (
    <section className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-accent/30 bg-accent-dim p-4 text-xs leading-relaxed text-t2">
      <div className="min-w-0 flex-[1_1_24rem] space-y-1">
        <h2 className="flex flex-wrap items-center gap-x-3 font-semibold text-t1">
          <span className="text-sm">Contract freeze</span>
          <code className="font-normal text-accent">{range}</code>
        </h2>
        <p>Would this change break compatibility? Check for breaking API changes, missing HTTP routes and risky Go JSON edits. Compatible additions can pass.</p>
        <p>{head ? "Replay these commits without local edits." : "The first check pins the base commit for this session. Stage new files to include them."} This preview leaves CI unchanged.</p>
      </div>
      <button type="button" aria-haspopup="dialog" onClick={run}
        className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3 py-2 font-semibold text-bg hover:opacity-90">
        <GitBranchIcon className="h-4 w-4" />{head ? "Test contract freeze" : pinned ? "Check frozen baseline" : "Freeze baseline and check"}
      </button>
      <Modal open={!!result} onClose={close} size="xl" title="Contract freeze" subtitle={range}>
        <div className="space-y-3 text-xs leading-relaxed text-t2">
          {result && <Comparison state={{ ...result, routes: true }} graph={graph} base={base} head={head} check={run} historyAction={null} />}
        </div>
      </Modal>
    </section>
  );
}

function Catalog({ session }: { session: ExploreSession }) {
  const [params] = useSearchParams();
  const provider = params.get("service") || undefined;
  const scan = useQuery(initialScanQuery);
  const topology = useQuery({ queryKey: ["topology", ""], queryFn: () => api.topology() });
  const graph = topology.error ? undefined : topology.data;
  const base = reviewBase(session);
  const head = session.review_head;
  return (
    <div className="space-y-4 [overflow-wrap:anywhere]">
      <div>
        <p className="text-xs text-t2"><Link className="text-accent hover:underline" to="/">Overview</Link> / {session.name} {head && <code>· {head.slice(0,12)}</code>}</p>
        <h1 className="mt-1 text-xl font-semibold text-t1">Contract catalog</h1>
        <p className="mt-1 text-sm text-t2">The initial scan shows what providers describe and which routes callers use in source. A public API file may cover only part of a service.</p>
      </div>
      {base && session.session_id && <Freeze sessionId={session.session_id} key={JSON.stringify([session.session_id, session.name, base, head])} base={base} head={head} graph={graph} />}
      {provider && (
        <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-xs text-t2">
          <span>Provider · <code className="text-t1">{provider}</code></span>
          <Link className="py-1 font-medium text-accent hover:underline" to="/contracts">All providers</Link>
        </p>
      )}
      {scan.error ? <LoadError resource="contract catalog" error={scan.error} retry={() => void scan.refetch()} /> :
        scan.isFetchedAfterMount && scan.data ? (
          <ContractInventory scan={scan.data} graph={graph} provider={provider} watchable={!!base && !!session.session_id} />
        ) :
          <p role="status" className="text-sm text-t2">Loading contracts…</p>}
    </div>
  );
}

export function ContractsPage() {
  const health = useQuery({ queryKey: ["health"], queryFn: api.health });
  if (health.error) return <LoadError resource="local preview" error={health.error} retry={() => void health.refetch()} />;
  if (health.isPending) return <p role="status">Loading preview…</p>;
  const session = health.data.explore;
  if (!session || session.source === "kubernetes") {
    return <EmptyState title="Open a repository or workspace to browse scanned contracts"
      description="Run tessera explore with a project directory or API files. Published contracts are also available on each service."
      action={<Link className="text-sm text-accent" to="/services">View services</Link>} />;
  }
  return <Catalog key={session.session_id} session={session} />;
}
