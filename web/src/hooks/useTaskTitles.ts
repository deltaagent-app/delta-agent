import { useEffect, useMemo, useState } from "react";
import { getTaskTitles } from "../lib/api";

/**
 * Task titles for rows that only carry a task id (artifacts, schedules,
 * learnings), so a person reads "from Harden OAuth callback" instead of a
 * truncated id.
 *
 * Titles are cached for the session. Only the ids the caller asks for are
 * fetched, in the lightweight titles endpoint (at most 500 per request); an
 * id the server leaves out is remembered as unknown, and the caller falls
 * back to wording such as "a task".
 */

const titles = new Map<string, string>();
const unknown = new Set<string>();

const BATCH_LIMIT = 500;

async function fetchTitles(ids: string[]): Promise<void> {
  try {
    const { titles: found } = await getTaskTitles(ids);
    for (const id of ids) {
      const title = found[id];
      if (title !== undefined) {
        titles.set(id, title);
        unknown.delete(id);
      } else {
        unknown.add(id);
      }
    }
  } catch {
    // Titles are a convenience; the caller already has a fallback. Leave the
    // ids unresolved so a later render can try again.
  }
}

async function resolve(ids: string[]): Promise<void> {
  const missing = ids.filter((id) => !titles.has(id) && !unknown.has(id));
  if (!missing.length) return;
  const batches: Promise<void>[] = [];
  for (let start = 0; start < missing.length; start += BATCH_LIMIT) {
    batches.push(fetchTitles(missing.slice(start, start + BATCH_LIMIT)));
  }
  await Promise.all(batches);
}

/** Maps each resolvable task id to its title. Absent ids are still loading or unknown. */
export function useTaskTitles(ids: ReadonlyArray<string | null | undefined>): Map<string, string> {
  const key = useMemo(
    () => [...new Set(ids.filter((id): id is string => Boolean(id)))].sort().join("\n"),
    [ids],
  );
  const [version, setVersion] = useState(0);

  useEffect(() => {
    if (!key) return;
    let cancelled = false;
    void resolve(key.split("\n")).then(() => {
      if (!cancelled) setVersion((value) => value + 1);
    });
    return () => {
      cancelled = true;
    };
  }, [key]);

  return useMemo(() => {
    const result = new Map<string, string>();
    if (!key) return result;
    for (const id of key.split("\n")) {
      const title = titles.get(id);
      if (title) result.set(id, title);
    }
    return result;
    // version re-reads the module cache after a fetch lands.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, version]);
}
