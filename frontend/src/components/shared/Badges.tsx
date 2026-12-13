import { cn, nodeKindColor, nodeKindLabel, normalizeNodeKind, protocolColor, protocolLabel } from "@/lib/utils";

export function NodeKindBadge({ kind, className }: { kind?: string; className?: string }) {
  const k = normalizeNodeKind(kind);
  const color = nodeKindColor(k);
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium uppercase tracking-wider",
        className,
      )}
      style={{
        borderColor: `${color}40`,
        backgroundColor: `${color}14`,
        color,
      }}
    >
      {k === "database" ? (
        <svg className="h-2.5 w-2.5 shrink-0" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.2">
          <ellipse cx="6" cy="2.6" rx="4" ry="1.5" />
          <path d="M2 2.6v6.8c0 .83 1.79 1.5 4 1.5s4-.67 4-1.5V2.6" />
          <path d="M2 6c0 .83 1.79 1.5 4 1.5s4-.67 4-1.5" />
        </svg>
      ) : k === "queue" ? (
        <svg className="h-2.5 w-2.5 shrink-0" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.2">
          <path d="M6 1L10.5 3.5V8.5L6 11L1.5 8.5V3.5Z" />
        </svg>
      ) : k === "external" ? (
        <svg className="h-2.5 w-2.5 shrink-0" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.2">
          <circle cx="6" cy="6" r="4.5" strokeDasharray="2 1.5" />
          <path d="M1.5 6h9" />
        </svg>
      ) : (
        <span className="h-1.5 w-1.5 rounded-full" style={{ backgroundColor: color }} />
      )}
      {nodeKindLabel(k)}
    </span>
  );
}

export function LanguageBadge({ language, className }: { language?: string; className?: string }) {
  if (!language) return null;
  return (
    <span
      className={cn(
        "inline-flex items-center rounded border border-line-strong bg-bg-surface px-1.5 py-0.5 font-mono text-[10px] text-t2",
        className,
      )}
    >
      {language}
    </span>
  );
}

export function ProtocolBadge({ protocol, className }: { protocol: string; className?: string }) {
  const color = protocolColor(protocol);
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium uppercase tracking-wider",
        className,
      )}
      style={{
        borderColor: `${color}38`,
        backgroundColor: `${color}12`,
        color,
      }}
    >
      <span className="h-1.5 w-1.5 rounded-full" style={{ backgroundColor: color }} />
      {protocolLabel(protocol)}
    </span>
  );
}

export function TierBadge({ tier, className }: { tier?: string; className?: string }) {
  const t = (tier || "standard").toLowerCase();
  const styles =
    t === "critical"
      ? "border-red/30 bg-red-dim text-red"
      : t === "internal"
        ? "border-line bg-bg-surface text-t3"
        : "border-line-strong bg-bg-surface text-t2";
  return (
    <span
      className={cn(
        "inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase tracking-wider",
        styles,
        className,
      )}
    >
      {t}
    </span>
  );
}

export function StatusBadge({ status, className }: { status: string; className?: string }) {
  const s = status.toLowerCase();
  const styles =
    s === "published" || s === "approved" || s === "active" || s === "ok" || s === "success"
      ? "border-green/30 bg-green/10 text-green"
      : s === "pending" || s === "migrating" || s === "unverified" || s === "syncing"
        ? "border-amber/30 bg-amber-dim text-amber"
        : s === "blocked" || s === "rejected" || s === "failed" || s === "error" || s === "revoked"
          ? "border-red/30 bg-red-dim text-red"
          : "border-line-strong bg-bg-surface text-t2";
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1.5 rounded border px-2 py-0.5 font-mono text-[10px] font-medium uppercase tracking-wider",
        styles,
        className,
      )}
    >
      <span
        className={cn(
          "h-1.5 w-1.5 rounded-full",
          s === "published" || s === "approved" || s === "active" || s === "ok" || s === "success"
            ? "bg-green"
            : s === "pending" || s === "migrating" || s === "unverified" || s === "syncing"
              ? "bg-amber"
              : s === "blocked" || s === "rejected" || s === "failed" || s === "error" || s === "revoked"
                ? "bg-red"
                : "bg-t3",
        )}
      />
      {status}
    </span>
  );
}

export function SeverityBadge({ severity, className }: { severity: string; className?: string }) {
  const s = severity.toLowerCase();
  const styles =
    s === "breaking" || s === "danger"
      ? "border-red/30 bg-red-dim text-red"
      : s === "warning"
        ? "border-amber/30 bg-amber-dim text-amber"
        : "border-accent/25 bg-accent-dim text-accent";
  return (
    <span
      className={cn(
        "inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium uppercase tracking-wider",
        styles,
        className,
      )}
    >
      {s}
    </span>
  );
}

export function SourceBadge({ source, className }: { source: string; className?: string }) {
  const s = source.toLowerCase();
  const styles =
    s === "otlp"
      ? "border-accent/30 bg-accent-dim text-accent"
      : s === "declared"
        ? "border-line-strong bg-bg-surface text-t2"
        : "border-purple-400/30 bg-purple-400/10 text-purple-300";
  return (
    <span
      className={cn(
        "inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase tracking-wider",
        styles,
        className,
      )}
    >
      {s}
    </span>
  );
}

export function DirectionBadge({ direction, className }: { direction?: string; className?: string }) {
  if (!direction) return null;
  const d = direction.toLowerCase();
  const color =
    d === "wire"
      ? "border-indigo-400/30 bg-indigo-400/10 text-indigo-300"
      : d === "slo"
        ? "border-amber/30 bg-amber-dim text-amber"
        : d === "auth"
          ? "border-red/30 bg-red-dim text-red"
          : d === "request"
            ? "border-sky-400/30 bg-sky-400/10 text-sky-300"
            : d === "response"
              ? "border-emerald-400/30 bg-emerald-400/10 text-emerald-300"
              : "border-line bg-bg-surface text-t2";
  return (
    <span
      className={cn(
        "inline-flex items-center rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase tracking-wider",
        color,
        className,
      )}
    >
      {d}
    </span>
  );
}

export function MethodBadge({ method, className }: { method: string; className?: string }) {
  const m = method.toUpperCase();
  const styles =
    m === "GET" || m === "QUERY"
      ? "bg-accent-dim text-accent border-accent/25"
      : m === "POST" || m === "MUTATION"
        ? "bg-indigo-400/10 text-indigo-300 border-indigo-400/25"
        : m === "PUT" || m === "PATCH"
          ? "bg-amber-dim text-amber border-amber/25"
          : m === "DELETE"
            ? "bg-red-dim text-red border-red/25"
            : m === "RPC"
              ? "bg-purple-400/10 text-purple-300 border-purple-400/25"
              : "bg-bg-surface text-t2 border-line";
  return (
    <span
      className={cn(
        "inline-flex min-w-[48px] justify-center rounded border px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase tracking-wider",
        styles,
        className,
      )}
    >
      {m}
    </span>
  );
}
