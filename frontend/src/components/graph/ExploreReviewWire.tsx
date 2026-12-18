import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { initialScanQuery } from "@/lib/explore";
import { useId, useMemo, useState } from "react";
import type { ServiceGraph, GoJSONCall, GoJSONChange, GoJSONGroup, GoJSONScan } from "@/lib/api";
import { mappedCall, projectRoots, relatedProjects, filterWireGroups, filterWireIssues, wireGuidance, type wireSummary } from "@/lib/exploreReview";
import { ReviewList, ReviewPage } from "./ExploreReviewList";

interface Props {
  graph?: ServiceGraph;
  wire: ReturnType<typeof wireSummary>;
  lead: boolean;
  head?: string;
}

export function ReviewWire({ wire, lead, head, graph }: Props) {
  const [open, setOpen] = useState(lead);
  const id = useId();
  const { scan, fields, incomplete, advisory } = wire;
  const snapshot = useQuery({ ...initialScanQuery, enabled: !!(graph?.nodes.length && fields && open) });
  const roots = useMemo(() => projectRoots(
    snapshot.isFetchedAfterMount && !snapshot.error ? snapshot.data?.services ?? [] : [], graph?.nodes ?? [],
  ), [snapshot.data, snapshot.error, snapshot.isFetchedAfterMount, graph]);
  const coverage = `${scan.packages} Go ${scan.packages === 1 ? "package" : "packages"} scanned`;
  if (!advisory) {
    return <p role="status">{scan.packages ? `${coverage} · No separate Go JSON advisories.` : "No Go packages compared."}</p>;
  }
  return (
    <section aria-label="Go JSON changes" className="space-y-2 rounded-lg border border-line-strong bg-amber-dim p-3">
      <div className="flex flex-wrap items-center justify-between gap-x-2">
        <div>
          {!lead && <h3 className="font-semibold text-amber">{advisory}</h3>}
          <p>{coverage}</p>
        </div>
        {fields > 0 && (
          <button type="button" className="py-1 font-medium text-accent hover:underline" aria-expanded={open}
            aria-controls={id} onClick={() => setOpen(!open)}>
            {open ? "Hide Go fields" : "Show Go fields"}
          </button>
        )}
      </div>
      {incomplete && <ScanIssues scan={scan} />}
      <div id={id} hidden={!open || !fields} className="space-y-2">
        {open && fields > 0 && (
          <>
            <ReviewList rows={scan.groups} label="JSON changes" placeholder="Search keys, fields, functions, routes or files"
              filter={filterWireGroups} showSearch={fields > 1 || scan.groups.some((group) =>
                group.changes.some((change) => (change.uses?.length ?? 0) > 2))}>
              {(visible) => visible.map((group, index) => <KeyChange graph={graph} roots={roots} key={index} group={group} first={index === 0} head={head} />)}
            </ReviewList>
          </>
        )}
      </div>
    </section>
  );
}

