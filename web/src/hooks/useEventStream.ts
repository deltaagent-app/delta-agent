import { useEffect, useRef, useState } from "react";
import {
  API_BASE,
  isMockMode,
  SERVER_EVENT_TYPES,
  type ServerEvent,
} from "../lib/api";
import { loadMock } from "../lib/mockLoader";

export type StreamStatus = "connecting" | "open" | "reconnecting" | "offline";

export interface EventStreamState {
  status: StreamStatus;
  reconnect: () => void;
}

function parseEvent(event: MessageEvent<string>): ServerEvent | null {
  try {
    const parsed: unknown = JSON.parse(event.data);
    if (!parsed || typeof parsed !== "object") return null;
    const candidate = parsed as Partial<ServerEvent>;
    if (typeof candidate.type !== "string") return null;
    return candidate as ServerEvent;
  } catch {
    return null;
  }
}

function backoffMs(attempt: number): number {
  const base = Math.min(30_000, 1_000 * 2 ** Math.min(attempt, 5));
  const jitter = base * 0.15 * Math.random();
  return Math.round(base + jitter);
}

/**
 * SSE connection with Last-Event-ID tracking and exponential backoff.
 * EventSource cannot set headers, so a manual reconnect passes the cursor as a
 * query parameter (`last_event_id`) alongside the browser-managed header.
 */
export function useEventStream(onEvent?: (event: ServerEvent) => void): EventStreamState {
  const [status, setStatus] = useState<StreamStatus>("connecting");
  const [reconnectNonce, setReconnectNonce] = useState(0);
  const [mockMode] = useState(() => isMockMode());

  const handlerRef = useRef(onEvent);
  handlerRef.current = onEvent;
  const lastEventIdRef = useRef<string | null>(null);

  useEffect(() => {
    if (mockMode) {
      setStatus("connecting");
      let cancelled = false;
      const connectTimer = window.setTimeout(() => {
        if (cancelled) return;
        setStatus("open");
      }, 220);

      let unsubscribe = () => {};
      void loadMock().then(({ subscribeMockEvents }) => {
        if (cancelled) return;
        unsubscribe = subscribeMockEvents((event) => {
          if (cancelled) return;
          handlerRef.current?.(event);
        });
      });

      return () => {
        cancelled = true;
        window.clearTimeout(connectTimer);
        unsubscribe();
      };
    }

    let source: EventSource | null = null;
    let reconnectTimer = 0;
    let attempt = 0;
    let disposed = false;

    const dispatch = (raw: MessageEvent<string>) => {
      // Every frame goes straight to the hub: per-event React state in the
      // shell would re-render the whole app for a message of one task.
      if (raw.lastEventId) lastEventIdRef.current = raw.lastEventId;
      const event = parseEvent(raw);
      if (!event) return;
      handlerRef.current?.(event);
    };

    const connect = () => {
      if (disposed) return;
      setStatus(attempt === 0 ? "connecting" : attempt >= 3 ? "offline" : "reconnecting");

      const cursor = lastEventIdRef.current;
      const url = `${API_BASE}/api/events/stream${
        cursor ? `?last_event_id=${encodeURIComponent(cursor)}` : ""
      }`;

      source = new EventSource(url);

      source.onopen = () => {
        attempt = 0;
        setStatus("open");
      };

      source.onerror = () => {
        if (disposed) return;
        source?.close();
        source = null;
        attempt += 1;
        setStatus(attempt >= 3 ? "offline" : "reconnecting");
        const delay = backoffMs(attempt);
        window.clearTimeout(reconnectTimer);
        reconnectTimer = window.setTimeout(connect, delay);
      };

      // A disconnect before the first change still needs a resync cursor.
      source.addEventListener("ready", (event) => {
        if (event instanceof MessageEvent && event.lastEventId) lastEventIdRef.current = event.lastEventId;
      });

      for (const type of SERVER_EVENT_TYPES) {
        source.addEventListener(type, (event) => {
          if (event instanceof MessageEvent) dispatch(event as MessageEvent<string>);
        });
      }

      source.onmessage = (event) => {
        if (event instanceof MessageEvent) dispatch(event as MessageEvent<string>);
      };
    };

    const onOnline = () => {
      if (disposed) return;
      window.clearTimeout(reconnectTimer);
      source?.close();
      attempt = 0;
      connect();
    };

    connect();
    window.addEventListener("online", onOnline);

    return () => {
      disposed = true;
      window.clearTimeout(reconnectTimer);
      window.removeEventListener("online", onOnline);
      source?.close();
    };
  }, [mockMode, reconnectNonce]);

  const reconnect = (): void => {
    setReconnectNonce((value) => value + 1);
  };

  return { status, reconnect };
}
