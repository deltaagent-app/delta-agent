import { useCallback, useEffect, useState } from "react";

function read(storageKey: string | undefined): Set<string> {
  if (!storageKey) return new Set();
  try {
    const raw = window.localStorage.getItem(storageKey);
    const parsed: unknown = raw ? JSON.parse(raw) : [];
    return new Set(Array.isArray(parsed) ? parsed.filter((v) => typeof v === "string") : []);
  } catch {
    return new Set();
  }
}

function write(storageKey: string | undefined, collapsed: Set<string>): void {
  if (!storageKey) return;
  try {
    if (collapsed.size) window.localStorage.setItem(storageKey, JSON.stringify([...collapsed]));
    else window.localStorage.removeItem(storageKey);
  } catch {
    // A per-viewer convenience; losing it is harmless.
  }
}

export interface CollapsedGroups {
  collapsed: ReadonlySet<string>;
  toggle: (key: string) => void;
  /** Collapses (true) or expands (false) every key given. */
  setAll: (keys: readonly string[], collapse: boolean) => void;
}

/**
 * Which group keys are collapsed. Everything starts expanded. With a
 * storageKey the choice survives a reload (one localStorage entry per key, so
 * pass a project-scoped key); without one it lasts as long as the component.
 */
export function useCollapsedGroups(storageKey?: string): CollapsedGroups {
  const [state, setState] = useState(() => ({ key: storageKey, collapsed: read(storageKey) }));

  // Switching project switches the stored set.
  useEffect(() => {
    if (state.key !== storageKey) setState({ key: storageKey, collapsed: read(storageKey) });
  }, [state.key, storageKey]);

  const update = useCallback(
    (change: (next: Set<string>) => void) => {
      setState((current) => {
        const next = new Set(current.collapsed);
        change(next);
        write(current.key, next);
        return { key: current.key, collapsed: next };
      });
    },
    [],
  );

  const toggle = useCallback(
    (key: string) =>
      update((next) => {
        if (next.has(key)) next.delete(key);
        else next.add(key);
      }),
    [update],
  );

  const setAll = useCallback(
    (keys: readonly string[], collapse: boolean) =>
      update((next) => {
        for (const key of keys) {
          if (collapse) next.add(key);
          else next.delete(key);
        }
      }),
    [update],
  );

  return { collapsed: state.collapsed, toggle, setAll };
}
