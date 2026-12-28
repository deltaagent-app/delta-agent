import { useMemo } from "react";
import { listThreads } from "../lib/api";
import { useApi } from "./useApi";
import type { StreamStatus } from "./useEventStream";
import { useEventRefresh } from "./useEventRefresh";

/**
 * The threads that need the person, of every agent: the inbox's filter does not
 * narrow them. Read once for the whole app, so the mode switch and a thread's
 * way back say the same. They are all on the first page, whatever its limit.
 */
export function useWaitingThreads(user: string | undefined, streamStatus: StreamStatus): ReadonlySet<string> {
  const changed = useEventRefresh((event) => event.type === "thread.updated");
  const threads = useApi((signal) => listThreads({ limit: 1 }, signal), [changed, user], {
    pollMs: streamStatus === "open" ? 0 : 15_000,
  });
  return useMemo(
    () => new Set(threads.data?.threads.filter((thread) => thread.state === "needs_you").map((thread) => thread.id)),
    [threads.data],
  );
}
