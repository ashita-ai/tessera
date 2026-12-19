import { useState, type FormEvent } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, type DiscoverScanResult, type InfraDiscoveryResponse, type SyncReport } from "@/lib/api";
import { LanguageBadge, NodeKindBadge } from "@/components/shared/Badges";
import { Modal } from "@/components/shared/Modal";
import { useToast } from "@/components/shared/Toast";
import { invalidateContracts } from "@/lib/queryInvalidation";
import { hasScanResults, skipsPublication } from "@/lib/scanReport";
import { extractErrorMessage } from "@/lib/utils";

export function ScanGuidance({ result }: { result: DiscoverScanResult }) {
  const report = result.report;
  if (report?.changesets_created) {
    return (
      <Link to="/changesets?status=pending" className="block text-xs text-accent hover:underline">
        Review {report.changesets_created} new {report.changesets_created === 1 ? "ChangeSet" : "ChangeSets"} &rarr;
      </Link>
    );
  }
  if (report?.errors?.length || result.implementation_findings?.some(skipsPublication)) return null;
  if (!hasScanResults(result)) {
    return (
      <p role="status" className="text-xs leading-relaxed text-amber">
        No services or contracts found. Try a project root containing tessera.yaml, an API spec or a service manifest.
        You can also{" "}<Link to="/discovery#otlp" className="text-accent hover:underline">send a test trace</Link>.
      </p>
    );
  }
  return (
    <p role="status" className="text-xs leading-relaxed text-t2">
      {!result.imported ? (
        <>Preview only. Review the results below, then choose Scan &amp; Map to import.</>
      ) : !result.specs?.length ? (
        <>No server contracts detected. Open a mapped service in Nodes and choose Publish Contract to start checking changes.</>
      ) : !result.dependencies?.length ? (
        <>To find callers,{" "}
          <Link to="/discovery#otlp" className="text-accent hover:underline">connect traces</Link> or register dependencies.
        </>
      ) : (
        <>Use Nodes to open a service and verify its operations and callers.</>
      )}
    </p>
  );
}

export function ImportErrors({ report, collapsed }: { report?: SyncReport; collapsed?: boolean }) {
  if (!report?.errors?.length) return null;
  const messages = (
    <ul tabIndex={0} aria-label="Import errors" className="mt-1 max-h-40 list-inside list-disc overflow-auto break-words">
      {report.errors.map((message, index) => <li key={index}>{message}</li>)}
    </ul>
  );
  if (collapsed) {
    return (
      <details className="rounded-md bg-amber-dim px-3 py-2 text-xs text-amber">
        <summary className="cursor-pointer font-medium">
          <span role="alert">Import incomplete · {report.errors.length} {report.errors.length === 1 ? "error" : "errors"}</span>
        </summary>
        {messages}
      </details>
    );
  }
  return (
    <div role="alert" className="rounded-md border border-amber/30 bg-amber-dim p-3 text-xs text-amber">
      <p className="font-semibold">Import incomplete</p>
      {messages}
    </div>
  );
}

