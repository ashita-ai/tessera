import { Link } from "react-router-dom";
import { QuickSearch } from "./QuickSearch";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { session } from "@/lib/api";
import { refreshView } from "@/lib/queryInvalidation";
import { useToast } from "@/components/shared/Toast";
import { ExternalLinkIcon, PlusIcon, RefreshIcon } from "@/components/shared/Icons";
import { cn, extractErrorMessage } from "@/lib/utils";

interface Props {
  onOpenMenu: () => void;
  onOpenRegisterService: () => void;
}

export function Header({ onOpenMenu, onOpenRegisterService }: Props) {
  const client = useQueryClient();
  const toast = useToast();
  const refresh = useMutation({
    mutationFn: () => refreshView(client),
    onError: (error) => toast.error("Some data could not be refreshed", extractErrorMessage(error)),
  });

  return (
    <header className="flex h-14 shrink-0 items-center gap-1.5 border-b border-line bg-bg-raised px-2 sm:gap-3 sm:px-4 md:h-16 lg:px-6">
      <button
        type="button"
        aria-label="Open navigation"
        aria-haspopup="dialog"
        onClick={onOpenMenu}
        className="rounded-lg p-2 text-t2 hover:bg-bg-hover hover:text-t1 md:hidden"
      >
        <svg className="h-5 w-5" viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" aria-hidden>
          <path d="M2 4h16M2 10h16M2 16h16" />
        </svg>
      </button>
      <Link to="/" className="mr-1 shrink-0 md:hidden">
        <img src="/images/logo.png" alt="Tessera" className="h-7 w-auto" />
      </Link>
      <QuickSearch />
      <div className="ml-auto flex shrink-0 items-center gap-1 sm:gap-3">
        <button
          type="button"
          aria-label="Refresh current view"
          title="Refresh current view"
          disabled={refresh.isPending}
          onClick={() => refresh.mutate()}
          className="rounded-lg p-2.5 text-t2 hover:bg-bg-hover hover:text-t1 disabled:opacity-60"
        >
          <RefreshIcon className={cn("h-4 w-4", refresh.isPending && "motion-safe:animate-spin")} />
        </button>
        <span className="sr-only" role="status">
          {refresh.isPending ? "Refreshing current view" : refresh.isSuccess ? "Current view refreshed" :
            refresh.isError ? "Some data could not be refreshed" : ""}
        </span>
        {session.status() === "connected" && (
          <button
            type="button"
            className="hidden whitespace-nowrap text-xs md:block text-t2 hover:text-accent"
            onClick={session.disconnect}
          >
            Sign out
          </button>
        )}
        <a
          href="/docs"
          target="_blank"
          rel="noreferrer"
          className="hidden items-center gap-1.5 py-2 text-xs text-t2 transition-colors hover:text-t1 md:inline-flex"
        >
          <span>API Docs</span>
          <ExternalLinkIcon className="h-3 w-3 text-t3" />
        </a>

        <button
          type="button"
          aria-label="Register Service"
          title="Register Service"
          onClick={onOpenRegisterService}
          className="inline-flex items-center gap-1.5 rounded-lg bg-accent p-2.5 text-xs font-semibold text-bg transition-colors hover:bg-indigo-200 sm:px-3 sm:py-2"
        >
          <PlusIcon className="h-4 w-4" />
          <span className="hidden sm:inline">Register Service</span>
        </button>
      </div>
    </header>
  );
}
