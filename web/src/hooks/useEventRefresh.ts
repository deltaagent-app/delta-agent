import { useEffect, useRef, useState } from "react";
import type { ServerEvent } from "../lib/api";
import { useServerEvents } from "../lib/serverEvents";

/** Wait for a burst of events to settle before refetching; never wait longer than the max while they keep coming. */
export const EVENT_REFRESH_WAIT_MS = 250;
export const EVENT_REFRESH_MAX_WAIT_MS = 1_000;

/**
 * A debounced refresh counter fed only by the events `match` accepts.
 *
 * The stream has no replay, so `resync` always counts. Only the debounced
 * counter enters state: matching events that arrive before a render schedule
 * one refetch instead of re-rendering on every frame.
 */
export function useEventRefresh(
  match: (event: ServerEvent) => boolean,
  waitMs = EVENT_REFRESH_WAIT_MS,
  maxWaitMs = EVENT_REFRESH_MAX_WAIT_MS,
): number {
  const [nonce, setNonce] = useState(0);
  const matchRef = useRef(match);
  matchRef.current = match;
  const timerRef = useRef(0);
  const pendingSinceRef = useRef<number | null>(null);

  useEffect(() => () => window.clearTimeout(timerRef.current), []);

  useServerEvents((event) => {
    if (event.type !== "resync" && !matchRef.current(event)) return;
    const now = Date.now();
    pendingSinceRef.current ??= now;
    const due = Math.min(now + waitMs, pendingSinceRef.current + maxWaitMs);
    window.clearTimeout(timerRef.current);
    timerRef.current = window.setTimeout(() => {
      pendingSinceRef.current = null;
      setNonce((value) => value + 1);
    }, Math.max(0, due - now));
  });

  return nonce;
}