export function InfraResultPanel({
  result,
  emptyMessage,
}: {
  result: InfraDiscoveryResponse;
  emptyMessage: string;
}) {
  const nodes = result.nodes ?? [];
  const edges = result.edges ?? [];
  const warnings = result.warnings ?? [];

  return (
    <div className="space-y-3 rounded-lg border border-line bg-bg p-3.5">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line pb-2 font-mono text-[10.5px]">
        <span className="text-accent">
          {result.source} {result.imported ? "(imported)" : "(preview)"}
        </span>
        <span className="text-t3">
          {nodes.length} node(s) &middot; {edges.length} edge(s)
        </span>
      </div>

      <ImportErrors report={result.report} />
      {warnings.length > 0 && (
        <div className="space-y-1 rounded-md border border-amber/30 bg-amber-dim px-3 py-2 text-[11px] text-amber">
          {warnings.map((w, i) => (
            <p key={i}>{w}</p>
          ))}
        </div>
      )}

      {nodes.length === 0 ? (
        <p className="py-3 text-center text-xs text-t3">{emptyMessage}</p>
      ) : (
        <div className="max-h-56 space-y-1.5 overflow-y-auto pr-0.5">
          {nodes.map((node, i) => {
            const envCount = node.env_vars?.length ?? node.runtime_needs?.env_vars?.length ?? 0;
            const lang = node.language || node.runtime;
            return (
              <div
                key={`${node.name}-${i}`}
                className="rounded-md border border-line/70 bg-bg-raised px-2.5 py-2"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="font-mono text-xs font-semibold text-t1">{node.name}</span>
                    <NodeKindBadge kind={node.kind} />
                    {lang && <LanguageBadge language={lang} />}
                    {node.namespace && (
                      <span className="rounded border border-line bg-bg px-1.5 py-0.5 font-mono text-[9.5px] text-t3">
                        ns:{node.namespace}
                      </span>
                    )}
                  </div>
                  {envCount > 0 && (
                    <span className="font-mono text-[10px] text-t3">
                      {envCount} env var{envCount === 1 ? "" : "s"}
                    </span>
                  )}
                </div>
                {node.image && (
                  <p className="mt-0.5 truncate font-mono text-[10px] text-t3">{node.image}</p>
                )}
              </div>
            );
          })}
        </div>
      )}

      {edges.length > 0 && (
        <div>
          <p className="mb-1 font-mono text-[10px] uppercase tracking-wider text-t3">
            Inferred Connections ({edges.length})
          </p>
          <div className="max-h-32 space-y-1 overflow-y-auto font-mono text-[11px]">
            {edges.map((e, i) => {
              const note = e.evidence || e.reason;
              return (
                <div key={i} className="rounded bg-bg-raised px-2.5 py-1 text-t2">
                  <span className="text-t1">{e.consumer}</span> &rarr;{" "}
                  <span className="text-accent">{e.producer}</span>
                  {note && <span className="ml-2 text-[10px] text-t3">({note})</span>}
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}

export function RegisterRepoModal({
  open,
  onClose,
  teams,
}: {
  open: boolean;
  onClose: () => void;
  teams: Array<{ id: string; name: string }>;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const [name, setName] = useState("");
  const [gitUrl, setGitUrl] = useState("");
  const [branch, setBranch] = useState("main");
  const [teamId, setTeamId] = useState("");
  const [specPathsRaw, setSpecPathsRaw] = useState("");
  const [pollInterval, setPollInterval] = useState("300");
  const [syncEnabled, setSyncEnabled] = useState(true);
  const [syncNow, setSyncNow] = useState(true);

  const mut = useMutation({
    mutationFn: api.createRepo,
    onSuccess: (repo) => {
      qc.invalidateQueries({ queryKey: ["repos"] });
      qc.invalidateQueries({ queryKey: ["services"] });
      invalidateContracts(qc);
      if (repo.last_sync_error) {
        toast.error("Repository connected with sync errors", repo.last_sync_error);
      } else {
        toast.success("Repository connected", repo.name);
      }
      setName("");
      setGitUrl("");
      setTeamId("");
      setSpecPathsRaw("");
      onClose();
    },
    onError: (err) => toast.error("Failed to connect repo", extractErrorMessage(err)),
  });

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (!name.trim() || !gitUrl.trim()) return;
    const specPaths = specPathsRaw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    mut.mutate({
      name: name.trim(),
      git_url: gitUrl.trim(),
      default_branch: branch.trim() || "main",
      owner_team_id: teamId || undefined,
      spec_paths: specPaths.length ? specPaths : undefined,
      poll_interval_seconds: Number(pollInterval) || 300,
      sync_enabled: syncEnabled,
      sync_now: syncNow,
    });
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title="Connect Git Repository"
      subtitle="Plug in any Git repository or local git path — teams and YAML configs are optional."
      size="md"
    >
      <form onSubmit={handleSubmit} className="space-y-3.5">
        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Repository Name *
            </label>
            <input
              type="text"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="commerce-monorepo"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
              required
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Default Branch
            </label>
            <input
              type="text"
              value={branch}
              onChange={(e) => setBranch(e.target.value)}
              placeholder="main"
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            />
          </div>
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Git URL or Local Path *
          </label>
          <input
            type="text"
            value={gitUrl}
            onChange={(e) => setGitUrl(e.target.value)}
            placeholder="https://github.com/acme/commerce-platform.git"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            required
          />
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Owner Team (Optional)
            </label>
            <select
              value={teamId}
              onChange={(e) => setTeamId(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 text-xs text-t1"
            >
              <option value="">No team (infer from git / CODEOWNERS)</option>
              {teams.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name}
                </option>
              ))}
            </select>
          </div>
          <div>
            <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
              Poll Interval (seconds)
            </label>
            <input
              type="number"
              min={30}
              value={pollInterval}
              onChange={(e) => setPollInterval(e.target.value)}
              className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
            />
          </div>
        </div>

        <div>
          <label className="mb-1 block text-[11px] font-medium uppercase tracking-wider text-t3">
            Spec Paths (comma-separated, optional)
          </label>
          <input
            type="text"
            value={specPathsRaw}
            onChange={(e) => setSpecPathsRaw(e.target.value)}
            placeholder="api/openapi.yaml, proto/**/*.proto"
            className="w-full rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs text-t1"
          />
        </div>

        <div className="flex flex-wrap gap-4">
          <label className="flex items-center gap-2 text-xs text-t2">
            <input
              type="checkbox"
              checked={syncEnabled}
              onChange={(e) => setSyncEnabled(e.target.checked)}
            />
            Enable background polling sync
          </label>
          <label className="flex items-center gap-2 text-xs text-t2">
            <input
              type="checkbox"
              checked={syncNow}
              onChange={(e) => setSyncNow(e.target.checked)}
            />
            Run initial sync immediately
          </label>
        </div>

        <div className="flex justify-end gap-2 border-t border-line pt-3">
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-line px-3 py-1.5 text-xs text-t2 hover:bg-bg-hover"
          >
            Cancel
          </button>
          <button
            type="submit"
            disabled={mut.isPending}
            className="rounded-md bg-accent px-4 py-1.5 text-xs font-semibold text-bg disabled:opacity-50"
          >
            {mut.isPending ? "Connecting..." : "Connect Repository"}
          </button>
        </div>
      </form>
    </Modal>
  );
}