function ScanIssues({ scan }: { scan: GoJSONScan }) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const count = scan.issues.length;
  return (
    <div className="space-y-1">
      <p role="alert" className="text-amber">
        {scan.error && <>{scan.error} </>}
        {count > 0 && <>{count} scan {count === 1 ? "issue" : "issues"}. </>}
        {scan.error || scan.issues.some(issue => !issue.codecs?.length && !issue.removed_tags?.length)
          ? "Some Go JSON changes may be missing. Check the source and Git base, then choose Check again."
          : "Check the actual payloads. The Go declarations alone cannot establish compatibility."}
      </p>
      {count > 1 && (
        <button type="button" className="py-1 font-medium text-accent hover:underline" aria-expanded={open}
          aria-controls={id} onClick={() => setOpen(!open)}>
          {open ? "Hide scan issues" : "Show scan issues"}
        </button>
      )}
      <div id={id} className="space-y-1">
        {(open || count === 1) && (
          <ReviewList rows={scan.issues} label="scan issues" placeholder="Search scan issues" filter={filterWireIssues}>
            {(visible) => visible.map((issue, index) => (
              <div key={index} className="space-y-1 [overflow-wrap:anywhere]">
                <p><code className="select-all text-t1">{issue.location}</code> · {issue.message}</p>
                {issue.codecs?.map(codec => (
                  <div key={codec.method} className="border-l border-line-strong pl-2">
                    <p className="font-medium text-t1">{codec.method}{codec.changed && " changed"}</p>
                    {codec.base && <p>Base · <code className="select-all">{codec.base}</code></p>}
                    {codec.target && <p>Target · <code className="select-all">{codec.target}</code></p>}
                    {codec.ambiguous && <p>Multiple declarations. Check build variants.</p>}
                  </div>
                ))}
                {!!issue.removed_tags?.length && (
                  <div className="space-y-1">
                    <p className="font-medium text-t1">Removed JSON tags</p>
                    <ReviewPage rows={issue.removed_tags} label="removed tags">
                      {tags => tags.map(tag => (
                        <div key={tag.key}>
                          <p><code className="select-all text-t1">{tag.key}</code> on {tag.symbol} · Base <code className="select-all">{tag.base}</code></p>
                          {tag.embedded && <p>Matching tag on {tag.embedded.symbol} at <code>{tag.embedded.declaration}</code> · Embedded at <code>{tag.embedded.embedding}</code>. Verify promotion.</p>}
                        </div>
                      ))}
                    </ReviewPage>
                    <p>Embedded fields or custom methods may still supply these keys.</p>
                  </div>
                )}
                {(!!issue.codecs?.length || !!issue.removed_tags?.length) && <p>Test both rollout orders and verify the decoded values.</p>}
              </div>
            ))}
          </ReviewList>
        )}
      </div>
    </div>
  );
}

function KeyChange({ group, first, head, roots, graph }: {
  group: GoJSONGroup; first: boolean; head?: string; graph?: ServiceGraph; roots: ReturnType<typeof projectRoots>;
}) {
  const [open, setOpen] = useState(first);
  const id = useId();
  const { label, advice } = wireGuidance(group);
  const projects = open && roots.size ? relatedProjects(group, roots) : [];
  const shape = group.kind === "shape_changed" ? group.changes[0] : undefined;
  return (
    <section className="rounded-md bg-bg px-3 py-2">
      <h4>
        <button type="button" className="flex w-full flex-wrap items-baseline gap-x-2 py-1 text-left text-t1"
          aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>
          <span className="font-medium text-amber">{label}</span>
          <code className="font-semibold">{JSON.stringify(group.before || group.after)}
            {group.before && group.after && group.after !== group.before && <> → {JSON.stringify(group.after)}</>}</code>
          {shape?.before_shape && shape.after_shape && <code>{shape.before_shape} → {shape.after_shape}</code>}
          <span className="ml-auto text-accent">
            {open ? "Hide" : "Show"} {group.changes.length} {group.changes.length === 1 ? "field" : "fields"}
          </span>
        </button>
      </h4>
      <div id={id} hidden={!open} className="space-y-1.5">
        {open && (
          <>
            <p>{advice}</p>
            {group.example && (
              <div className="my-2 rounded border border-line bg-bg-raised px-2 py-1.5">
                <p className="flex flex-wrap items-baseline gap-x-2">
                  <span>{group.example.direction === "new_to_old" ? "Synthetic new payload" : "Synthetic base payload"}</span>
                  <code className="select-all text-t1">{group.example.payload}</code>
                </p>
                {group.example.outcome === "strict_unknown_key"
                  ? "In this test the older strict reader returns an unknown field error. The default reader skips the new key."
                  : group.example.outcome === "unknown_key_ignored"
                    ? "In this field-level test, the default Go reader accepts the message and skips the key. A strict reader rejects it."
                    : group.example.direction === "new_to_old"
                      ? "In this field-level test, the old Go reader rejects the new value."
                      : "In this field-level test, the new Go reader rejects the old value."}
              </div>
            )}
            {!!projects.length && (
              <div className="flex flex-wrap items-baseline gap-x-3">
                <span>Map projects matching base references</span>
                {projects.map((node) => (
                  <Link key={node.id} to={`/services/${encodeURIComponent(node.id)}?tab=dependencies`}
                    target="_blank" rel="noopener noreferrer" className="py-1 font-medium text-accent hover:underline">
                    {node.name} ↗<span className="sr-only"> dependencies in a new tab</span>
                  </Link>
                ))}
              </div>
            )}
            <ReviewPage rows={group.changes} label="fields">
              {(visible) => visible.map((change, index) => <FieldEvidence added={group.kind === "strict_addition"} graph={graph} key={index} change={change} head={head} />)}
            </ReviewPage>
          </>
        )}
      </div>
    </section>
  );
}

