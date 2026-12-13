import { Link } from "react-router-dom";
import { cn } from "@/lib/utils";

interface Props {
  label: string;
  value: string | number;
  sublabel?: string;
  alert?: boolean;
  warn?: boolean;
  href?: string;
}

export function StatCard({ label, value, sublabel, alert, warn, href }: Props) {
  const classes = cn(
    "block rounded-lg border px-4 py-3 transition-colors",
    alert
      ? "border-red/25 bg-red-dim hover:border-red/40"
      : warn
        ? "border-amber/25 bg-amber-dim hover:border-amber/40"
        : "border-line bg-bg-raised hover:border-line-strong",
  );

  const content = (
    <>
      <div className="flex items-center justify-between gap-2">
        <p className="text-[11px] font-medium uppercase tracking-widest text-t3">{label}</p>
        {alert && <span className="h-1.5 w-1.5 rounded-full bg-red animate-pulse" />}
        {!alert && warn && <span className="h-1.5 w-1.5 rounded-full bg-amber" />}
      </div>
      <div className="mt-1 flex items-baseline justify-between gap-2">
        <p
          className={cn(
            "font-mono text-xl font-semibold tracking-tight",
            alert ? "text-red" : warn ? "text-amber" : "text-t1",
          )}
        >
          {value}
        </p>
        {sublabel && <span className="truncate font-mono text-[10px] text-t3">{sublabel}</span>}
      </div>
    </>
  );

  if (href) {
    return (
      <Link to={href} className={classes}>
        {content}
      </Link>
    );
  }
  return <div className={classes}>{content}</div>;
}
