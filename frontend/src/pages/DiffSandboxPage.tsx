import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { api, type CompatibilityMode } from "@/lib/api";
import { PROTOCOL_SAMPLES } from "@/lib/samples";
import { DiffChangeList } from "@/components/diff/DiffViewer";
import { ProtocolBadge } from "@/components/shared/Badges";
import { cn, extractErrorMessage } from "@/lib/utils";

type SandboxProtocol = "openapi" | "grpc" | "graphql";

export function DiffSandboxPage() {
  const [protocol, setProtocol] = useState<SandboxProtocol>("grpc");
  const [compatMode, setCompatMode] = useState<CompatibilityMode>("backward");
  const [drafts, setDrafts] = useState(PROTOCOL_SAMPLES);
  const { oldSpec, newSpec } = drafts[protocol];
  const edit = (field: "oldSpec" | "newSpec", value: string) => {
    setDrafts((prev) => ({ ...prev, [protocol]: { ...prev[protocol], [field]: value } }));
  };
  const input = { protocol, old_spec: oldSpec, new_spec: newSpec, compatibility_mode: compatMode };
  const diffMut = useMutation({ mutationFn: api.diffSpecs });
  const current = diffMut.variables;
  const matches = current?.protocol === protocol && current.old_spec === oldSpec
    && current.new_spec === newSpec && current.compatibility_mode === compatMode;
  const result = matches ? diffMut.data : undefined;

  return (
    <div className="space-y-5 animate-enter">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-lg font-semibold text-t1">Interactive Diff Sandbox</h1>
          <p className="text-xs text-t3">
            Run Tessera&apos;s native Go protocol engines (OpenAPI 3.x, Protobuf wire-level AST, GraphQL SDL) side by side.
          </p>
        </div>

        <button
          type="button"
          disabled={!oldSpec.trim() || !newSpec.trim() || diffMut.isPending}
          onClick={() => diffMut.mutate(input)}
          className="rounded-md bg-accent px-4 py-2 text-xs font-semibold text-bg transition-opacity hover:opacity-90 disabled:opacity-50"
        >
          {diffMut.isPending ? "Analyzing Diff..." : "Run Protocol Diff"}
        </button>
      </div>

      {/* Protocol & Compat Controls + Load Example Buttons */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-line bg-bg-raised p-3.5">
        <div className="flex flex-wrap items-center gap-3">
          <div className="flex items-center rounded-lg border border-line bg-bg p-0.5">
            {(
              [
                { id: "openapi", label: "OpenAPI 3.x" },
                { id: "grpc", label: "gRPC .proto" },
                { id: "graphql", label: "GraphQL SDL" },
              ] as const
            ).map((p) => (
              <button
                key={p.id}
                type="button"
                onClick={() => setProtocol(p.id)}
                className={cn(
                  "rounded-md px-3 py-1.5 font-mono text-[11px] font-medium transition-colors",
                  protocol === p.id
                    ? "bg-accent-dim text-accent"
                    : "text-t3 hover:text-t2",
                )}
              >
                {p.label}
              </button>
            ))}
          </div>

          <div className="flex items-center gap-2">
            <span className="font-mono text-[10.5px] uppercase tracking-wider text-t3">
              Compat
            </span>
            <select
              value={compatMode}
              onChange={(e) => setCompatMode(e.target.value as CompatibilityMode)}
              className="rounded-md border border-line bg-bg px-2.5 py-1.5 font-mono text-xs text-t1"
            >
              <option value="backward">backward</option>
              <option value="forward">forward</option>
              <option value="full">full</option>
              <option value="none">none</option>
            </select>
          </div>
        </div>

        <button
          type="button"
          onClick={() => setDrafts((prev) => ({ ...prev, [protocol]: PROTOCOL_SAMPLES[protocol] }))}
          className="rounded-md border border-line bg-bg px-2 py-1 font-mono text-[10.5px] text-t2 hover:text-accent"
        >
          Restore {PROTOCOL_SAMPLES[protocol].label} example
        </button>
      </div>

      {/* Side-by-side Spec Editors */}
      <div className="grid gap-4 lg:grid-cols-2">
        <div className="overflow-hidden rounded-xl border border-line bg-bg-raised">
          <div className="flex items-center justify-between border-b border-line px-4 py-2.5">
            <span className="font-mono text-[11px] font-medium uppercase tracking-wider text-t2">
              Current Spec (Old)
            </span>
            <ProtocolBadge protocol={protocol} />
          </div>
          <textarea
            rows={16}
            value={oldSpec}
            aria-label="Current specification"
            onChange={(e) => edit("oldSpec", e.target.value)}
            spellCheck={false}
            className="w-full resize-y bg-bg p-4 font-mono text-[11.5px] leading-relaxed text-t2 focus:outline-none"
          />
        </div>

        <div className="overflow-hidden rounded-xl border border-line bg-bg-raised">
          <div className="flex items-center justify-between border-b border-line px-4 py-2.5">
            <span className="font-mono text-[11px] font-medium uppercase tracking-wider text-accent">
              Proposed Spec (New)
            </span>
            <ProtocolBadge protocol={protocol} />
          </div>
          <textarea
            rows={16}
            value={newSpec}
            aria-label="Proposed specification"
            onChange={(e) => edit("newSpec", e.target.value)}
            spellCheck={false}
            className="w-full resize-y bg-bg p-4 font-mono text-[11.5px] leading-relaxed text-t1 focus:outline-none"
          />
        </div>
      </div>

      {matches && diffMut.error && (
        <p role="alert" className="break-words rounded-lg border border-red/35 bg-red-dim p-3 text-xs text-red">
          {extractErrorMessage(diffMut.error)}
        </p>
      )}
      {/* Live Diff Output */}
      {result && (
        <div className="space-y-3 rounded-xl border border-line bg-bg-raised p-4 animate-enter">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-2.5">
              <span
                className={cn(
                  "rounded-md border px-2.5 py-1 font-mono text-[11px] font-semibold uppercase",
                  result.is_breaking
                    ? "border-red/35 bg-red-dim text-red"
                    : "border-green/35 bg-green/10 text-green",
                )}
              >
                {compatMode === "none" ? "Checks disabled" : result.is_breaking ? "Breaking Change" : "Compatible Change"}
              </span>
              <span className="rounded border border-line bg-bg px-2 py-1 font-mono text-[11px] uppercase text-t2">
                semver: {result.change_type}
              </span>
              <span className="text-xs text-t2">{result.summary}</span>
            </div>

            <div className="flex items-center gap-2 font-mono text-[11px]">
              <span className="text-red">{result.breaking_count} breaking</span>
              <span className="text-t3">&middot;</span>
              <span className="text-amber">{result.warning_count} warn</span>
              <span className="text-t3">&middot;</span>
              <span className="text-accent">{result.info_count} info</span>
            </div>
          </div>

          <DiffChangeList changes={result.changes ?? []} />
        </div>
      )}
    </div>
  );
}
