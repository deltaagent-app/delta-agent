import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";
import {
  errorMessage,
  getPauseState,
  pausePlatform,
  resumePlatform,
  type Pause,
  type PauseState,
} from "./api";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { toast } from "../hooks/useToasts";
import { useServerEvents } from "./serverEvents";

/**
 * The instance's pause state, read once for the whole shell: the top
 * bar's control, the paused bar under it and the queue hints all read it here.
 * It refetches on `pause.updated` and on `resync`, and polls with the pages
 * while the event stream is down.
 */

interface PauseContextValue {
  /** null until the first read, and when the server has no pause routes. */
  state: PauseState | null;
  /** Takes a fresher state, such as a mutation's response. */
  apply: (state: PauseState) => void;
}

const PauseContext = createContext<PauseContextValue>({ state: null, apply: () => undefined });

export function PauseProvider({
  pollMs,
  children,
}: {
  pollMs: number;
  children: ReactNode;
}): ReactNode {
  const [nonce, setNonce] = useState(0);
  useServerEvents((event) => {
    if (event.type === "pause.updated" || event.type === "resync") setNonce((value) => value + 1);
  });
  const api = useApi((signal) => getPauseState(signal), [nonce], { pollMs });
  const { setData } = api;
  const apply = useCallback((state: PauseState) => setData(state), [setData]);
  const value = useMemo(() => ({ state: api.data, apply }), [api.data, apply]);
  return <PauseContext.Provider value={value}>{children}</PauseContext.Provider>;
}

export function usePause(): PauseContextValue {
  return useContext(PauseContext);
}

/** The project's own pause, apart from an instance-wide one. */
export function projectPause(state: PauseState | null, projectId: string | undefined): Pause | null {
  if (!state || !projectId) return null;
  return state.projects.find((pause) => pause.project_id === projectId) ?? null;
}

/** The pause that holds a project's work: the instance-wide one first. */
export function pauseHolding(state: PauseState | null, projectId: string | undefined): Pause | null {
  return state?.global ?? projectPause(state, projectId);
}

/** "from the CLI", for the paused bar and the settings history. */
export function pauseSourcePhrase(source: string | undefined): string {
  switch (source) {
    case "cli":
      return t("pause.source.cli");
    case "api":
      return t("pause.source.api");
    case "ui":
      return t("pause.source.ui");
    default:
      return source ? t("pause.source.other", { source }) : "";
  }
}

export interface PauseActions {
  /** Which scope a request is running for: "global", a project id, or null. */
  busy: string | null;
  pause: (target: PauseTarget, reason?: string) => Promise<boolean>;
  resume: (target: PauseTarget) => Promise<boolean>;
}

/** No projectId is the whole instance. */
export interface PauseTarget {
  projectId?: string;
  projectName?: string;
}

/** Pause and resume with the toast that says what changed. */
export function usePauseActions(): PauseActions {
  const { apply } = usePause();
  const [busy, setBusy] = useState<string | null>(null);

  const pause = useCallback(
    async (target: PauseTarget, reason?: string): Promise<boolean> => {
      const key = target.projectId ?? "global";
      setBusy(key);
      try {
        const note = reason?.trim();
        const next = await pausePlatform({
          project_id: target.projectId,
          reason: note || undefined,
        });
        apply(next);
        toast.success(
          target.projectId
            ? t("pause.toast.pausedProject", {
                name: target.projectName ?? t("pause.theProject"),
              })
            : t("pause.toast.pausedAll"),
        );
        return true;
      } catch (error) {
        toast.error(errorMessage(error));
        return false;
      } finally {
        setBusy(null);
      }
    },
    [apply],
  );

  const resume = useCallback(
    async (target: PauseTarget): Promise<boolean> => {
      const key = target.projectId ?? "global";
      setBusy(key);
      try {
        const next = await resumePlatform({ project_id: target.projectId });
        apply(next);
        if (target.projectId) {
          const name = target.projectName ?? t("pause.theProject");
          toast.success(
            next.global
              ? t("pause.toast.resumedProjectStillPaused", { name })
              : t("pause.toast.resumedProject", { name }),
          );
        } else {
          const still = next.projects.length;
          toast.success(
            still === 1
              ? t("pause.toast.resumedAllOneStays", {
                  name: next.projects[0].project_name ?? t("pause.oneProject"),
                })
              : still
                ? t("pause.toast.resumedAllSomeStay", { count: still })
                : t("pause.toast.resumedAll"),
          );
        }
        return true;
      } catch (error) {
        toast.error(errorMessage(error));
        return false;
      } finally {
        setBusy(null);
      }
    },
    [apply],
  );

  return { busy, pause, resume };
}
