import { NavLink } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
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
  const { data: health } = useQuery({
    queryKey: ["health"],
    queryFn: api.health,
    staleTime: 60_000,
  });

  const { data: csData } = useQuery({
    queryKey: ["changesets", "pending"],
    queryFn: () => api.listChangeSets({ status: "pending" }),
    staleTime: 20_000,
  });

  const { data: driftData } = useQuery({
    queryKey: ["drift"],
    queryFn: () => api.drift(),
    staleTime: 30_000,
  });

  const pendingCount = csData?.changesets?.length ?? 0;
  const driftCount = driftData?.findings?.length ?? 0;

  return (
    <aside className="flex w-56 shrink-0 flex-col border-r border-line bg-bg-raised">
      {/* Real Tessera Logo */}
      <div className="flex h-12 items-center border-b border-line/60 px-5">
        <NavLink to="/" className="flex items-center gap-2 focus-visible:rounded">
          <img src="/images/logo.png" alt="Tessera" className="h-6 w-auto" />
        </NavLink>
      </div>

      {/* Navigation */}
      <nav className="flex flex-1 flex-col gap-0.5 px-3 py-3">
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
                  "flex items-center justify-between gap-2.5 rounded-md px-3 py-2 text-[13px] font-medium transition-colors",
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
                  {badgeCount}
                </span>
              )}
            </NavLink>
          );
        })}
      </nav>

      {/* Footer status */}
      <div className="flex items-center justify-between border-t border-line px-5 py-3">
        <span className="font-mono text-[10px] text-t3">
          v{health?.version ?? "2.0.0"}
        </span>
        <span className="inline-flex items-center gap-1.5 font-mono text-[10px] text-t3">
          <span className="h-1.5 w-1.5 rounded-full bg-green" />
          online
        </span>
      </div>
    </aside>
  );
}
