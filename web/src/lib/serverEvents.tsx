import { createContext, useContext, useEffect, useLayoutEffect, useRef } from "react";
import type { ServerEvent } from "./api";

/**
 * Every SSE frame, one call each.
 *
 * The shell also keeps the latest event in React state, but React batches
 * updates: frames that arrive before the next render collapse into one, and a
 * consumer reading only `lastEvent` never sees the earlier ones. A turn's
 * final `message.appended` followed in the same batch by another task's event
 * was lost that way, leaving the reply missing until some later event. Code
 * that must react to each event subscribes here instead.
 */
export interface ServerEventHub {
  emit(event: ServerEvent): void;
  subscribe(listener: (event: ServerEvent) => void): () => void;
}

export function createServerEventHub(): ServerEventHub {
  const listeners = new Set<(event: ServerEvent) => void>();
  return {
    emit(event) {
      for (const listener of [...listeners]) listener(event);
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

const ServerEventsContext = createContext<ServerEventHub | null>(null);

export const ServerEventsProvider = ServerEventsContext.Provider;

/** Calls listener for every server event while the component is mounted. */
export function useServerEvents(listener: (event: ServerEvent) => void): void {
  const hub = useContext(ServerEventsContext);
  const listenerRef = useRef(listener);
  useLayoutEffect(() => {
    listenerRef.current = listener;
  });
  useEffect(() => {
    if (!hub) return;
    return hub.subscribe((event) => listenerRef.current(event));
  }, [hub]);
}
