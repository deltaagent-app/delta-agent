import type { ReactNode } from "react";
import { useClock } from "../hooks/useClock";
import { formatRelative } from "../lib/format";

/**
 * "3m ago", kept current by the shared clock. Only this text renders when it
 * changes; the component around it does not.
 */
export function Ago({ iso }: { iso: string | undefined }): ReactNode {
  return useClock((now) => formatRelative(iso, now));
}

/**
 * Text that reads the clock, such as a sentence around a relative time or a
 * running duration. It renders when the text changes, not on every tick.
 */
export function ClockText({ text }: { text: (now: number) => string }): ReactNode {
  return useClock(text);
}
