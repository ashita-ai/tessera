import { useEffect, useRef, useState } from "react";
import { skipToken, useQuery, useQueryClient } from "@tanstack/react-query";
import { Modal } from "@/components/shared/Modal";
import { api, type ExploreSession } from "@/lib/api";
import { cachedHealthQuery } from "@/lib/explore";
import { reviewBase } from "@/lib/exploreReview";
import {
  importWatches, matchesWatchPreview, sameOperation, saveWatch, slackVariable, validDestination, validTarget,
  watchFileName, watchJSON, watchModes, watchSizeLimit,
  type OperationWatch, type WatchPreview, type WatchTarget,
} from "@/lib/operationWatches";
import { cn, extractErrorMessage } from "@/lib/utils";

const primary = "rounded-lg bg-accent px-3 py-2 text-xs font-semibold text-bg hover:opacity-90 disabled:opacity-50";
const secondary = "rounded-lg border border-line-strong px-3 py-2 text-xs font-medium text-t1 hover:bg-bg-hover disabled:opacity-50";
const action = "py-1.5 text-xs font-medium text-accent hover:underline";
function modeHelp(mode: OperationWatch["mode"], target: WatchTarget) {
  if (mode === "source") return "Includes Any API change plus every edit to the registration file, even unrelated edits.";
  if (mode === "breaking") {
    if (!target.spec_path) return "Only flag a missing route registration.";
    return target.registration_file ? "Only specification breaks and removed routes." : "Only breaking changes to the specification.";
  }
  const details = [];
  if (target.spec_path) details.push("Compatible and breaking changes to the specification.");
  if (target.registration_file) details.push("Added or missing registrations and joint edits to caller and route files.");
  if (target.operation.includes(" /")) details.push("Linked Go JSON changes.");
  return details.join(" ");
}

interface Edit {
  target: WatchTarget;
  existing?: OperationWatch;
}

function Editor({ edit, watches, onSave, onCancel }: {
  edit: Edit; watches: OperationWatch[]; onSave: (next: OperationWatch[]) => void; onCancel: () => void;
}) {
  const { target, existing } = edit;
  const [destination, setDestination] = useState(existing?.destination ?? "");
  const [mode, setMode] = useState<OperationWatch["mode"]>(existing?.mode ?? "any");
  const [error, setError] = useState("");
  const valid = validDestination(destination);
  return (
    <form className="space-y-4" onSubmit={event => {
      event.preventDefault();
      try {
        onSave(saveWatch(watches, { ...target, destination, mode }, existing));
      } catch (err) {
        setError(extractErrorMessage(err));
      }
    }}>
      <div className="space-y-1 rounded-lg border border-line bg-bg p-3">
        <p className="text-t1">{target.service} · <code>{target.operation}</code></p>
        {target.spec_path && <p>Spec · <code>{target.spec_path}</code></p>}
        {target.registration_file && <p>Registration · <code>{target.registration_file}</code></p>}
      </div>
      <label className="block space-y-1">
        <span className="font-semibold text-t1">Destination name</span>
        <input type="text" required aria-label="Destination name" aria-describedby="destination-hint" autoComplete="off" autoCapitalize="none" spellCheck={false}
          placeholder="payments" value={destination} aria-invalid={!!destination && !valid}
          onChange={e => { setDestination(e.target.value); setError(""); }}
          className="block w-full rounded-lg border border-line-strong bg-bg p-2 text-base text-t1 sm:text-sm" />
        <span id="destination-hint" className={cn("block", destination && !valid && "text-amber")}>
          Start with a lowercase letter. Use a–z, digits and hyphens, up to 32 characters. Keep URLs and secrets in CI.
        </span>
      </label>
      <fieldset className="space-y-1">
        <legend className="mb-1 font-semibold text-t1">When to flag this operation</legend>
        {(["any", "breaking", "source"] as const).map(value =>
          (value !== "source" || target.registration_file) && (
            <label key={value} className={cn("flex cursor-pointer items-start gap-2 rounded-lg border p-2.5",
              mode === value ? "border-accent/40 bg-accent-dim" : "border-line hover:bg-bg-hover")}>
              <input type="radio" name="mode" value={value} checked={value === mode} onChange={() => setMode(value)} className="mt-0.5" />
              <span><strong className="block text-t1">{watchModes[value]}</strong>{modeHelp(value, target)}</span>
            </label>
          ))}
      </fieldset>
      {error && <p role="alert" className="text-amber">{error}</p>}
      <div className="flex flex-wrap items-center justify-end gap-2">
        <button type="button" className={secondary} onClick={onCancel}>Cancel</button>
        <button type="submit" className={primary} disabled={!valid}>{existing ? "Save changes" : "Add watch"}</button>
      </div>
    </form>
  );
}

