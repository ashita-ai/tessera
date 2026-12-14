import { Link } from "react-router-dom";
import { CopyIcon, PulseIcon } from "@/components/shared/Icons";
import { useToast } from "@/components/shared/Toast";
import { TRACE_REFRESH_SECONDS, traceSettings, traceStatus, type MapTraffic } from "@/lib/traceSetup";

interface Props {
  traffic?: MapTraffic;
  manifests: boolean;
  onWatch: (watching: boolean) => void;
}

export function ExploreTraces({ traffic, manifests, onWatch }: Props) {
  const toast = useToast();
  const settings = traceSettings(window.location.origin);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(settings);
      toast.success("Trace settings copied");
    } catch {
      toast.error("Clipboard unavailable", "Select the two lines and copy them manually.");
    }
  };

  return (
    <details onToggle={(event) => onWatch(event.currentTarget.open)}>
      <summary className="w-fit cursor-pointer py-1 font-medium text-accent">
        Connect local traces
      </summary>
      <div className="mt-1 space-y-2 rounded-lg border border-line bg-bg p-3">
        <p>
          Set these environment variables on each instrumented app running on this machine.
          Set <code>OTEL_SERVICE_NAME</code> to its name on the map, restart it and make a request between services.
        </p>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <pre className="min-w-0 select-all whitespace-pre-wrap break-all text-[11px] text-t1">{settings}</pre>
          <button
            type="button"
            onClick={copy}
            className="inline-flex items-center gap-1 rounded border border-line-strong px-2 py-1 text-accent hover:border-accent"
          >
            <CopyIcon className="h-3 w-3" />
            Copy settings
          </button>
        </div>
        {manifests && (
          <p>
            Pods cannot reach this loopback address directly. For cluster traffic, use a reachable Tessera server
            and include the Kubernetes namespace and workload name on spans.
          </p>
        )}
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span role="status" className="inline-flex items-center gap-1.5">
            <PulseIcon className="h-3.5 w-3.5 shrink-0 text-accent" />
            {traceStatus(traffic)} · Refreshes every {TRACE_REFRESH_SECONDS} seconds
          </span>
          <Link className="text-accent hover:underline" to="/discovery#otlp">Collector settings and test traces &rarr;</Link>
        </div>
        {traffic && traffic.serverRequests > 0 && traffic.edgeCalls === 0 && (
          <p>To identify callers, instrument the client too and propagate trace context with each request.</p>
        )}
      </div>
    </details>
  );
}
