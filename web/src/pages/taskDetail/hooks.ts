import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import {
  errorCode,
  getPullRequestTarget,
  getTask,
  getTaskArtifacts,
  getTaskBranch,
  getTaskLearnings,
  listSchedules,
  listTriggers,
  type PullRequestTarget,
  type Task,
  type TaskBranch,
} from "../../lib/api";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { unfold } from "../../components/StepRun";
import {
  belongsToTask,
  isArtifactEvent,
  isLearningEvent,
} from "../../lib/eventRouting";
import type { DetailTab } from "./actions";

/** The rail and its tab swap at this width; keep in sync with task.css. */
const WIDE_QUERY = "(min-width: 1100px)";

/** Related tasks whose titles are fetched; the rest read "another task". */
const RELATION_TITLE_LIMIT = 12;

export function prefersReducedMotion(): boolean {
  return (
    typeof window !== "undefined" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches
  );
}

/** Rail and Details: keep in sync with WIDE_QUERY. */
export function useWide(): boolean {
  const [wide, setWide] = useState(() =>
    typeof window === "undefined" ? true : window.matchMedia(WIDE_QUERY).matches,
  );
  useEffect(() => {
    const query = window.matchMedia(WIDE_QUERY);
    const sync = () => setWide(query.matches);
    sync();
    query.addEventListener("change", sync);
    return () => query.removeEventListener("change", sync);
  }, []);
  return wide;
}

/**
 * Sets --task-top on the page to its distance from the top of the document, so
 * the page fills exactly what is left of the viewport whatever the shell puts
 * above it.
 */
export function usePageTop(ref: { current: HTMLElement | null }, ready: boolean): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return undefined;
    const sync = () => {
      const top = element.getBoundingClientRect().top + window.scrollY;
      element.style.setProperty("--task-top", `${Math.max(0, Math.round(top))}px`);
    };
    sync();
    window.addEventListener("resize", sync);
    // A shell notice (the paused bar) or the floating usage bar can come and
    // go while the page is open.
    const notices = document.getElementById("shell-notices");
    const usage = document.getElementById("usage-float");
    const observer = typeof ResizeObserver !== "undefined" ? new ResizeObserver(sync) : null;
    if (notices) observer?.observe(notices);
    if (usage) observer?.observe(usage);
    return () => {
      window.removeEventListener("resize", sync);
      observer?.disconnect();
    };
  }, [ref, ready]);
}

/**
 * What the rail shows beside the task itself: the learnings it proposed, the
 * artifacts it published, and the schedule or trigger that created it.
 */
export function useTaskExtras(id: string, task: Task | null) {
  // A schedule or trigger's own configuration has no SSE event; only a
  // resync can change the names a task shows from those lists.
  const configRefresh = useEventRefresh(() => false);
  const learningRefresh = useEventRefresh(
    (event) => isLearningEvent(event) && belongsToTask(event, id),
  );
  const artifactRefresh = useEventRefresh(
    (event) => isArtifactEvent(event) && belongsToTask(event, id),
  );
  const schedulesApi = useApi((signal) => listSchedules(signal), [configRefresh], {
    enabled: Boolean(task?.schedule_id),
  });
  const triggersApi = useApi((signal) => listTriggers(signal), [configRefresh], {
    enabled: Boolean(task?.trigger_id),
  });
  const learningsApi = useApi(
    (signal) => getTaskLearnings(id, "proposed", signal),
    [id, learningRefresh, task?.status],
    {
      enabled:
        Boolean(task) &&
        ["review", "waiting", "needs_input", "stopped", "done", "failed"].includes(
          task?.status ?? "",
        ),
    },
  );
  const proposedLearnings = learningsApi.data?.learnings ?? [];
  const artifactsApi = useApi((signal) => getTaskArtifacts(id, signal), [id, artifactRefresh], {
    enabled: Boolean(task),
  });
  const taskArtifacts = artifactsApi.data?.artifacts ?? [];
  const taskSchedule = task?.schedule_id
    ? (schedulesApi.data?.schedules ?? []).find(
        (schedule) => schedule.id === task.schedule_id,
      )
    : undefined;
  const taskTrigger = task?.trigger_id
    ? (triggersApi.data?.triggers ?? []).find((trigger) => trigger.id === task.trigger_id)
    : undefined;
  return {
    proposedLearnings,
    refreshLearnings: learningsApi.refresh,
    taskArtifacts,
    taskSchedule,
    taskTrigger,
  };
}

