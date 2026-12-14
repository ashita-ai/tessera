import { NavLink } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { useChangeSets } from "@/lib/useChangeSets";
import { api } from "@/lib/api";
import { cn } from "@/lib/utils";
import {
  AuditIcon,
  ChangeSetIcon,
  DiffIcon,
  DiscoveryIcon,
  DriftIcon,
  GraphIcon,
  ServiceIcon,
  TeamIcon,
} from "@/components/shared/Icons";

const NAV = [
  { to: "/", label: "Overview", icon: GraphIcon, end: true },
  { to: "/services", label: "Services", icon: ServiceIcon },
  { to: "/discovery", label: "Plug In / Discover", icon: DiscoveryIcon },
  { to: "/changesets", label: "ChangeSets", icon: ChangeSetIcon, badgeKey: "changesets" as const },
  { to: "/drift", label: "Drift", icon: DriftIcon, badgeKey: "drift" as const },
  { to: "/diff", label: "Diff Sandbox", icon: DiffIcon },
  { to: "/teams", label: "Teams & Keys", icon: TeamIcon },
  { to: "/audit", label: "Audit", icon: AuditIcon },
];

export function Sidebar() {
  const { data: health, isError: healthError } = useQuery({
    queryKey: ["health"],
    queryFn: api.health,
    staleTime: 60_000,
    refetchInterval: 60_000,
  });

  const { changesets, hasNextPage } = useChangeSets("pending");

  const { data: driftData } = useQuery({
    queryKey: ["drift"],
    queryFn: () => api.drift(),
    staleTime: 30_000,
  });

  const pendingCount = changesets.length;
  const driftCount = driftData?.findings?.length ?? 0;

  return (
    <aside className="flex shrink-0 border-b border-line bg-bg-raised md:w-56 md:flex-col md:border-b-0 md:border-r">
      {/* Real Tessera Logo */}
      <div className="hidden h-12 items-center border-b border-line/60 px-5 md:flex">
        <NavLink to="/" className="flex items-center gap-2 focus-visible:rounded">
          <img src="/images/logo.png" alt="Tessera" className="h-6 w-auto" />
        </NavLink>
      </div>

      {/* Navigation */}
      <nav aria-label="Main navigation" className="flex flex-1 gap-0.5 overflow-x-auto p-1.5 md:flex-col md:p-3">
        {NAV.map(({ to, label, icon: Icon, end, badgeKey }) => {
          const badgeCount =
            badgeKey === "changesets" ? pendingCount : badgeKey === "drift" ? driftCount : 0;

          return (
            <NavLink
              key={to}
              to={to}
              end={end}
              className={({ isActive }) =>
                cn(
                  "flex shrink-0 items-center justify-between gap-2.5 rounded-md px-3 py-2 text-[13px] font-medium transition-colors",
                  isActive
                    ? "bg-accent-dim text-accent"
                    : "text-t3 hover:bg-bg-hover hover:text-t2",
                )
              }
            >
              <span className="flex items-center gap-3 truncate">
                <Icon className="h-4 w-4 shrink-0" />
                <span className="truncate">{label}</span>
              </span>
              {badgeCount > 0 && (
                <span
                  className={cn(
                    "rounded-full px-1.5 py-px font-mono text-[10px] font-medium",
                    badgeKey === "changesets"
                      ? "bg-red-dim text-red"
                      : "bg-amber-dim text-amber",
                  )}
                >
                  {badgeCount}{badgeKey === "changesets" && hasNextPage && "+"}
                </span>
              )}
            </NavLink>
          );
        })}
      </nav>

      {/* Footer status */}
      <div className="hidden items-center justify-between border-t border-line px-5 py-3 md:flex">
        <span className="font-mono text-[10px] text-t3">
          {health?.version && `v${health.version}`}
        </span>
        <span className="inline-flex items-center gap-1.5 font-mono text-[10px] text-t3">
          <span className={cn("h-1.5 w-1.5 rounded-full", healthError ? "bg-red" : health ? "bg-green" : "bg-t3")} />
          {healthError ? "unavailable" : health ? "online" : "checking"}
        </span>
      </div>
    </aside>
  );
}