function Preview({ data }: { data: WatchPreview }) {
  const changed = data.results.filter(r => r.status === "changed").length;
  const gaps = data.results.filter(r => r.status === "incomplete").length;
  return (
    <div className="space-y-3">
      <p role="status" className="text-t1">
        <code>{data.base_commit.slice(0, 12)} → {data.head_commit?.slice(0, 12) || "tracked working tree"}</code>
        {" "}· {changed} changed · {data.results.length - changed - gaps} unchanged
        {!!gaps && <strong className="text-amber"> · {gaps} incomplete</strong>}
      </p>
      {data.notifications?.map((message, i) => (
        <div key={i} className="rounded-lg border border-accent/30 bg-accent-dim p-3">
          <h3 className="font-semibold text-accent">Message for {message.destination}</h3>
          <p className="mt-1 whitespace-pre-wrap text-t1">{message.text}</p>
        </div>
      ))}
      <ul className="divide-y divide-line">
        {data.results.map(({ watch, status, reasons, callers }, i) => (
          <li key={i} className="space-y-1 py-3">
            <p className="text-t1">
              <strong className={cn("capitalize", status === "incomplete" ? "text-amber" : status === "changed" ? "text-accent" : "text-t2")}>
                {status}
              </strong> · {watch.service} · <code>{watch.operation}</code>
            </p>
            <p>{watch.destination} · {watchModes[watch.mode]}</p>
            {reasons?.map((reason, index) => <p key={index}>{reason}</p>)}
            {!!callers?.length && <p>Callers in source · {callers.join(", ")}</p>}
          </li>
        ))}
      </ul>
    </div>
  );
}

function download(text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: "application/json" }));
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = watchFileName;
  anchor.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

type Comparison = { pending: true } | { data: WatchPreview } | { error: string };

interface WatchSession {
  id: string;
  base: string;
  head?: string;
}

