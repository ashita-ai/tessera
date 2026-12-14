import { useEffect, useId, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api } from "@/lib/api";
import { useSearchTerm } from "@/lib/useSearchTerm";
import { useChangeSets } from "@/lib/useChangeSets";
import { cn } from "@/lib/utils";
import { SearchIcon } from "@/components/shared/Icons";

export function QuickSearch() {
  const navigate = useNavigate();
  const [input, setInput] = useState("");
  const [open, setOpen] = useState(false);
  const [index, setIndex] = useState(0);
  const inputRef = useRef<HTMLInputElement>(null);
  const listId = useId();
  const term = useSearchTerm(input);
  const pending = useChangeSets("pending");
  const services = useQuery({
    queryKey: ["services", "quick-search", term],
    queryFn: () => api.listServices({ q: term || undefined, limit: 6 }),
    enabled: open,
    staleTime: 20_000,
    gcTime: 30_000,
  });
  const reviews = useQuery({
    queryKey: ["changesets", "quick-search", term],
    queryFn: () => api.listChangeSets({ q: term, limit: 4 }),
    enabled: open && !!term,
    staleTime: 20_000,
    gcTime: 30_000,
  });
  const results = term ? reviews.data?.changesets ?? [] : pending.changesets.slice(0, 3);
  const loading = input.trim() !== term || services.isLoading || (term ? reviews.isLoading : pending.isLoading);
  const failed = services.isError || (term ? reviews.isError : pending.isError);
  const options = loading ? [] : [
    ...(services.data?.services ?? []).map((service) => ({
      path: `/services/${service.id}`,
      label: service.name,
      hint: service.owner_team_name || service.language || service.kind || "service",
      group: "Services",
    })),
    ...results.map((review) => ({
      path: `/changesets/${review.id}`,
      label: review.title,
      hint: `${review.service_name} · ${review.status}`,
      group: term ? "ChangeSets" : "Pending ChangeSets",
    })),
  ];
  const selected = index < options.length ? index : 0;
  const activeId = open && options.length ? `${listId}-${selected}` : undefined;

  useEffect(() => {
    const shortcut = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k" && !document.querySelector('[aria-modal="true"]')) {
        event.preventDefault();
        inputRef.current?.focus();
        inputRef.current?.select();
      }
    };
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, []);

  useEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView({ block: "nearest" });
  }, [activeId]);

  const choose = (path: string) => {
    inputRef.current?.blur();
    setOpen(false);
    setInput("");
    navigate(path);
  };

  return (
    <div className="min-w-0 w-full max-w-md sm:relative">
      <div className="relative flex items-center">
        <SearchIcon className="pointer-events-none absolute left-2.5 h-4 w-4 text-t3" />
        <input
          ref={inputRef}
          role="combobox"
          aria-label="Search services, teams and ChangeSets"
          aria-autocomplete="list"
          aria-expanded={open}
          aria-controls={open ? listId : undefined}
          aria-activedescendant={activeId}
          autoComplete="off"
          placeholder="Search"
          value={input}
          onFocus={() => { setOpen(true); setIndex(0); }}
          onBlur={() => setOpen(false)}
          onChange={(event) => { setInput(event.target.value); setIndex(0); }}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "Escape") {
              event.currentTarget.blur();
            } else if (event.key === "Enter" && options[selected]) {
              event.preventDefault();
              choose(options[selected].path);
            } else if ((event.key === "ArrowUp" || event.key === "ArrowDown") && options.length) {
              event.preventDefault();
              const step = event.key === "ArrowDown" ? 1 : -1;
              setIndex((selected + step + options.length) % options.length);
            }
          }}
          className="h-9 w-full rounded-lg border border-line-strong bg-bg pl-9 pr-2 text-base text-t1 placeholder:text-t3 sm:pr-16 sm:text-xs"
        />
        <kbd className="pointer-events-none absolute right-2 hidden rounded border border-line bg-bg-surface px-1.5 py-0.5 font-mono text-2xs text-t3 sm:block">
          {navigator.platform.includes("Mac") ? "⌘K" : "Ctrl K"}
        </kbd>
      </div>
      {open && (
        <div
          className="fixed inset-x-2 top-14 z-40 max-h-[55dvh] overflow-y-auto rounded-xl border border-line-strong bg-bg-raised p-1.5 shadow-2xl sm:absolute sm:inset-x-0 sm:top-full sm:mt-2"
          onMouseDown={(event) => event.preventDefault()}
        >
          <div id={listId} role="listbox" aria-label="Search results">
            {options.map((option, i) => (
              <div key={option.path} role="presentation">
                {option.group !== options[i - 1]?.group && (
                  <p aria-hidden className="px-2 py-1 text-2xs font-semibold uppercase tracking-wider text-t3">{option.group}</p>
                )}
                <div
                  id={`${listId}-${i}`}
                  role="option"
                  aria-selected={selected === i}
                  aria-label={`${option.group}, ${option.label}, ${option.hint}`}
                  onClick={() => choose(option.path)}
                  className={cn(
                    "flex cursor-pointer items-center justify-between gap-2 rounded-md px-2 py-2.5 text-xs hover:bg-bg-hover",
                    selected === i ? "bg-accent-dim text-accent" : "text-t1",
                  )}
                >
                  <span className="truncate">{option.label}</span>
                  <span className="max-w-[50%] shrink-0 truncate text-2xs text-t2">{option.hint}</span>
                </div>
              </div>
            ))}
          </div>
          {(loading || failed || !options.length) && (
            <p role="status" className="p-2 text-xs text-t2">
              {loading ? "Searching…" : failed ? "Some search results are unavailable." : "No matching services or ChangeSets."}
            </p>
          )}
        </div>
      )}
    </div>
  );
}
