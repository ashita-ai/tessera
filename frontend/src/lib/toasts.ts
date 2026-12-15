export type ToastTone = "success" | "error" | "info";

export interface ToastItem {
  id: number;
  title: string;
  description?: string;
  tone: ToastTone;
}

// Repeating an action renews its feedback. A routine confirmation should
// never evict an error before the user has had a chance to read it.
export function enqueueToast(items: ToastItem[], next: ToastItem): ToastItem[] {
  const queue = items.filter(item => item.tone !== next.tone ||
    item.title !== next.title || item.description !== next.description);
  queue.push(next);
  if (queue.length > 4) {
    const routine = queue.findIndex(item => item.tone !== "error");
    queue.splice(routine < 0 ? 0 : routine, 1);
  }
  return queue;
}
