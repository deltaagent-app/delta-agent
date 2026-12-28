import { errorDetailFor } from "../lib/api";
import { useSyncExternalStore } from "react";

export type ToastTone = "success" | "error" | "info";

/** A toast action: a link to another view, or a button that runs in place (Undo). */
export type ToastAction =
  | { to: string; label: string; onClick?: never }
  | { onClick: () => void; label: string; to?: never };

export interface ToastOptions {
  /** How long the toast stays, in milliseconds. */
  durationMs?: number;
  /**
   * Move keyboard focus to the action when the toast appears, so a keyboard
   * user can reach Undo before the window closes. Focus returns to where it
   * was (or to `returnFocus()`) when the toast goes away.
   */
  focusAction?: boolean;
  /** Where focus goes when the toast closes and the original element is gone. */
  returnFocus?: () => HTMLElement | null | undefined;
}

export interface ToastItem {
  id: number;
  tone: ToastTone;
  message: string;
  action?: ToastAction;
  focusAction?: boolean;
  returnFocus?: () => HTMLElement | null | undefined;
}

let toastState: ToastItem[] = [];
let nextId = 1;
const listeners = new Set<() => void>();
const timers = new Map<number, number>();

function emit(): void {
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

function getSnapshot(): ToastItem[] {
  return toastState;
}

function remove(id: number): void {
  const timer = timers.get(id);
  if (timer !== undefined) {
    window.clearTimeout(timer);
    timers.delete(id);
  }
  const next = toastState.filter((item) => item.id !== id);
  if (next.length === toastState.length) return;
  toastState = next;
  emit();
}

function push(
  tone: ToastTone,
  message: string,
  durationMs: number,
  action?: ToastAction,
  options: ToastOptions = {},
): number {
  const id = nextId++;
  toastState = [
    ...toastState,
    {
      id,
      tone,
      message,
      action,
      focusAction: options.focusAction,
      returnFocus: options.returnFocus,
    },
  ];
  emit();
  timers.set(
    id,
    window.setTimeout(() => remove(id), options.durationMs ?? durationMs),
  );
  return id;
}

export const toast = {
  success(message: string, action?: ToastAction, options?: ToastOptions): number {
    return push("success", message, 3200, action, options);
  },
  error(message: string, action?: ToastAction, options?: ToastOptions): number {
    // A failure with raw details behind it stays long enough to open them.
    return push("error", message, errorDetailFor(message) ? 12000 : 6000, action, options);
  },
  info(message: string, action?: ToastAction, options?: ToastOptions): number {
    return push("info", message, 3600, action, options);
  },
  clear(): void {
    for (const item of toastState) remove(item.id);
  },
  dismiss(id: number): void {
    remove(id);
  },
};

export function useToasts(): ToastItem[] {
  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
}
