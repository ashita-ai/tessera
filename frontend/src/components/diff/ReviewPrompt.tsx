import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { ReviewAction } from "@/lib/api";
import { ArrowRightIcon } from "@/components/shared/Icons";

export function ReviewPrompt({ action, href, children }: { action: ReviewAction; href?: string; children?: ReactNode }) {
  if (action.attention === "none" || !action.question) return null;
  const owner = action.attention === "owner_judgment";
  return (
    <section aria-label="Pending review" className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-line-strong bg-bg-raised px-5 py-4 [overflow-wrap:anywhere]">
      <div className="min-w-0 flex-[1_1_24rem] space-y-1.5">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
          <span className={owner ? "font-medium text-amber" : "font-medium text-accent"}>
            {owner ? "Owner decision" : "Verify first"}
          </span>
          <span className="text-t2">{[action.service_name, action.owner_team_name].filter(Boolean).join(" · ")}</span>
          {action.other_outstanding_consumers > 0 && <span className="text-t3">
            {action.other_outstanding_consumers} other {action.other_outstanding_consumers === 1 ? "consumer" : "consumers"} pending
          </span>}
        </div>
        <h2 className="text-base font-semibold text-t1">{action.question}</h2>
        {action.verification && <p className="max-w-4xl text-xs leading-relaxed text-t2">{action.verification}</p>}
      </div>
      {children}
      {href && (
        <Link to={href} className="inline-flex items-center gap-2 rounded-md bg-accent px-3 py-2 text-xs font-semibold text-bg hover:opacity-90">
          Review impact <ArrowRightIcon className="h-3.5 w-3.5" />
        </Link>
      )}
    </section>
  );
}