function FieldEvidence({ change, head, graph, added }: { added: boolean; change: GoJSONChange; head?: string; graph?: ServiceGraph }) {
  const [all, setAll] = useState(false);
  const uses = change.uses ?? [];
  return (
    <div className="space-y-1 border-t border-line py-2">
      <p>{added ? "New field" : "Base field"} · <code className="font-semibold text-t1">{change.package}.{change.type}.{change.field}</code></p>
      {!!change.calls?.length && (
        <ReviewPage rows={change.calls} label="HTTP matches">
          {(calls) => calls.map((call, i) => <BaseOperation added={added} key={i} call={call} graph={graph} />)}
        </ReviewPage>
      )}
      <div className="grid gap-x-4 gap-y-1 sm:grid-cols-2">
        <div className="min-w-0">
          <p>{added ? "Base type" : "Base"} · <code className="select-all">{change.previous_location}</code>
            {change.before_shape && <> · <code>{change.before_shape}</code></>}</p>
          {(change.location || change.after_shape) && (
            <p>{head ? "Head" : "Working tree"}{change.location && <> · <code className="select-all">{change.location}</code></>}
              {change.after_shape && <> · <code>{change.after_shape}</code></>}</p>
          )}
        </div>
        {uses.length > 0 && (
          <div className="min-w-0">
            <p className="font-medium text-t1">Base references · {uses.length} {uses.length === 1 ? "example" : "examples"}{uses.length === 12 && " (limit reached)"}</p>
            <ReviewPage key={String(all)} rows={all || uses.length <= 2 ? uses : uses.slice(0, 1)} label="references">
              {(visible) => visible.map((use, index) => (
                <p key={index}>{use.kind} · <code className="select-all">{use.location}</code>
                  {use.symbol && <> · <code className="text-t1">{use.symbol}</code></>}
                  {use.strict_at && <> · DisallowUnknownFields at <code className="select-all">{use.strict_at}</code></>}
                  {use.helper && <> via <code className="select-all">{use.helper}</code></>}
                  {use.request && !change.calls?.some((call) => call.call === use.request) &&
                    <> · Request <code className="select-all">{use.request}</code></>}
                </p>
              ))}
            </ReviewPage>
            {uses.length > 2 && (
              <button type="button" className="py-1 font-medium text-accent hover:underline"
                aria-expanded={all} onClick={() => setAll(!all)}>
                {all ? "Show fewer examples" : "Show all examples"}
              </button>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

function BaseOperation({ call, graph, added }: { added: boolean; call: GoJSONCall; graph?: ServiceGraph }) {
  const target = mappedCall(call, graph);
  return (
    <div className="rounded border border-accent/20 bg-accent-dim px-2 py-1.5">
      <div className="flex flex-wrap items-baseline gap-x-3">
        <span>{call.role === "response" ? "Response decoded" : "Decoder in handler"}</span>
        <code className="font-semibold text-t1">{call.operation}</code>
        <span>{call.consumer && <>{call.consumer} → </>}{call.producer}</span>
        {target && (
          <Link to={target} target="_blank" rel="noopener noreferrer" className="ml-auto py-1 font-medium text-accent hover:underline">
            Follow call ↗<span className="sr-only"> {call.operation} on the map in a new tab</span>
          </Link>
        )}
      </div>
      {call.role === "handler" && <p>{added
        ? "Check whether the caller sends this key and the handler decodes the request body here."
        : "Check whether this handler reads the field from the request body."}</p>}
      <div className="flex flex-wrap gap-x-4">
        {call.call && <p>Base request · <code className="select-all">{call.call}</code></p>}
        {call.registration && <p>Base route · <code className="select-all">{call.registration}</code></p>}
        <p>Base decoder · <code className="select-all">{call.decode}</code></p>
      </div>
    </div>
  );
}
