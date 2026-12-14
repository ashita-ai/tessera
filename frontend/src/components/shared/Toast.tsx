import { createContext, useCallback, useContext, useState, type ReactNode } from "react";
import { CheckIcon, AlertIcon, CloseIcon } from "./Icons";
import { cn } from "@/lib/utils";

type ToastTone = "success" | "error" | "info";

interface ToastItem {
  id: number;
  title: string;
  description?: string;
  tone: ToastTone;
}

interface ToastContextValue {
  push: (title: string, opts?: { description?: string; tone?: ToastTone }) => void;
  success: (title: string, description?: string) => void;
  error: (title: string, description?: string) => void;
  info: (title: string, description?: string) => void;
}

const ToastContext = createContext<ToastContextValue | null>(null);

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([]);

  const dismiss = useCallback((id: number) => {
    setItems((prev) => prev.filter((t) => t.id !== id));
  }, []);

  const push = useCallback(
    (title: string, opts?: { description?: string; tone?: ToastTone }) => {
      const id = Date.now() + Math.floor(Math.random() * 1000);
      const tone = opts?.tone ?? "info";
      setItems((prev) => [...prev.slice(-3), { id, title, description: opts?.description, tone }]);
      window.setTimeout(() => dismiss(id), tone === "error" ? 6500 : 4200);
    },
    [dismiss],
  );

  const value: ToastContextValue = {
    push,
    success: (title, description) => push(title, { description, tone: "success" }),
    error: (title, description) => push(title, { description, tone: "error" }),
    info: (title, description) => push(title, { description, tone: "info" }),
  };

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div className="pointer-events-none fixed bottom-4 right-4 z-[60] flex w-80 max-w-[calc(100vw-2rem)] flex-col gap-2">
        {items.map((item) => (
          <div
            key={item.id}
            role={item.tone === "error" ? "alert" : "status"}
            className={cn(
              "pointer-events-auto flex items-start gap-2.5 rounded-xl border px-3.5 py-3 shadow-2xl animate-enter [overflow-wrap:anywhere]",
              item.tone === "success"
                ? "border-green/30 bg-bg-raised text-t1"
                : item.tone === "error"
                  ? "border-red/35 bg-bg-raised text-t1"
                  : "border-accent/30 bg-bg-raised text-t1",
            )}
          >
            <div
              className={cn(
                "mt-0.5 flex h-4 w-4 shrink-0 items-center justify-center rounded-full",
                item.tone === "success"
                  ? "bg-green/15 text-green"
                  : item.tone === "error"
                    ? "bg-red-dim text-red"
                    : "bg-accent-dim text-accent",
              )}
            >
              {item.tone === "error" ? (
                <AlertIcon className="h-3 w-3" />
              ) : (
                <CheckIcon className="h-3 w-3" />
              )}
            </div>
            <div className="min-w-0 flex-1">
              <p className="text-sm font-medium text-t1">{item.title}</p>
              {item.description && (
                <p className="mt-0.5 break-words text-xs text-t2">{item.description}</p>
              )}
            </div>
            <button
              type="button"
              onClick={() => dismiss(item.id)}
              className="-m-1.5 rounded-md p-1.5 text-t3 hover:bg-bg-hover hover:text-t1"
              aria-label="Dismiss"
            >
              <CloseIcon className="h-3.5 w-3.5" />
            </button>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}

export function useToast(): ToastContextValue {
  const ctx = useContext(ToastContext);
  if (!ctx) {
    throw new Error("useToast must be used within ToastProvider");
  }
  return ctx;
}
