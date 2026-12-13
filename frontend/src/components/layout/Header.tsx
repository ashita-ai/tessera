import { useEffect, useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { ExternalLinkIcon, PlusIcon, SearchIcon } from "@/components/shared/Icons";
import { cn, getNodeColor } from "@/lib/utils";

interface Props {
  onOpenRegisterService: () => void;
}

export function Header({ onOpenRegisterService }: Props) {
  const navigate = useNavigate();
  const [query, setQuery] = useState("");
  const [dropdownOpen, setDropdownOpen] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const wrapperRef = useRef<HTMLDivElement>(null);

  const { data: health } = useQuery({
    queryKey: ["health"],
    queryFn: api.health,
    staleTime: 60_000,
  });

  const { data: servicesData } = useQuery({
    queryKey: ["services"],
    queryFn: () => api.listServices({ limit: 200 }),
    staleTime: 30_000,
  });

  const { data: csData } = useQuery({
    queryKey: ["changesets"],
    queryFn: () => api.listChangeSets({ limit: 50 }),
    staleTime: 30_000,
  });

  // Cmd/Ctrl+K shortcut
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        inputRef.current?.focus();
        setDropdownOpen(true);
      }
      if (e.key === "Escape") {
        setDropdownOpen(false);
        inputRef.current?.blur();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // Close dropdown on outside click
  useEffect(() => {
    const onClick = (e: MouseEvent) => {
      if (wrapperRef.current && !wrapperRef.current.contains(e.target as Node)) {
        setDropdownOpen(false);
      }
    };
    document.addEventListener("mousedown", onClick);
    return () => document.removeEventListener("mousedown", onClick);
  }, []);

  const results = useMemo(() => {
    const q = query.trim().toLowerCase();
    const svcs = (servicesData?.services ?? [])
      .filter(
        (s) =>
          !q ||
          s.name.toLowerCase().includes(q) ||
          (s.display_name || "").toLowerCase().includes(q) ||
          (s.owner_team_name || "").toLowerCase().includes(q),
      )
      .slice(0, 6);

    const changesets = q
      ? (csData?.changesets ?? [])
          .filter(
            (cs) =>
              cs.title.toLowerCase().includes(q) ||
              cs.service_name.toLowerCase().includes(q) ||
              (cs.source_ref || "").toLowerCase().includes(q),
          )
          .slice(0, 4)
      : [];

    return { svcs, changesets };
  }, [query, servicesData, csData]);

  const dialect = (health?.dialect || "sqlite").toUpperCase();

  return (
    <header className="flex h-12 shrink-0 items-center justify-between gap-4 border-b border-line bg-bg-raised px-5">
      {/* Quick Search */}
      <div ref={wrapperRef} className="relative w-full max-w-sm">
        <div className="relative flex items-center">
          <SearchIcon className="pointer-events-none absolute left-2.5 h-3.5 w-3.5 text-t3" />
          <input
            ref={inputRef}
            type="text"
            value={query}
            onFocus={() => setDropdownOpen(true)}
            onChange={(e) => {
              setQuery(e.target.value);
              setDropdownOpen(true);
            }}
            placeholder="Search services, teams, ChangeSets..."
            className="w-full rounded-md border border-line bg-bg py-1.5 pl-8 pr-12 text-xs text-t1 placeholder:text-t3 transition-colors focus:border-line-strong"
          />
          <kbd className="pointer-events-none absolute right-2 rounded border border-line bg-bg-surface px-1.5 py-0.5 font-mono text-[9.5px] text-t3">
            ⌘K
          </kbd>
        </div>

        {dropdownOpen && (results.svcs.length > 0 || results.changesets.length > 0) && (
          <div className="absolute left-0 right-0 top-full z-40 mt-1.5 overflow-hidden rounded-lg border border-line-strong bg-bg-raised shadow-2xl">
            {results.svcs.length > 0 && (
              <div className="p-1.5">
                <p className="px-2 py-1 font-mono text-[9.5px] uppercase tracking-wider text-t3">
                  Services
                </p>
                {results.svcs.map((s) => (
                  <button
                    key={s.id}
                    type="button"
                    onClick={() => {
                      setDropdownOpen(false);
                      setQuery("");
                      navigate(`/services/${s.id}`);
                    }}
                    className="flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors hover:bg-bg-hover"
                  >
                    <span className="flex min-w-0 items-center gap-2">
                      <span
                        className="h-2 w-2 shrink-0 rounded-full"
                        style={{ backgroundColor: getNodeColor(s) }}
                      />
                      <span className="truncate font-mono text-t1">{s.name}</span>
                    </span>
                    <span className="shrink-0 text-[11px] text-t3">
                      {s.owner_team_name || s.language || s.kind || "service"}
                    </span>
                  </button>
                ))}
              </div>
            )}
            {results.changesets.length > 0 && (
              <div className="border-t border-line p-1.5">
                <p className="px-2 py-1 font-mono text-[9.5px] uppercase tracking-wider text-t3">
                  ChangeSets
                </p>
                {results.changesets.map((cs) => (
                  <button
                    key={cs.id}
                    type="button"
                    onClick={() => {
                      setDropdownOpen(false);
                      setQuery("");
                      navigate(`/changesets/${cs.id}`);
                    }}
                    className="flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors hover:bg-bg-hover"
                  >
                    <span className="truncate text-t1">{cs.title}</span>
                    <span className="shrink-0 font-mono text-[10px] text-amber">{cs.status}</span>
                  </button>
                ))}
              </div>
            )}
          </div>
        )}
      </div>

      {/* Right actions: /docs link, DB Dialect pill, + Register Service CTA */}
      <div className="flex shrink-0 items-center gap-2.5">
        <a
          href="/docs"
          target="_blank"
          rel="noreferrer"
          className="inline-flex items-center gap-1.5 rounded-md border border-line px-2.5 py-1 text-xs text-t2 transition-colors hover:border-line-strong hover:text-t1"
        >
          <span>API Docs</span>
          <ExternalLinkIcon className="h-3 w-3 text-t3" />
        </a>

        <span
          className={cn(
            "inline-flex items-center gap-1.5 rounded-md border px-2 py-1 font-mono text-[10px] font-medium tracking-wider",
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
        </span>

        <button
          type="button"
          onClick={onOpenRegisterService}
          className="inline-flex items-center gap-1.5 rounded-md bg-accent px-3 py-1.5 text-xs font-semibold text-bg transition-opacity hover:opacity-90"
        >
          <PlusIcon className="h-3.5 w-3.5" />
          <span>Register Service</span>
        </button>
      </div>
    </header>
  );
}
