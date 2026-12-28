import { useEffect, useRef } from "react";

export interface KeyBinding {
  /** A single key ("j") or a sequence separated by a space ("g d"). */
  keys: string;
  handler: (event: KeyboardEvent) => void;
  preventDefault?: boolean;
}

function isEditable(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
  if (target.isContentEditable) return true;
  if (target.closest('[contenteditable="true"]')) return true;
  return false;
}

export function hasOpenModal(): boolean {
  return Boolean(document.querySelector('dialog[open], [role="dialog"][aria-modal="true"]'));
}

function normalizeKey(event: KeyboardEvent): string | null {
  if (event.key === " ") return "space";
  if (event.key.length === 1) return event.key.toLowerCase();
  const named: Record<string, string> = {
    Escape: "escape",
    Enter: "enter",
    Tab: "tab",
    ArrowUp: "up",
    ArrowDown: "down",
    ArrowLeft: "left",
    ArrowRight: "right",
    Backspace: "backspace",
  };
  return named[event.key] ?? null;
}

/*
 * The key pressed before the current one, tracked once in the capture phase.
 * Several useKeyboard hooks listen at once (the shell's g-chords and a page's
 * single keys). A hook without g-chords must not take the second key of a
 * chord ("g a", "g l"), or it would run its own "a" and swallow the jump.
 */
let previousKey: { key: string; at: number } | null = null;
let currentKey: { key: string; at: number } | null = null;
let trackingKeys = false;

function trackKey(event: KeyboardEvent): void {
  const key =
    event.metaKey || event.ctrlKey || event.altKey || isEditable(event.target)
      ? null
      : normalizeKey(event);
  previousKey = currentKey;
  currentKey = key ? { key, at: Date.now() } : null;
}

function followsChordPrefix(): boolean {
  return previousKey?.key === "g" && Date.now() - previousKey.at < 900;
}

/**
 * Global keyboard bindings with support for two-key sequences.
 * Bindings are ignored while typing or while a modal is open.
 */
export function useKeyboard(bindings: KeyBinding[], enabled = true): void {
  const bindingsRef = useRef(bindings);
  bindingsRef.current = bindings;

  useEffect(() => {
    if (!enabled) return;
    if (!trackingKeys) {
      trackingKeys = true;
      document.addEventListener("keydown", trackKey, true);
    }
    let prefix: string | null = null;
    let prefixTimer = 0;

    const clearPrefix = () => {
      prefix = null;
      window.clearTimeout(prefixTimer);
    };

    const run = (binding: KeyBinding, event: KeyboardEvent) => {
      if (binding.preventDefault !== false) event.preventDefault();
      binding.handler(event);
    };

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return;
      if (event.metaKey || event.ctrlKey || event.altKey) return;
      if (hasOpenModal()) return;
      if (isEditable(event.target)) return;

      const key = normalizeKey(event);
      if (!key) return;

      if (
        !prefix &&
        followsChordPrefix() &&
        !bindingsRef.current.some((binding) => binding.keys.startsWith("g "))
      ) {
        return;
      }

      if (prefix) {
        const sequence = `${prefix} ${key}`;
        const sequenceBinding = bindingsRef.current.find(
          (binding) => binding.keys === sequence,
        );
        clearPrefix();
        if (sequenceBinding) {
          run(sequenceBinding, event);
          return;
        }
      }

      const direct = bindingsRef.current.find((binding) => binding.keys === key);
      if (direct) {
        run(direct, event);
        return;
      }

      if (bindingsRef.current.some((binding) => binding.keys.startsWith(`${key} `))) {
        prefix = key;
        window.clearTimeout(prefixTimer);
        prefixTimer = window.setTimeout(() => {
          prefix = null;
        }, 900);
        event.preventDefault();
      }
    };

    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("keydown", onKeyDown);
      window.clearTimeout(prefixTimer);
    };
  }, [enabled]);
}

export function focusTaskSearch(): boolean {
  const input = document.querySelector<HTMLInputElement>("[data-search-input]");
  if (!input) return false;
  input.focus();
  input.select();
  return true;
}

export function requestTaskSearchFocus(): void {
  try {
    window.sessionStorage.setItem("platform.focusSearch", "1");
  } catch {
    // Ignore storage access failures.
  }
}

export function consumeTaskSearchFocus(): boolean {
  try {
    return window.sessionStorage.getItem("platform.focusSearch") === "1";
  } catch {
    return false;
  }
}

export function clearTaskSearchFocus(): void {
  try {
    window.sessionStorage.removeItem("platform.focusSearch");
  } catch {
    // Ignore storage access failures.
  }
}

export function isTypingTarget(target: EventTarget | null): boolean {
  return isEditable(target);
}
