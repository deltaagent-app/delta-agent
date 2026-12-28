import { useEffect, useRef, useState } from "react";

/**
 * Returns value once it has held still for waitMs, and at least every
 * maxWaitMs while it keeps changing, so a steady stream of changes still
 * lands. The first value is returned as is.
 */
export function useDebounced<T>(value: T, waitMs: number, maxWaitMs = Infinity): T {
  const [settled, setSettled] = useState(value);
  // When the oldest change not yet passed on arrived.
  const pendingSinceRef = useRef<number | null>(null);

  useEffect(() => {
    if (Object.is(value, settled)) {
      pendingSinceRef.current = null;
      return;
    }
    const now = Date.now();
    pendingSinceRef.current ??= now;
    const due = Math.min(now + waitMs, pendingSinceRef.current + maxWaitMs);
    const timer = window.setTimeout(() => {
      pendingSinceRef.current = null;
      setSettled(value);
    }, Math.max(0, due - now));
    return () => window.clearTimeout(timer);
  }, [value, settled, waitMs, maxWaitMs]);

  return settled;
}
