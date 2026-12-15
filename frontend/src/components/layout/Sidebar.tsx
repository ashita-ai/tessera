import { NavLink } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { useChangeSets } from "@/lib/useChangeSets";
import { api, session } from "@/lib/api";
import { Modal } from "@/components/shared/Modal";
import { cn } from "@/lib/utils";
import {
  AuditIcon,
  ChangeSetIcon,
  DiffIcon,
  DiscoveryIcon,
  DriftIcon,
  ExternalLinkIcon,
  GraphIcon,
  FolderScanIcon,
  ServiceIcon,
  TeamIcon,
} from "@/components/shared/Icons";

interface NavItem {
  to: string;
  label: string;
  icon: typeof GraphIcon;
  scanOnly?: boolean;
  badgeKey?: "changesets" | "drift";
}

const groups: { title: string; links: NavItem[] }[] = [
  {
    title: "Workspace",
    links: [
      { to: "/", label: "Overview", icon: GraphIcon },
      { to: "/services", label: "Services", icon: ServiceIcon },
      { to: "/discovery", label: "Plug In / Discover", icon: DiscoveryIcon },
    ],
  },
  {
    title: "Contracts",
    links: [
      { to: "/contracts", label: "Contract catalog", icon: FolderScanIcon, scanOnly: true },
      { to: "/changesets", label: "ChangeSets", icon: ChangeSetIcon, badgeKey: "changesets" },
      { to: "/drift", label: "Drift", icon: DriftIcon, badgeKey: "drift" },
      { to: "/diff", label: "Diff Sandbox", icon: DiffIcon },
    ],
  },
  {
    title: "Administration",
    links: [
      { to: "/teams", label: "Teams & Keys", icon: TeamIcon },
      { to: "/audit", label: "Audit", icon: AuditIcon },
    ],
  },
];

interface Props {
  open: boolean;
  onClose: () => void;
}

export function Sidebar({ open, onClose }: Props) {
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

  const counts = { changesets: changesets.length, drift: driftData?.findings?.length ?? 0 };
  const navigation = (
    <nav aria-label="Main navigation" className="space-y-5">
      {groups.map(({ title, links }) => (
        <div key={title} className="space-y-0.5">
          <h2 className="px-3 pb-1 text-2xs font-semibold uppercase tracking-widest text-t3">{title}</h2>
          {links.filter((item) => !item.scanOnly || (health?.explore && health.explore.source !== "kubernetes")).map(({ to, label, icon: Icon, badgeKey }) => (
            <NavLink
              key={to}
              to={to}
              end={to === "/"}
              onClick={onClose}
              className={({ isActive }) => cn(
                "flex min-h-11 items-center gap-3 rounded-lg px-3 py-2 text-sm font-medium transition-colors md:min-h-10",
                isActive
                  ? "bg-accent-mid text-t1 [&>svg]:text-accent"
                  : "text-t2 hover:bg-bg-hover hover:text-t1 [&>svg]:text-t3",
              )}
            >
              <Icon className="h-4 w-4 shrink-0" />
              <span className="flex-1">{label}</span>
              {badgeKey && counts[badgeKey] > 0 && (
                <span className={cn(
                  "rounded-md px-1.5 py-0.5 text-xs font-semibold tabular-nums",
                  badgeKey === "changesets" ? "bg-red-dim text-red" : "bg-amber-dim text-amber",
                )}>
                  {counts[badgeKey]}{badgeKey === "changesets" && hasNextPage && "+"}
                </span>
              )}
            </NavLink>
          ))}
        </div>
      ))}
    </nav>
  );

  const status = (
    <div className="flex flex-wrap items-center justify-between gap-1 border-t border-line px-3 py-4 text-xs text-t3">
      <span className="inline-flex items-center gap-2 font-medium text-t2">
        <span className={cn("h-2 w-2 rounded-full", healthError ? "bg-red" : health ? "bg-green" : "bg-t3")} />
        {healthError ? "Unavailable" : health ? "Online" : "Checking…"}
      </span>
      {health?.dialect && <span className="font-mono text-2xs uppercase">{health.dialect}</span>}
    </div>
  );

  return (
    <>
      <aside className="hidden w-52 shrink-0 flex-col overflow-y-auto border-r border-line bg-bg-raised md:flex lg:w-56">
        <div className="flex h-16 shrink-0 items-center justify-between gap-2 border-b border-line px-6">
          <NavLink to="/" className="shrink-0">
            <img src="/images/logo.png" alt="Tessera" className="h-9 w-auto" />
          </NavLink>
          {health?.version && <span className="truncate font-mono text-2xs text-t3">v{health.version}</span>}
        </div>
        <div className="flex-1 px-3 py-5">{navigation}</div>
        <div className="px-3">{status}</div>
      </aside>

      <Modal open={open} onClose={onClose} title="Navigation" size="sm">
        {navigation}
        <div className="my-2 flex flex-wrap items-center justify-between px-3 text-sm">
          <a href="/docs" target="_blank" rel="noreferrer" className="flex items-center gap-2 py-3 text-accent">
            API Docs <ExternalLinkIcon className="h-3.5 w-3.5" />
          </a>
          {session.status() === "connected" && (
            <button type="button" onClick={session.disconnect} className="py-3 text-t2">Sign out</button>
          )}
        </div>
        {status}
      </Modal>
    </>
  );
}
