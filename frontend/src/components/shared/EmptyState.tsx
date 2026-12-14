import type { ReactNode } from "react";
import { cn, extractErrorMessage } from "@/lib/utils";

export function EmptyState({
  title,
  description,
  action,
  className,
}: {
  title: string;
  description?: string;
  action?: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={cn(
        "flex flex-col items-center justify-center rounded-lg border border-dashed border-line bg-bg-raised/60 px-6 py-12 text-center",
        className,
      )}
    >
      <p className="text-sm font-medium text-t1">{title}</p>
      {description && <p className="mt-1 max-w-md text-xs text-t3">{description}</p>}
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}

export function Skeleton({ className }: { className?: string }) {
  return <div className={cn("animate-pulse rounded bg-bg-surface", className)} />;
}

export function LoadError({ resource, error, retry }: { resource: string; error: Error; retry: () => void }) {
  return (
    <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber/30 bg-amber-dim p-4 text-xs">
      <p className="break-words text-t1">Could not load {resource}. {extractErrorMessage(error)}</p>
      <button type="button" onClick={() => retry()} className="font-semibold text-accent hover:underline">
        Retry
      </button>
    </div>
  );
}
