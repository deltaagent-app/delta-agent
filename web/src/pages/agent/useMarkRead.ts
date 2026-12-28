import { useEffect, useRef, useSyncExternalStore } from "react";
import { readThread, type AgentThreadView } from "../../lib/api";

function onVisibility(changed: () => void): () => void {
  document.addEventListener("visibilitychange", changed);
  return () => document.removeEventListener("visibilitychange", changed);
}

/**
 * Tells the server the person has the thread open while the window is visible.
 * The first visible look at it also takes off their own unread mark; later ones
 * only cover replies that arrive, so a mark made while it is open stays.
 */
export function useMarkRead(thread: AgentThreadView | null, enabled: boolean): void {
  const visible = useSyncExternalStore(onVisibility, () => document.visibilityState === "visible", () => false);
  const opened = useRef<string | undefined>(undefined);
  const id = thread?.id;
  const unread = Boolean(thread?.unread);
  const seq = thread?.messages.filter((message) => message.role === "assistant").at(-1)?.seq ?? 0;
  useEffect(() => {
    if (opened.current !== id) opened.current = undefined;
    if (!enabled || !id || !visible) return;
    const first = opened.current === undefined;
    opened.current = id;
    if (!unread) return;
    readThread(id, seq, first).catch(() => {
      // The mark stays; the next look tries again.
      if (first && opened.current === id) opened.current = undefined;
    });
  }, [enabled, id, visible, unread, seq]);
}
