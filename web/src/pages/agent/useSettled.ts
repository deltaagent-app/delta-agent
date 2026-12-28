import { useEffect, useState } from "react";

/** How long what takes another's place cannot be pressed: a click meant for the one before must not answer it (ms). */
const SETTLE_MS = 700;

/** True once the request has been on screen for a moment. */
export function useSettled(request: string): boolean {
  const [settled, setSettled] = useState("");
  useEffect(() => {
    const timer = window.setTimeout(() => setSettled(request), SETTLE_MS);
    return () => window.clearTimeout(timer);
  }, [request]);
  return settled === request;
}
