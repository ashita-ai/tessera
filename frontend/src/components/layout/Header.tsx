import { QuickSearch } from "./QuickSearch";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, session } from "@/lib/api";
import { refreshView } from "@/lib/queryInvalidation";
import { useToast } from "@/components/shared/Toast";
import { ExternalLinkIcon, PlusIcon, RefreshIcon } from "@/components/shared/Icons";
import { cn, extractErrorMessage } from "@/lib/utils";

interface Props {
  onOpenRegisterService: () => void;
}

export function Header({ onOpenRegisterService }: Props) {
  const client = useQueryClient();
  const toast = useToast();
  const refresh = useMutation({
    mutationFn: () => refreshView(client),
    onError: (error) => toast.error("Some data could not be refreshed", extractErrorMessage(error)),
  });
  const { data: health } = useQuery({
    queryKey: ["health"],
    queryFn: api.health,
    staleTime: 60_000,
  });

  const dialect = health?.dialect?.toUpperCase();

  return (
    <header className="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-line bg-bg-raised px-3 sm:gap-4 sm:px-5">
      <QuickSearch />

      {/* Right actions: /docs link, DB Dialect pill, + Register Service CTA */}
      <div className="flex shrink-0 items-center gap-2.5">
        <button
          type="button"
          aria-label="Refresh current view"
          title="Refresh current view"
          disabled={refresh.isPending}
          onClick={() => refresh.mutate()}
          className="rounded-md border border-line p-2 text-t2 hover:bg-bg-hover hover:text-t1 disabled:opacity-60"
        >
          <RefreshIcon className={cn("h-3.5 w-3.5", refresh.isPending && "motion-safe:animate-spin")} />
        </button>
        <span className="sr-only" role="status">
          {refresh.isPending ? "Refreshing current view" : refresh.isSuccess ? "Current view refreshed" :
            refresh.isError ? "Some data could not be refreshed" : ""}
        </span>
        {session.status() === "connected" && (
          <button
            type="button"
            className="whitespace-nowrap text-xs text-t2 hover:text-accent"
            onClick={session.disconnect}
          >
            Sign out
          </button>
        )}
        <a
          href="/docs"
          target="_blank"
          rel="noreferrer"
          className="hidden items-center gap-1.5 rounded-md border border-line px-2.5 sm:inline-flex py-1 text-xs text-t2 transition-colors hover:border-line-strong hover:text-t1"
        >
          <span>API Docs</span>
          <ExternalLinkIcon className="h-3 w-3 text-t3" />
        </a>

        {dialect && <span
          className={cn(
            "hidden items-center gap-1.5 rounded-md border px-2 py-1 lg:inline-flex font-mono text-[10px] font-medium tracking-wider",
            dialect === "POSTGRES" || dialect === "POSTGRESQL"
              ? "border-indigo-400/30 bg-indigo-400/10 text-indigo-300"
              : "border-accent/25 bg-accent-dim text-accent",
          )}
          title={`Connected storage engine: ${dialect}`}
        >
          <span
            className={cn(
              "h-1.5 w-1.5 rounded-full",
              dialect === "POSTGRES" || dialect === "POSTGRESQL" ? "bg-indigo-300" : "bg-accent",
            )}
          />
          {dialect}
        </span>}

        <button
          type="button"
          onClick={onOpenRegisterService}
          className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90"
        >
          <PlusIcon className="h-3.5 w-3.5" />
          <span>Register<span className="hidden sm:inline"> Service</span></span>
        </button>
      </div>
    </header>
  );
}
