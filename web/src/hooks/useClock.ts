import { useSyncExternalStore } from "react";

/*
 * One clock for every relative time on screen. It ticks once a second while
 * anything reads it and stops when nothing does. A reader gets what its own
 * `read` makes of the time and renders only when that result changes, so
 * "3 hours ago" renders once an hour, not every second, and the page around
 * it does not render at all.
 */

const TICK_MS = 1000;
const listeners = new Set<() => void>();
let timer: number | undefined;
let clockNow = Date.now();

function tick(): void {
  clockNow = Date.now();
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (timer === undefined) {
    clockNow = Date.now();
    timer = window.setInterval(tick, TICK_MS);
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && timer !== undefined) {
      window.clearInterval(timer);
      timer = undefined;
    }
  };
}

function current(): number {
  // Nothing advances the clock while no one reads it: a first reader takes
  // the time itself rather than the moment the last one left.
  if (timer === undefined) clockNow = Date.now();
  return clockNow;
}

/**
 * What `read` makes of the current time, kept current. The component renders
 * only when the result changes (compared with Object.is), so return a string
 * or a number, not a new object.
 */
export function useClock<T>(read: (now: number) => T): T {
  return useSyncExternalStore(subscribe, () => read(current()));
}