/**
 * The action bar stays pinned above the scroller while the header (title and
 * meta) scrolls away. Once all of the header has gone, the action bar also
 * carries the title and status.
 */
export function useCollapsingHeader(
  scrollRef: RefObject<HTMLDivElement | null>,
  sentinelRef: RefObject<HTMLDivElement | null>,
  hasTask: boolean,
): boolean {
  const [collapsed, setCollapsed] = useState(false);
  useEffect(() => {
    const root = scrollRef.current;
    const sentinel = sentinelRef.current;
    if (!root || !sentinel) return undefined;
    const rootTop = (entry: IntersectionObserverEntry) =>
      entry.rootBounds?.top ?? root.getBoundingClientRect().top;
    const headerObserver = new IntersectionObserver(
      ([entry]) => {
        if (!entry) return;
        setCollapsed(!entry.isIntersecting && entry.boundingClientRect.top < rootTop(entry));
      },
      { root, threshold: 0 },
    );
    headerObserver.observe(sentinel);
    return () => {
      headerObserver.disconnect();
    };
  }, [hasTask]);
  return collapsed;
}

/**
 * Switching tabs keeps the header as it was: a collapsed header stays
 * collapsed and the new panel starts at its top.
 */
export function useTabKeepsHeader(
  tab: DetailTab,
  scrollRef: RefObject<HTMLDivElement | null>,
  sentinelRef: RefObject<HTMLDivElement | null>,
): void {
  const shownTabRef = useRef(tab);
  useLayoutEffect(() => {
    if (shownTabRef.current === tab) return;
    shownTabRef.current = tab;
    // The conversation brings its own tail into view when it mounts; clamping
    // it to the top here would fight that.
    if (tab === "conversation") return;
    const root = scrollRef.current;
    const sentinel = sentinelRef.current;
    if (!root || !sentinel) return;
    const limit =
      sentinel.getBoundingClientRect().top - root.getBoundingClientRect().top + root.scrollTop;
    if (root.scrollTop > limit) root.scrollTop = Math.ceil(limit) + 1;
  }, [tab]);
}

/**
 * Related tasks are named by title. A task that cannot be read (removed,
 * another project) reads "another task".
 */
export function useRelationTitles(task: Task | null): (relationId: string) => string | undefined {
  const relationKey = task
    ? [task.parent_id, task.depends_on, ...(task.children ?? [])].filter(Boolean).join(",")
    : "";
  const relationsApi = useApi(
    async (signal) => {
      const ids = Array.from(new Set(relationKey.split(",").filter(Boolean))).slice(
        0,
        RELATION_TITLE_LIMIT,
      );
      const pairs = await Promise.all(
        ids.map((relationId) =>
          getTask(relationId, signal)
            .then((related) => [relationId, related.title] as const)
            .catch(() => [relationId, ""] as const),
        ),
      );
      return new Map<string, string>(pairs);
    },
    [relationKey],
    { enabled: relationKey !== "" },
  );
  // Stable while the titles are, so the memoised rail panels that take it
  // do not render on every render of the page.
  const titles = relationsApi.data;
  return useCallback((relationId: string) => titles?.get(relationId) || undefined, [titles]);
}

/** A #msg- link opens the conversation and brings that message into view, once. */
export function useMessageAnchor(
  hash: string,
  messageCount: number,
  setTab: (tab: DetailTab) => void,
): void {
  const scrolledHashRef = useRef<string | null>(null);

  useEffect(() => {
    if (!hash.startsWith("#msg-")) return;
    setTab("conversation");
  }, [hash]);

  useEffect(() => {
    if (!hash.startsWith("#msg-")) return;
    if (scrolledHashRef.current === hash) return;
    const target = decodeURIComponent(hash.slice(1));
    const timer = window.setTimeout(() => {
      const element = document.getElementById(target);
      if (!element) return;
      scrolledHashRef.current = hash;
      unfold(element);
      element.scrollIntoView({ block: "center" });
      element.classList.add("message-anchor--flash");
      window.setTimeout(() => element.classList.remove("message-anchor--flash"), 1800);
    }, 80);
    return () => window.clearTimeout(timer);
  }, [hash, messageCount]);
}

/**
 * A push for a held agent opens /tasks/<id>#approval: bring the approval
 * bar into view and put focus on its first option, once per arrival.
 */
