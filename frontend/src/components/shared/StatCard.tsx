import { Link } from "react-router-dom";
import { cn } from "@/lib/utils";

interface Props {
  label: string;
  value: string | number;
  sublabel?: string;
  alert?: boolean;
  warn?: boolean;
  href?: string;
  onClick?: () => void;
  valueClassName?: string;
}

export function StatCard({ label, value, sublabel, alert, warn, href, onClick, valueClassName }: Props) {
  const classes = cn(
    "flex min-w-0 flex-col justify-between gap-1 rounded-xl border px-3.5 py-3 transition-colors",
    alert
      ? "border-red/30 bg-red-dim hover:border-red/50"
      : warn
        ? "border-amber/30 bg-amber-dim hover:border-amber/50"
        : "border-line bg-bg-raised hover:border-accent/40",
  );

  const content = (
    <>
      <div className="flex items-center justify-between gap-2">
        <p className="text-xs font-medium text-t2">{label}</p>
        {alert && <span className="h-2 w-2 shrink-0 rounded-full bg-red" />}
        {!alert && warn && <span className="h-2 w-2 shrink-0 rounded-full bg-amber" />}
      </div>
      <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2">
        <p
          className={cn(
            "min-w-0 text-2xl font-semibold tabular-nums tracking-tight [overflow-wrap:anywhere]",
            alert ? "text-red" : warn ? "text-amber" : "text-t1",
            valueClassName,
          )}
        >
          {value}
        </p>
        {sublabel && <span className={cn("min-w-0 text-2xs [overflow-wrap:anywhere]", alert ? "text-red" : warn ? "text-amber" : "text-t3")}>{sublabel}</span>}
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
  if (onClick) {
    return (
      <button type="button" onClick={onClick} className={cn(classes, "w-full cursor-pointer text-left")}>
        {content}
      </button>
    );
  }
  return <div className={classes}>{content}</div>;
}
