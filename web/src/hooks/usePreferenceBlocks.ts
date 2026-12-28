import { getEffectivePreferences, type PreferenceBlock } from "../lib/api";
import { useServerEvents } from "../lib/serverEvents";
import { useApi } from "./useApi";

const NONE: PreferenceBlock[] = [];

/**
 * What the signed-in person blocked for work in a project ("" for work in
 * none), to mark in a picker; undefined until it is known. A mark is only a
 * notice, so a failed read marks nothing.
 */
export function usePreferenceBlocks(projectId = "", enabled = true): PreferenceBlock[] | undefined {
  const api = useApi((signal) => getEffectivePreferences(projectId, "", signal), [projectId], {
    enabled,
    scope: projectId,
  });
  const { refresh } = api;
  useServerEvents((event) => {
    if (enabled && (event.type === "settings.updated" || event.type === "resync")) refresh();
  });
  return api.data?.blocks ?? (api.error ? NONE : undefined);
}
