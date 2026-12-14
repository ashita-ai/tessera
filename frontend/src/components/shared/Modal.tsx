import { useEffect, useId, useRef, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { CloseIcon } from "./Icons";
import { cn } from "@/lib/utils";

interface ModalProps {
  open: boolean;
  onClose: () => void;
  pendingWrite?: boolean;
  title: string;
  subtitle?: string;
  size?: "sm" | "md" | "lg" | "xl";
  children: ReactNode;
}

const SIZE_CLASSES: Record<NonNullable<ModalProps["size"]>, string> = {
  sm: "max-w-md",
  md: "max-w-lg",
  lg: "max-w-2xl",
  xl: "max-w-4xl",
};

export function Modal({ open, onClose, pendingWrite, title, subtitle, size = "md", children }: ModalProps) {
  const label = useId();
  const panel = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const previous = document.activeElement;
    const root = panel.current;
    if (!root) return;
    if (!root.contains(previous)) root.focus();
    return () => {
      if (previous instanceof HTMLElement) previous.focus();
    };
  }, [open]);

  useEffect(() => {
    if (!open) return;
    // Disabling the submit button can otherwise leave focus on the page behind the dialog.
    if (pendingWrite && !panel.current?.contains(document.activeElement)) panel.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      const root = panel.current;
      if (!root || e.defaultPrevented) return;
      if (e.key === "Escape" && !pendingWrite) onClose();
      if (e.key !== "Tab") return;
      const controls = [...root.querySelectorAll<HTMLElement>(
        'button:enabled, a[href], input:enabled, select:enabled, textarea:enabled, [tabindex="0"]',
      )].filter((el) => el.tabIndex >= 0 && el.getClientRects().length);
      const first = controls[0] ?? root;
      const last = controls.at(-1) ?? root;
      if (!root.contains(document.activeElement) || document.activeElement === root ||
          document.activeElement === (e.shiftKey ? first : last)) {
        e.preventDefault();
        (e.shiftKey ? last : first).focus();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose, pendingWrite]);

  if (!open) return null;

  // Keep fixed dialogs out of transformed page containers. Otherwise the
  // scrolling page can clip the close button behind the mobile header.
  return createPortal(
    <div className="fixed inset-0 z-50 flex items-center justify-center p-4 [overflow-wrap:anywhere]">
      <div
        className="fixed inset-0 bg-black/70 backdrop-blur-sm transition-opacity"
        onClick={pendingWrite ? undefined : onClose}
      />
      <div
        ref={panel}
        tabIndex={-1}
        aria-labelledby={label}
        role="dialog"
        aria-modal="true"
        className={cn(
          "relative z-10 flex max-h-[90dvh] w-full flex-col overflow-hidden rounded-xl border border-line-strong bg-bg-raised shadow-2xl animate-enter",
          SIZE_CLASSES[size],
        )}
      >
        <div className="flex items-start justify-between gap-4 border-b border-line px-4 py-4 sm:px-5">
          <div className="min-w-0">
            <h2 id={label} className="text-base font-semibold text-t1">{title}</h2>
            {subtitle && <p className="mt-0.5 text-xs text-t3">{subtitle}</p>}
            {pendingWrite && (
              <p role="status" className="mt-2 text-xs text-t2">Request sent. Waiting for confirmation from Tessera.</p>
            )}
          </div>
          <button
            type="button"
            onClick={onClose}
            disabled={pendingWrite}
            className="-m-1.5 shrink-0 rounded-lg p-2.5 text-t2 transition-colors hover:bg-bg-hover hover:text-t1 disabled:opacity-40"
            aria-label="Close modal"
          >
            <CloseIcon className="h-4 w-4" />
          </button>
        </div>
        <div className="flex-1 overflow-y-auto px-4 py-4 sm:px-5">{children}</div>
      </div>
    </div>,
    document.body,
  );
}