function Manager({ session, watches, onChange, onEdit }: {
  session: WatchSession; watches: OperationWatch[]; onChange: (next: OperationWatch[]) => void; onEdit: (edit: Edit) => void;
}) {
  const upload = useRef<HTMLInputElement>(null);
  const [message, setMessage] = useState("");
  const [error, setError] = useState("");
  const [manual, setManual] = useState(false);
  const [comparison, setComparison] = useState<Comparison>();
  const active = useRef<AbortController | null>(null);
  const [reading, setReading] = useState(false);
  useEffect(() => () => active.current?.abort(), []);
  const back = () => {
    active.current?.abort();
    active.current = null;
    setComparison(undefined);
  };
  const preview = async () => {
    if (active.current) return;
    const controller = new AbortController();
    active.current = controller;
    setComparison({ pending: true });
    try {
      const data = await api.exploreWatches({ version: 1, watches }, controller.signal, session.id);
      if (controller.signal.aborted) return;
      if (!matchesWatchPreview(data, watches, session.base, session.head)) {
        throw new Error("The comparison no longer matches this preview. Reopen the catalog and try again.");
      }
      setComparison({ data });
    } catch (err) {
      if (!controller.signal.aborted) setComparison({ error: extractErrorMessage(err) });
    } finally {
      if (active.current === controller) active.current = null;
    }
  };
  const load = async (file: File) => {
    if (active.current) return;
    const controller = new AbortController();
    active.current = controller;
    setReading(true);
    setError("");
    setMessage("");
    setManual(false);
    try {
      if (file.size > watchSizeLimit) throw new Error("Choose a JSON file up to 512 KiB.");
      const text = new TextDecoder("utf-8", { fatal: true }).decode(await file.arrayBuffer());
      if (controller.signal.aborted) return;
      const next = importWatches(text, watches);
      onChange(next);
      setMessage(next.length === watches.length ? "These watches are already in the list." : `Imported ${next.length - watches.length} new ${next.length - watches.length === 1 ? "watch" : "watches"}.`);
    } catch (err) {
      if (!controller.signal.aborted) setError(extractErrorMessage(err));
    } finally {
      if (active.current === controller) active.current = null;
      if (!controller.signal.aborted) setReading(false);
    }
  };

  if (comparison) return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <button type="button" autoFocus className={secondary} onClick={back}>
          {"pending" in comparison ? "Cancel preview" : "Back to watches"}
        </button>
        {!("pending" in comparison) && <button type="button" className={primary} onClick={preview}>Preview again</button>}
      </div>
      {"pending" in comparison ? <p role="status">Checking the local Git comparison…</p>
        : "error" in comparison ? <p role="alert" className="text-amber">{comparison.error}</p>
          : <Preview data={comparison.data} />}
    </div>
  );

  const json = watchJSON(watches);
  return (
    <div className="space-y-3">
      <p>Drafts last until this tab reloads or the Explore session ends. Save <code>{watchFileName}</code> in the repository root.</p>
      <fieldset className="flex flex-wrap gap-2" disabled={reading}>
        {watches.length > 0 && (
          <>
            <button type="button" className={primary} onClick={preview}>Preview watches</button>
            <button type="button" className={secondary} onClick={() => download(json)}>Download JSON</button>
            <button type="button" className={secondary} onClick={async () => {
              try {
                await navigator.clipboard.writeText(json);
                setManual(false);
                setMessage("Watch JSON copied.");
              } catch {
                setManual(true);
              }
            }}>Copy JSON</button>
          </>
        )}
        <input type="file" hidden accept=".json,application/json" ref={upload} onChange={e => {
          const file = e.currentTarget.files?.[0];
          e.currentTarget.value = "";
          if (file) void load(file);
        }} />
        <button type="button" className={secondary} onClick={() => upload.current?.click()}>Import JSON</button>
      </fieldset>
      {(reading || message) && <p role="status">{reading ? "Reading watch file…" : message}</p>}
      {error && <p role="alert" className="text-amber">{error}</p>}
      {manual && (
        <label className="block text-amber">
          Clipboard unavailable. Select and copy this JSON.
          <textarea readOnly autoFocus rows={6} value={json} onFocus={e => e.target.select()}
            className="mt-1 w-full rounded-lg border border-line bg-bg p-2 font-mono text-t1" />
        </label>
      )}
      {!watches.length ? <p>Choose Watch on a route or operation to start, or import a saved file.</p> : (
        <>
          <ul className="max-h-[36dvh] divide-y divide-line overflow-y-auto rounded-lg border border-line">
            {watches.map((watch, i) => (
              <li key={i} className="flex flex-wrap items-center justify-between gap-x-2 px-3 py-2">
                <div className="min-w-0 space-y-1">
                  <p className="text-t1">{watch.service} · <code>{watch.operation}</code></p>
                  <p><strong className="text-accent">{watch.destination}</strong> · {watchModes[watch.mode]}</p>
                  <p className="font-mono text-2xs text-t3">{[watch.spec_path, watch.registration_file].filter(Boolean).join(" · ")}</p>
                </div>
                <div className="flex items-center gap-3">
                  <button type="button" disabled={reading} className={action}
                    aria-label={`Edit ${watch.destination} watch for ${watch.operation} on ${watch.service}`}
                    onClick={() => onEdit({ target: watch, existing: watch })}>Edit</button>
                  <button type="button" disabled={reading} className="py-1.5 text-red hover:underline"
                    aria-label={`Remove ${watch.destination} watch for ${watch.operation} on ${watch.service}`} onClick={() => {
                    onChange(watches.filter(w => w !== watch));
                    setMessage("Watch removed.");
                    setError("");
                    setManual(false);
                  }}>Remove</button>
                </div>
              </li>
            ))}
          </ul>
          <div className="space-y-2 rounded-lg bg-bg p-3">
            <h3 className="font-semibold text-t1">Preview in CI</h3>
            <code className="block select-all">tessera watch --base origin/main --head HEAD</code>
            <p>This uses working-tree rules. Add <code>--baseline-rules</code> to preview rules committed to the base branch.</p>
            <p>For delivery in trusted CI only, add <code>--notify</code> with explicit <code>--base</code> and <code>--head</code>. Delivery always reads the base commit’s rules. Set the Slack webhook secrets in CI.</p>
            {[...new Set(watches.map(w => w.destination))].map(name => (
              <p key={name}>{name} → <code>{slackVariable(name)}</code></p>
            ))}
          </div>
        </>
      )}
    </div>
  );
}