export function useApprovalFocus({
  approvalHash,
  heldNow,
  approvalDialog,
  tab,
  setTab,
}: {
  approvalHash: boolean;
  heldNow: boolean;
  /** The dialog can arrive after the status: look for the bar again then. */
  approvalDialog: string;
  tab: DetailTab;
  setTab: (tab: DetailTab) => void;
}): void {
  const approvalFocusedRef = useRef(false);
  useEffect(() => {
    if (!approvalHash) {
      approvalFocusedRef.current = false;
      return;
    }
    if (approvalFocusedRef.current || !heldNow) return;
    if (tab !== "conversation") {
      setTab("conversation");
      return;
    }
    const frame = window.requestAnimationFrame(() => {
      const bar = document.querySelector<HTMLElement>(".task-dock :is(.approval, .sandbox-ask)");
      if (!bar) return;
      approvalFocusedRef.current = true;
      bar.scrollIntoView({ block: "nearest" });
      const target =
        bar.querySelector<HTMLElement>('.dialog-option__button:not([aria-disabled="true"])') ??
        bar.querySelector<HTMLElement>(".approval__question") ??
        // A question of the sandbox itself: no answer is a stray Enter away.
        (bar.matches(".sandbox-ask") ? bar : null);
      target?.focus({ preventScroll: true });
    });
    return () => window.cancelAnimationFrame(frame);
  }, [approvalHash, heldNow, approvalDialog, tab]);
}

/**
 * Where Open PR / Open MR would go: the remote, the provider its host names
 * and which CLIs are installed. Read-only on the server; refetch() when the
 * dialog opens so a CLI installed meanwhile shows up.
 */
export function usePullRequestTarget(
  id: string,
  targetBranch: string | undefined,
  wanted: boolean,
): {
  target: PullRequestTarget | null;
  /** The answer is in, also when it is that nothing could be read. */
  settled: boolean;
  /** keep: what is known stays until the new answer is in. */
  refetch: (keep?: boolean) => void;
} {
  const [prTarget, setPrTarget] = useState<PullRequestTarget | null>(null);
  const [answered, setAnswered] = useState("");
  const [prTargetSeq, setPrTargetSeq] = useState(0);
  useEffect(() => {
    if (!targetBranch || !wanted) {
      setPrTarget(null);
      return;
    }
    const controller = new AbortController();
    getPullRequestTarget(id, controller.signal)
      .then(setPrTarget)
      .catch(() => {
        if (!controller.signal.aborted) setPrTarget(null);
      })
      .finally(() => {
        if (!controller.signal.aborted) setAnswered(`${id} ${targetBranch}`);
      });
    return () => controller.abort();
  }, [id, targetBranch, prTargetSeq, wanted]);
  return {
    target: prTarget,
    settled: !targetBranch || !wanted || answered === `${id} ${targetBranch}`,
    refetch: (keep = false) => {
      if (!keep) setPrTarget(null);
      setPrTargetSeq((value) => value + 1);
    },
  };
}

/**
 * The branch the task worked on compared with its base: a worktree branch,
 * or the branch the shared checkout had checked out. Null when there is
 * none (it ran on the base itself) or it was deleted. Refetched when the
 * task or its run changes (stamp: a turn settling, a merge, a cleanup) and
 * after refetch().
 */
export function useTaskBranch(
  id: string,
  targetBranch: string | undefined,
  branchStamp: string,
): {
  taskBranch: TaskBranch | null;
  /** The first answer for this branch is in, also when it is that there is none. */
  settled: boolean;
  refetch: () => void;
} {
  const [taskBranch, setTaskBranch] = useState<TaskBranch | null>(null);
  const [answered, setAnswered] = useState("");
  const [taskBranchSeq, setTaskBranchSeq] = useState(0);
  useEffect(() => {
    if (!targetBranch) {
      setTaskBranch(null);
      return;
    }
    const controller = new AbortController();
    getTaskBranch(id, controller.signal)
      .then(setTaskBranch)
      .catch((failure) => {
        if (controller.signal.aborted) return;
        // no_branch: the task ran on the base branch; not_found: the branch
        // was deleted. Anything else keeps what was shown.
        const code = errorCode(failure);
        if (code === "no_branch" || code === "not_found") setTaskBranch(null);
      })
      .finally(() => {
        if (!controller.signal.aborted) setAnswered(`${id} ${targetBranch}`);
      });
    return () => controller.abort();
  }, [id, targetBranch, branchStamp, taskBranchSeq]);
  return { taskBranch, settled: !targetBranch || answered === `${id} ${targetBranch}`, refetch: () => setTaskBranchSeq((value) => value + 1) };
}
