import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ConsumerMigrationPlan } from "@/components/diff/ConsumerMigrationPlan";
import { ConsumerResponse } from "@/components/diff/ConsumerResponse";
import { ReviewPrompt } from "@/components/diff/ReviewPrompt";
import { StatusBadge } from "@/components/shared/Badges";
import { Skeleton } from "@/components/shared/EmptyState";
import { useToast } from "@/components/shared/Toast";
import { api } from "@/lib/api";
import { consumerReviewProblem, publicationHint } from "@/lib/consumerReview";
import { invalidateContracts } from "@/lib/queryInvalidation";
import { reviewPath } from "@/lib/reviewSearch";

export function ConsumerReviewPage({ id, consumerId }: { id: string; consumerId: string }) {
  const client = useQueryClient();
  const toast = useToast();
  const { data, error, isLoading, refetch } = useQuery({
    queryKey: ["changeset", id, "consumer", consumerId],
    enabled: !!consumerId.trim(),
    queryFn: () => api.getConsumerReview(id, consumerId),
    refetchOnMount: "always",
    refetchOnWindowFocus: "always",
    refetchInterval: (q) => q.state.data?.status === "pending" ? 15_000 : false,
  });
  const mutation = useMutation({
    mutationFn: (input: Parameters<typeof api.acknowledgeChangeSet>[1]) => api.acknowledgeChangeSet(id, input, true),
    onSettled: () => invalidateContracts(client),
    onSuccess: (res, input) => {
      toast.success(res.changeset.status === "published" ? "Proposal published" : `Response saved · ${input.response}`);
    },
  });

  const heading = (
    <div className="flex flex-wrap items-center justify-between gap-3 text-xs">
      <span className="font-mono text-t2">Consumer review · {id.slice(0, 8)}</span>
      <Link className="font-medium text-accent hover:underline" to={reviewPath(id)}>Full proposal &rarr;</Link>
    </div>
  );
  if (isLoading) return <Skeleton className="h-44" />;
  const problem = data && consumerReviewProblem(data, id, consumerId);
  if (!data?.impact || problem) {
    const same = data && data.changeset_id === id && data.consumer_id === consumerId;
    const replacement = same && data.replacement_changeset_id;
    return (
      <div className="mx-auto max-w-3xl space-y-5 [overflow-wrap:anywhere]">
        {heading}
        <section className="space-y-3 rounded-xl border border-line bg-bg-raised p-5">
          <h1 className="text-xl font-semibold text-t1">{same ? data.consumer : "Consumer review"}</h1>
          <p role="status" className="text-sm text-t2">
            {!consumerId.trim() ? "This link needs one consumer ID." :
              error ? "Could not load this assignment. Check the link and whether the registry supports consumer reviews." : problem}
          </p>
          {replacement && replacement !== id && (
            <Link className="block text-sm text-accent hover:underline" to={reviewPath(replacement, consumerId)}>
              Check this consumer on the replacement &rarr;
            </Link>
          )}
          {consumerId.trim() && <button type="button" className="text-xs text-accent hover:underline" onClick={() => void refetch()}>Recheck assignment</button>}
        </section>
      </div>
    );
  }

  const { impact, next_action: action } = data;
  const signedKeys = [...new Set((impact.requirements ?? []).flatMap((rule) => rule.verification_key ? [rule.verification_key] : []))];
  const producer = <Link to={`/services/${encodeURIComponent(data.producer_id)}`} className="text-accent hover:underline">{data.producer}</Link>;
  const traffic = impact.observed_calls > 0 ? `${impact.observed_calls} observed calls` : "No observed calls recorded";
  return (
    <div className="mx-auto max-w-5xl space-y-5 [overflow-wrap:anywhere]">
      {heading}
      <header className="space-y-1">
        <h1 className="flex flex-wrap items-center gap-3 text-2xl font-semibold text-t1">
          <Link to={`/services/${encodeURIComponent(consumerId)}`} className="hover:underline">{data.consumer}</Link>
          <StatusBadge status={data.response ?? data.status} />
        </h1>
        <p className="text-sm text-t2">{impact.owner_team_name && `${impact.owner_team_name} · `}{impact.blocking ? "Required" : "Advisory"} review of changes from {producer}</p>
        {data.commit_sha && <p className="font-mono text-xs text-t3">Commit {data.commit_sha}</p>}
      </header>
      <ReviewPrompt action={action} />
      <div className="grid items-start gap-4 lg:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
        <section className="min-w-0 rounded-xl border border-line bg-bg-raised p-5">
          <h2 className="text-sm font-semibold text-t1">What changes for {data.consumer}</h2>
          <p className="mt-1 text-xs leading-relaxed text-t2">
            {[...(impact.dependency_sources ?? []), traffic].join(" · ")}
          </p>
          <ConsumerMigrationPlan change={{ id, service_name: data.producer }} consumer={impact} canShare={!error} />
          {data.proposal_receipt && (
            <details className="mt-4 text-xs text-t2">
              <summary className="cursor-pointer py-1 text-accent">Proposal receipt</summary>
              <p className="mt-1 font-mono">{data.proposal_receipt.id}</p>
              <p className="font-mono">SHA-256 {data.proposal_receipt.sha256}</p>
            </details>
          )}
        </section>
        <section className="min-w-0 rounded-xl border border-line bg-bg-raised p-5">
          <h2 className="text-sm font-semibold text-t1">Respond for {data.consumer}</h2>
          <p className="mt-2 text-xs leading-relaxed text-t2">{publicationHint(data)}</p>
          {data.supports_ready && !data.producer_confirmation_required && !signedKeys.length && (
            <p className="mt-2 text-xs leading-relaxed text-t2">Choose <strong>Ready</strong> to leave publication with the producer.</p>
          )}
          <ConsumerResponse
            reviewId={id}
            consumerId={consumerId}
            name={data.consumer}
            saved={data.saved_response}
            canRespond
            offerReady={!!data.supports_ready && impact.blocking}
            signedKeys={signedKeys}
            busy={mutation.isPending}
            refreshFailed={!!error}
            retry={() => void refetch()}
            respond={async (input) => (await mutation.mutateAsync(input)).acknowledgment_id}
          />
        </section>
      </div>
    </div>
  );
}