function Launcher({ session, target, className }: { session: WatchSession; target?: WatchTarget; className?: string }) {
  const client = useQueryClient();
  const key = ["operation-watches", session.id];
  // Drafts belong to this QueryClient and this server process only. They
  // survive SPA navigation, but never refetch on focus or leave memory.
  const { data: watches = [] } = useQuery<OperationWatch[]>({ queryKey: key, queryFn: skipToken, initialData: [], gcTime: Infinity });
  const [dialog, setDialog] = useState<Edit | "manage">();
  const update = (next: OperationWatch[]) => client.setQueryData(key, next);
  const current = target && watches.filter(w => sameOperation(w, target));
  const label = current?.length ? "Watching" : "Watch";
  const close = () => setDialog(undefined);
  return (
    <>
      {target ? (
        <button type="button" aria-haspopup="dialog" onClick={() => setDialog({ target })}
          aria-label={`${label} ${target.operation} on ${target.service}`}
          className={cn("rounded-md border border-line-strong px-2 py-1 text-2xs font-semibold hover:border-accent",
            current?.length ? "bg-accent-dim text-accent" : "text-t2", className)}>
          {label}
        </button>
      ) : (
        <section aria-label="Operation watches" className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-line bg-bg-raised p-4 text-xs text-t2">
          <div className="min-w-0">
            <h2 className="text-sm font-semibold text-t1">Operation watches · {watches.length}</h2>
            <p>Choose Watch on an operation to preview team alerts. This browser never sends notifications.</p>
          </div>
          <button type="button" aria-haspopup="dialog" className={secondary} onClick={() => setDialog("manage")}>Manage watches</button>
        </section>
      )}
      {dialog && (
        <Modal key={dialog === "manage" ? "manage" : "editor"} open onClose={close}
          title={dialog === "manage" ? `Operation watches · ${watches.length}` : dialog.existing ? "Edit watch" : "Watch operation"}
          subtitle="Local preview only. No notifications sent." size="lg">
          <div className="space-y-3 text-xs leading-relaxed text-t2">
            {dialog === "manage" ? (
              <Manager session={session} watches={watches} onChange={update} onEdit={setDialog} />
            ) : (
              <>
                {!dialog.existing && !!current?.length && (
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <p>Already watched by {current.map(w => w.destination).join(", ")}. Add another destination or edit the list.</p>
                    <button type="button" className={action} onClick={() => setDialog("manage")}>Manage watches</button>
                  </div>
                )}
                <Editor edit={dialog} watches={watches} onSave={next => { update(next); setDialog("manage"); }}
                  onCancel={() => dialog.existing ? setDialog("manage") : close()} />
              </>
            )}
          </div>
        </Modal>
      )}
    </>
  );
}

function watchSession(session?: ExploreSession): WatchSession | undefined {
  const base = session && reviewBase(session);
  if (session?.session_id && base) return { id: session.session_id, base, head: session.review_head };
}

export function WatchButton({ target, className }: { target: WatchTarget; className?: string }) {
  const health = useQuery(cachedHealthQuery);
  const session = watchSession(health.data?.explore);
  if (!session || !validTarget(target)) return null;
  return <Launcher key={session.id} session={session} target={target} className={className} />;
}

export function OperationWatches() {
  const health = useQuery(cachedHealthQuery);
  const session = watchSession(health.data?.explore);
  return session ? <Launcher key={session.id} session={session} /> : null;
}
