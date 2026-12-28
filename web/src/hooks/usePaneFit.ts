import { useEffect, useRef, useState, type RefObject } from "react";
import { ApiError, setTerminalSize, type TerminalSize } from "../lib/api";
import { TERMINAL_SIZE_BOUNDS } from "../lib/terminalSize";

/** How long the view's size must hold still before the pane follows it. */
const SETTLE_MS = 500;

/**
 * Set once the server answers resize_unsupported (the herdr backend); the
 * runtime does not change while the page is open, so no view asks again.
 */
let resizeUnsupported = false;

/**
 * Keeps the pane of a task's latest run the size of the element that shows
 * it, in character cells measured from probe (a one-character span in the
 * terminal's font). The pane has one size and the last client to set it
 * wins, so this sends only when the element's own size changes (settled,
 * and different from what it last sent), never on a poll or re-render; an
 * attached terminal that resizes the pane meanwhile keeps its size until
 * this view changes size again or is reopened.
 *
 * Returns the size the pane was last given, or null.
 */
export function usePaneFit(
  taskId: string,
  enabled: boolean,
  viewRef: RefObject<HTMLElement | null>,
  probeRef: RefObject<HTMLElement | null>,
): TerminalSize | null {
  const [size, setSize] = useState<TerminalSize | null>(null);
  const lastSent = useRef<string>("");

  useEffect(() => {
    lastSent.current = "";
    setSize(null);
  }, [taskId]);

  useEffect(() => {
    const view = viewRef.current;
    if (!enabled || resizeUnsupported || !view || typeof ResizeObserver === "undefined") return;
    let timer = 0;
    let cancelled = false;

    const send = () => {
      const probe = probeRef.current;
      if (!probe || resizeUnsupported) return;
      const cell = probe.getBoundingClientRect();
      if (cell.width <= 0 || cell.height <= 0) return;
      const style = window.getComputedStyle(view);
      const padX = parseFloat(style.paddingLeft) + parseFloat(style.paddingRight);
      const padY = parseFloat(style.paddingTop) + parseFloat(style.paddingBottom);
      const b = TERMINAL_SIZE_BOUNDS;
      const cols = clamp(Math.floor((view.clientWidth - padX) / cell.width), b.minCols, b.maxCols);
      const rows = clamp(Math.floor((view.clientHeight - padY) / cell.height), b.minRows, b.maxRows);
      const key = `${rows}x${cols}`;
      if (key === lastSent.current) return;
      lastSent.current = key;
      setTerminalSize(taskId, { rows, cols }).then(
        (got) => {
          if (!cancelled) setSize(got);
        },
        (error: unknown) => {
          if (error instanceof ApiError && error.code === "resize_unsupported") {
            resizeUnsupported = true;
            return;
          }
          // Let the next size change try again; do not retry on a timer.
          if (lastSent.current === key) lastSent.current = "";
        },
      );
    };

    const observer = new ResizeObserver(() => {
      window.clearTimeout(timer);
      timer = window.setTimeout(send, SETTLE_MS);
    });
    observer.observe(view);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
      observer.disconnect();
    };
  }, [taskId, enabled, viewRef, probeRef]);

  return size;
}

function clamp(value: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, value));
}
