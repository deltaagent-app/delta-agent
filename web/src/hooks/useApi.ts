import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type Dispatch,
  type SetStateAction,
} from "react";
import { sameResponse } from "../lib/sameResponse";

export interface UseApiOptions {
  enabled?: boolean;
  pollMs?: number;
  /**
   * What the data belongs to, such as a project id. When it changes the hook
   * drops what it holds and loads afresh, rather than showing the previous
   * scope's data while the new read runs.
   */
  scope?: string;
}

export interface UseApiResult<T> {
  data: T | null;
  error: unknown;
  loading: boolean;
  refreshing: boolean;
  refresh: () => void;
  setData: Dispatch<SetStateAction<T | null>>;
}

/**
 * Small fetch hook: aborts superseded requests, keeps the last good data while
 * refreshing, and optionally polls when the event stream is unavailable.
 */
export function useApi<T>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  deps: readonly unknown[] = [],
  options: UseApiOptions = {},
): UseApiResult<T> {
  const { enabled = true, pollMs = 0, scope } = options;
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [loading, setLoading] = useState(enabled);
  const [refreshing, setRefreshing] = useState(false);
  const [nonce, setNonce] = useState(0);
  const [heldScope, setHeldScope] = useState(scope);
  if (heldScope !== scope) {
    // Adjusting state while rendering: React renders again before committing,
    // so the previous scope's data never reaches the screen.
    setHeldScope(scope);
    setData(null);
    setError(null);
    setLoading(enabled);
    setRefreshing(false);
  }

  const fetcherRef = useRef(fetcher);
  fetcherRef.current = fetcher;

  const dataRef = useRef<T | null>(data);
  dataRef.current = data;

  const applyData = useCallback<Dispatch<SetStateAction<T | null>>>((action) => {
    setData((previous) => {
      const next =
        typeof action === "function"
          ? (action as (current: T | null) => T | null)(previous)
          : action;
      if (sameResponse(previous, next)) return previous;
      dataRef.current = next;
      return next;
    });
  }, []);

  const abortRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      abortRef.current?.abort();
    };
  }, []);

  const load = useCallback(async (): Promise<void> => {
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;
    const hasData = dataRef.current !== null;
    if (hasData) setRefreshing(true);
    else setLoading(true);

    try {
      const next = await fetcherRef.current(controller.signal);
      if (controller.signal.aborted || !mountedRef.current) return;
      if (!sameResponse(dataRef.current, next)) {
        dataRef.current = next;
        setData(next);
      }
      setError(null);
    } catch (fetchError) {
      if (controller.signal.aborted || !mountedRef.current) return;
      setError(fetchError);
    } finally {
      if (!controller.signal.aborted && mountedRef.current) {
        setLoading(false);
        setRefreshing(false);
      }
    }
  }, []);

  const depsKey = JSON.stringify(deps);

  useEffect(() => {
    if (!enabled) {
      setLoading(false);
      return;
    }
    void load();
    return () => {
      abortRef.current?.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, nonce, depsKey, scope]);

  useEffect(() => {
    if (!enabled || !pollMs || pollMs <= 0) return;
    const interval = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      void load();
    }, pollMs);
    return () => window.clearInterval(interval);
  }, [enabled, pollMs, load, nonce, depsKey]);

  const refresh = useCallback(() => setNonce((value) => value + 1), []);

  // One object while nothing in it changed, so a consumer can hand the whole
  // result to a memoised child without re-rendering it on every render.
  return useMemo(
    () => ({ data, error, loading, refreshing, refresh, setData: applyData }),
    [data, error, loading, refreshing, refresh, applyData],
  );
}
