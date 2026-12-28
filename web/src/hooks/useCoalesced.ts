import { useEffect, useRef, useState } from "react";

/**
 * Settles a value that changes in bursts to at most one update per interval
 * (trailing, so the last change always lands). Insights reads aggregate a
 * whole project, so they cannot refetch on every agent message.
 */
export function useCoalesced(value: number, intervalMs: number): number {
  const [settled, setSettled] = useState(value);
  const lastRef = useRef(0);
  useEffect(() => {
    if (value === settled) return;
    const wait = Math.max(0, lastRef.current + intervalMs - Date.now());
    const timer = window.setTimeout(() => {
      lastRef.current = Date.now();
      setSettled(value);
    }, wait);
    return () => window.clearTimeout(timer);
  }, [value, settled, intervalMs]);
  return settled;
}
