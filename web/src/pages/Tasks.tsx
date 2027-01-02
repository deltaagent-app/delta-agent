import { useViewer, canOperate } from "../lib/viewer";
import { IconButton } from "@astryxdesign/core/IconButton";
import { PlainButton } from "../lib/astryx";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import {
  errorMessage,
  getAgents,
  getRepos,
  getTaskCounts,
  listProfiles,
  listTasks,
  retryTask,
  stopTask,
  warningText,
  type TaskStatus,
  type TaskSummary,
} from "../lib/api";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { useNow } from "../hooks/useNow";
import { toast } from "../hooks/useToasts";
import { isTaskListEvent } from "../lib/eventRouting";
import {
  clearTaskSearchFocus,
  consumeTaskSearchFocus,
  useKeyboard,
} from "../lib/shortcuts";
import { Link, useLocation, useNavigate } from "../lib/router";
import {
  formatCost,
  formatDateTime,
  formatDurationSeconds,
  formatRelative,
  oneLine,
  repoName,
  segmentLabel,
  shortPath,
  statusLabel,
  backgroundSummary,
  taskRunDurationSeconds,
} from "../lib/format";
import { bakeOffHref } from "../lib/bakeOffs";
import { useProject } from "../lib/project";
import { pauseHolding, usePause } from "../lib/pause";
import {
  isOpenSubtask,
  openSubtaskCount,
  subtaskBreakdown,
  subtaskNoun,
  treeRows,
  type TreeRow,
} from "../lib/subtasks";
import { AgentBadge } from "../components/AgentBadge";
import { CodeQuestionMark } from "../components/CodeQuestion";
import { OutsideSandboxChip, PermissionModeChip } from "../components/PermissionModeField";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { KeyHint } from "../components/KeyHint";
import { ProfileAvatar } from "../components/ProfileAvatar";
import { QueueHoldChip } from "../components/QueueHoldChip";
import { SandboxAskChip } from "../components/SandboxQuestions";
import { SecretChip } from "../components/SecretChip";
import { SkeletonRows } from "../components/Skeleton";
import { StatusPill } from "../components/StatusPill";
import { SubtaskLamps } from "../components/SubtaskLamps";
import { TreeLines } from "../components/TreeLines";
import { Button } from "@astryxdesign/core/Button";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "../lib/astryx";
import { ErrorText } from "../components/ErrorText";
import { PageTitle } from "../components/PageHelp";

const STATUS_VALUES: TaskStatus[] = [
  "queued",
  "starting",
  "running",
  "needs_input",
  "review",
  "waiting",
  "done",
  "failed",
  "stopped",
];

/** Segment order: what needs a signaller first, then the line in order. */
const SEGMENTS: TaskStatus[] = [
  "needs_input",
  "review",
  "running",
  "waiting",
  "starting",
  "queued",
  "done",
  "failed",
  "stopped",
];

const QUICK_STOP: TaskStatus[] = ["queued", "starting", "running", "needs_input", "review", "waiting"];
const QUICK_RETRY: TaskStatus[] = ["failed", "stopped", "done"];

/** Rows on one page of the Tasks list. Keeps the DOM small with hundreds of tasks. */
const TASK_PAGE_SIZE = 50;

/** A row Stop waits this long for an Undo before the request goes out. */
const STOP_UNDO_MS = 5000;

/** The CLI filter names the program, so it never reads like a named agent. */
const CLI_LABEL: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  opencode: "OpenCode",
  agy: "Antigravity CLI",
};

type QuickAction = "stop" | "retry";

type PendingStop = { timer: number; toastId: number; title: string };

type GroupKey = "needs" | "running" | "queued" | "finished";

const GROUPS: { key: GroupKey; statuses: TaskStatus[] }[] = [
  { key: "needs", statuses: ["needs_input", "review"] },
  { key: "running", statuses: ["starting", "running", "waiting"] },
  { key: "queued", statuses: ["queued"] },
  { key: "finished", statuses: ["done", "failed", "stopped"] },
];

/** Where a task stands in the list. A question about the code waits for nobody's review. */
function groupOf(task: TaskSummary): GroupKey {
  if (task.question && task.status === "review") return "finished";
  return GROUPS.find((group) => group.statuses.includes(task.status))?.key ?? "finished";
}

function groupLabel(key: GroupKey): string {
  switch (key) {
    case "needs":
      return t("tasks.group.needs");
    case "running":
      return t("tasks.group.running");
    case "queued":
      return t("tasks.group.queued");
    default:
      return t("tasks.group.finished");
  }
}

/** The empty-list title for a status filter with no tasks. */
function noTasksWithStatus(status: TaskStatus): string {
  switch (status) {
    case "queued":
      return t("tasks.empty.status.queued");
    case "starting":
      return t("tasks.empty.status.starting");
    case "running":
      return t("tasks.empty.status.running");
    case "needs_input":
      return t("tasks.empty.status.needsInput");
    case "review":
      return t("tasks.empty.status.review");
    case "waiting":
      return t("tasks.empty.status.waiting");
    case "done":
      return t("tasks.empty.status.done");
    case "failed":
      return t("tasks.empty.status.failed");
    default:
      return t("tasks.empty.status.stopped");
  }
}

const STATUS_RANK: Record<TaskStatus, number> = {
  needs_input: 0,
  review: 1,
  starting: 2,
  running: 3,
  waiting: 4,
  queued: 5,
  failed: 6,
  stopped: 7,
  done: 8,
};

function parseStatus(value: string | null): TaskStatus | "all" {
  if (value && (STATUS_VALUES as string[]).includes(value)) return value as TaskStatus;
  return "all";
}

/** The brief minus the title it usually starts with: the row's quiet second line. */
function promptExcerpt(task: TaskSummary): string {
  // The title of a question is the question; the rest is Delta Agent's own text.
  if (task.question) return "";
  const line = oneLine(task.prompt ?? "", 240);
  const title = task.title.trim();
  if (title && line.toLowerCase().startsWith(title.toLowerCase())) {
    return line.slice(title.length).replace(/^[\s.:,;—–-]+/, "");
  }
  return line;
}

function normalPath(path: string | undefined): string {
  return (path ?? "").replace(/\/+$/, "");
}

/** The checkout most rows share: the project's own, or the commonest one without a project. */
function homeCheckout(projectPath: string | undefined, tasks: TaskSummary[]): string {
  if (projectPath) return normalPath(projectPath);
  const tally = new Map<string, number>();
  for (const task of tasks) {
    const path = normalPath(task.repo_path);
    tally.set(path, (tally.get(path) ?? 0) + 1);
  }
  let best = "";
  let bestCount = 0;
  for (const [path, count] of tally) {
    if (count > bestCount) {
      best = path;
      bestCount = count;
    }
  }
  return best;
}

/**
 * A group's rows in visual order: each subtask under the task that delegated
 * it when that task is in the same group, so a parent and the subtasks it
 * waits on read together. A follow-up is not a subtask and never nests.
 */
function familyRows(tasks: TaskSummary[]): TreeRow<TaskSummary>[] {
  return treeRows(
    tasks,
    (task) => task.id,
    (task) => (task.subtask_key ? task.parent_id : undefined),
  );
}

function byQueue(a: TaskSummary, b: TaskSummary): number {
  return (a.queue_position ?? 999) - (b.queue_position ?? 999);
}

function groupLamp(key: GroupKey, tasks: TaskSummary[]): {
  status: TaskStatus;
  lit: boolean;
  flash: boolean;
} {
  switch (key) {
    case "needs": {
      const held = tasks.some((task) => task.status === "needs_input");
      return { status: held ? "needs_input" : "review", lit: true, flash: held };
    }
    case "running":
      return { status: "running", lit: true, flash: false };
    case "queued":
      return { status: "queued", lit: false, flash: false };
    default:
      return { status: "done", lit: false, flash: false };
  }
}

export function Tasks({
  pollMs,
  onNewTask,
}: {
  pollMs: number;
  onNewTask: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const refresh = useEventRefresh(isTaskListEvent);
  const location = useLocation();
  const navigate = useNavigate();
  const now = useNow(30_000);
  const { project } = useProject();
  const { state: pauseState } = usePause();
  const pausedBy = pauseHolding(pauseState, project?.id);

  const params = useMemo(() => new URLSearchParams(location.search), [location.search]);
  // The filter for questions about the code stands beside the statuses.
  const questions = params.get("question") === "true";
  const status = questions ? "all" : parseStatus(params.get("status"));
  const repo = params.get("repo") ?? "";
  const agent = params.get("agent") ?? "all";
  const profileId = params.get("profile") ?? "";
  const query = params.get("q") ?? "";

  const [search, setSearch] = useState(query);
  const [sortDir, setSortDir] = useState<"desc" | "asc">("desc");
  const [page, setPage] = useState(1);
  const [activeId, setActiveId] = useState<string | null>(null);
  const [quickBusy, setQuickBusy] = useState<Record<string, QuickAction>>({});
  const [pendingStops, setPendingStops] = useState<ReadonlySet<string>>(() => new Set());
  const pendingRef = useRef(new Map<string, PendingStop>());

  const searchRef = useRef<HTMLInputElement | null>(null);
  const segmentsRef = useRef<HTMLDivElement | null>(null);
  const rowRefs = useRef(new Map<string, HTMLAnchorElement>());
  const lastWrittenQueryRef = useRef(query);

  const navigateWith = useCallback(
    (patch: Record<string, string | undefined>) => {
      const next = new URLSearchParams(window.location.search);
      for (const [key, value] of Object.entries(patch)) {
        if (value === undefined || value === "") next.delete(key);
        else next.set(key, value);
      }
      const nextSearch = next.toString();
      navigate(`/tasks${nextSearch ? `?${nextSearch}` : ""}`, { replace: true });
    },
    [navigate],
  );

  useEffect(() => {
    const trimmed = search.trim();
    const timer = window.setTimeout(() => {
      if (trimmed === query) return;
      lastWrittenQueryRef.current = trimmed;
      navigateWith({ q: trimmed || undefined });
    }, 220);
    return () => window.clearTimeout(timer);
  }, [search, query, navigateWith]);

  useEffect(() => {
    if (lastWrittenQueryRef.current === query) return;
    lastWrittenQueryRef.current = query;
    setSearch(query);
  }, [query]);

  useEffect(() => {
    if (!consumeTaskSearchFocus()) return;
    const frame = window.requestAnimationFrame(() => {
      searchRef.current?.focus();
      clearTaskSearchFocus();
    });
    return () => window.cancelAnimationFrame(frame);
  }, []);

  // Segment counts are a separate read over the same base filters, so paging
  // the rows never makes the totals lie. Status is left out: every tab keeps
  // its honest count while one status is selected.
  const countsApi = useApi(
    (signal) =>
      getTaskCounts(
        {
          repo: repo || undefined,
          profile_id: profileId || undefined,
          agent_kind: agent === "all" ? undefined : agent,
          q: query || undefined,
        },
        signal,
      ),
    [repo, profileId, agent, query, refresh],
    { pollMs },
  );

  const statusTotal = countsApi.data
    ? questions
      ? (countsApi.data.questions ?? 0)
      : status === "all"
      ? countsApi.data.total
      : (countsApi.data.counts[status] ?? 0)
    : 0;
  const pageCount = Math.max(1, Math.ceil(statusTotal / TASK_PAGE_SIZE));
  const currentPage = Math.min(page, pageCount);

  // Rows are one page at a time. Status, agent, repo, profile and text are
  // server filters and the sort runs there too, so a page is a real slice.
  const api = useApi(
    (signal) =>
      listTasks(
        {
          status: status === "all" ? undefined : status,
          question: questions,
          repo: repo || undefined,
          profile_id: profileId || undefined,
          agent_kind: agent === "all" ? undefined : agent,
          q: query || undefined,
          sort: sortDir === "asc" ? "asc" : undefined,
          limit: TASK_PAGE_SIZE,
          offset: (currentPage - 1) * TASK_PAGE_SIZE,
        },
        signal,
      ),
    [status, questions, agent, repo, profileId, query, sortDir, currentPage, refresh],
    { pollMs },
  );

  const agentsApi = useApi((signal) => getAgents(signal), []);
  const reposApi = useApi((signal) => getRepos(signal), []);
  // Archived agents, to find the tasks they did.
  const profilesApi = useApi((signal) => listProfiles(true, undefined, signal), []);

  const scoped = useMemo(() => api.data?.tasks ?? [], [api.data?.tasks]);

  const counts = useMemo(() => {
    const result = {} as Record<TaskStatus, number>;
    for (const value of STATUS_VALUES) result[value] = 0;
    if (countsApi.data) return countsApi.data.counts;
    for (const task of scoped) result[task.status] += 1;
    return result;
  }, [countsApi.data, scoped]);

  const baseTotal = countsApi.data?.total ?? scoped.length;
  const totalCount = countsApi.data ? statusTotal : scoped.length;

  const byUpdated = useCallback(
    (a: TaskSummary, b: TaskSummary) => {
      const delta = Date.parse(a.updated_at) - Date.parse(b.updated_at);
      return sortDir === "desc" ? -delta : delta;
    },
    [sortDir],
  );

  /**
   * Grouped when showing everything; flat when one status is selected. Each
   * group nests a subtask under its parent when both are in it.
   */
  const groups = useMemo(() => {
    if (status !== "all") {
      const flat = scoped
        .filter((task) => task.status === status)
        .sort(status === "queued" ? byQueue : byUpdated);
      return [{ key: "flat" as const, tasks: flat, rows: familyRows(flat) }];
    }
    return GROUPS.map((group) => {
      const tasks = scoped
        .filter((task) => groupOf(task) === group.key)
        .sort((a, b) => {
          if (group.key === "queued") return byQueue(a, b);
          if (group.key === "needs") {
            return STATUS_RANK[a.status] - STATUS_RANK[b.status] || byUpdated(a, b);
          }
          return byUpdated(a, b);
        });
      return { key: group.key, tasks, rows: familyRows(tasks) };
    }).filter((group) => group.tasks.length > 0);
  }, [scoped, status, byUpdated]);

  /** Every row in the order it is drawn, so J and K follow the tree. */
  const tasks = useMemo(
    () => groups.flatMap((group) => group.rows.map((row) => row.item)),
    [groups],
  );

  useEffect(() => {
    setPage(1);
  }, [status, questions, agent, repo, profileId, query, sortDir]);

  useEffect(() => {
    if (page !== currentPage) setPage(currentPage);
  }, [page, currentPage]);

  useEffect(() => {
    setActiveId(null);
  }, [status, questions, agent, repo, profileId, query, currentPage]);

  useEffect(() => {
    if (!activeId) return;
    if (tasks.some((task) => task.id === activeId)) return;
    setActiveId(null);
  }, [tasks, activeId]);

  useEffect(() => {
    if (!activeId) return;
    const element = rowRefs.current.get(activeId);
    if (!element) return;
    if (document.activeElement !== element) {
      element.focus({ preventScroll: true });
    }
    element.scrollIntoView({ block: "nearest" });
  }, [activeId]);

  const moveSelection = (delta: number) => {
    if (!tasks.length) return;
    setActiveId((current) => {
      const index = tasks.findIndex((task) => task.id === current);
      if (index === -1) return tasks[delta > 0 ? 0 : tasks.length - 1].id;
      const next = Math.max(0, Math.min(tasks.length - 1, index + delta));
      return tasks[next].id;
    });
  };

  const runQuickAction = async (task: TaskSummary, action: QuickAction) => {
    if (quickBusy[task.id]) return;
    setQuickBusy((current) => ({ ...current, [task.id]: action }));
    try {
      const updated =
        action === "stop" ? await stopTask(task.id) : await retryTask(task.id);
      toast.success(
        action === "stop"
          ? t("tasks.toast.stopped", { title: task.title })
          : t("tasks.toast.retryStarted", { title: task.title }),
      );
      api.setData((current) =>
        current
          ? {
              tasks: current.tasks.map((item) =>
                item.id === updated.id ? updated : item,
              ),
            }
          : current,
      );
      api.refresh();
      countsApi.refresh();
    } catch (actionError) {
      toast.error(
        action === "stop"
          ? t("tasks.toast.stopFailed", { title: task.title, error: errorMessage(actionError) })
          : t("tasks.toast.retryFailed", { title: task.title, error: errorMessage(actionError) }),
      );
    } finally {
      setQuickBusy((current) => {
        const next = { ...current };
        delete next[task.id];
        return next;
      });
    }
  };

  // The timer reads the latest action through a ref, so a stop that fires five
  // seconds later still updates the current list.
  const runQuickRef = useRef(runQuickAction);
  useEffect(() => {
    runQuickRef.current = runQuickAction;
  });

  const forgetPending = useCallback((taskId: string) => {
    pendingRef.current.delete(taskId);
    setPendingStops((current) => {
      if (!current.has(taskId)) return current;
      const next = new Set(current);
      next.delete(taskId);
      return next;
    });
  }, []);

  /** Stop with an undo window: the request goes out after five seconds. */
  const requestStop = (task: TaskSummary) => {
    if (quickBusy[task.id] || pendingRef.current.has(task.id)) return;
    const timer = window.setTimeout(() => {
      const pending = pendingRef.current.get(task.id);
      if (!pending) return;
      forgetPending(task.id);
      toast.dismiss(pending.toastId);
      void runQuickRef.current(task, "stop");
    }, STOP_UNDO_MS);
    const toastId = toast.info(
      t("tasks.toast.stopping", { title: task.title, seconds: STOP_UNDO_MS / 1000 }),
      {
        label: t("tasks.toast.undo"),
        onClick: () => {
          const pending = pendingRef.current.get(task.id);
          if (!pending) return;
          window.clearTimeout(pending.timer);
          forgetPending(task.id);
          toast.info(t("tasks.toast.stopUndone", { title: task.title }));
        },
      },
      {
        durationMs: STOP_UNDO_MS + 400,
        focusAction: true,
        returnFocus: () => rowRefs.current.get(task.id),
      },
    );
    pendingRef.current.set(task.id, { timer, toastId, title: task.title });
    setPendingStops((current) => new Set(current).add(task.id));
  };

  // Leaving the page sends every pending stop at once rather than dropping it.
  useEffect(() => {
    const pending = pendingRef.current;
    const flush = () => {
      for (const [taskId, item] of pending) {
        window.clearTimeout(item.timer);
        toast.dismiss(item.toastId);
        void stopTask(taskId)
          .then(() => toast.success(t("tasks.toast.stopped", { title: item.title })))
          .catch((stopError) =>
            toast.error(
              t("tasks.toast.stopFailed", { title: item.title, error: errorMessage(stopError) }),
            ),
          );
      }
      pending.clear();
    };
    window.addEventListener("pagehide", flush);
    return () => {
      window.removeEventListener("pagehide", flush);
      flush();
    };
  }, []);

  useKeyboard([
    { keys: "j", handler: () => moveSelection(1) },
    { keys: "k", handler: () => moveSelection(-1) },
    {
      keys: "enter",
      preventDefault: false,
      handler: () => {
        if (!activeId) return;
        const target = document.activeElement;
        if (
          target instanceof HTMLElement &&
          ["BUTTON", "INPUT", "SELECT", "TEXTAREA", "A"].includes(target.tagName)
        ) {
          return;
        }
        navigate(`/tasks/${encodeURIComponent(activeId)}`);
      },
    },
  ]);

  const filtersActive =
    status !== "all" ||
    questions ||
    agent !== "all" ||
    repo !== "" ||
    profileId !== "" ||
    search.trim() !== "";

  const narrowed = agent !== "all" || repo !== "" || profileId !== "" || query.trim() !== "";

  const clearFilters = () => {
    setSearch("");
    lastWrittenQueryRef.current = "";
    navigateWith({
      status: undefined,
      question: undefined,
      agent: undefined,
      repo: undefined,
      profile: undefined,
      q: undefined,
    });
    searchRef.current?.focus();
  };

  const agentOptions = agentsApi.data?.agents ?? [];
  const repoOptions = reposApi.data?.repos ?? [];
  const profileOptions = profilesApi.data?.profiles ?? [];

  // On a one-checkout board a repo column only repeats itself. It appears when
  // some row works elsewhere, and then only those rows fill it.
  const home = useMemo(() => homeCheckout(project?.path, scoped), [project?.path, scoped]);
  const elsewhere = useCallback(
    (task: TaskSummary) => Boolean(home) && normalPath(task.repo_path) !== home,
    [home],
  );
  const showRepo = useMemo(() => scoped.some(elsewhere), [scoped, elsewhere]);

  const titleById = useMemo(() => {
    const map = new Map<string, string>();
    for (const task of api.data?.tasks ?? []) map.set(task.id, task.title);
    return map;
  }, [api.data?.tasks]);

  const visibleSegments = SEGMENTS.filter((value) => counts[value] > 0 || status === value);

  const questionCount = countsApi.data?.questions ?? 0;

  // Where the row of filters is wider than the page, the chosen one is in view.
  const segmentCount = visibleSegments.length + (questionCount ? 1 : 0);
  useEffect(() => {
    const row = segmentsRef.current;
    const chosen = row?.querySelector<HTMLElement>('[aria-checked="true"]');
    if (!row || !chosen) return;
    const [from, to] = [chosen.getBoundingClientRect(), row.getBoundingClientRect()];
    if (from.left < to.left || from.right > to.right) row.scrollLeft += from.left - to.left - (to.width - from.width) / 2;
  }, [questions, status, segmentCount]);

  const waiting = counts.needs_input + counts.review;
  const moving = counts.running + counts.starting;
  const pageError = api.error ?? (api.data ? countsApi.error : null);
  const refreshPage = () => {
    api.refresh();
    countsApi.refresh();
  };
  const subtitle = api.data
    ? [
        narrowed
          ? t("tasks.subtitle.matching", { count: baseTotal })
          : t("tasks.subtitle.total", { count: baseTotal }),
        waiting
          ? t("tasks.subtitle.waitingOnYou", { count: waiting })
          : t("tasks.subtitle.nothingWaiting"),
        moving ? t("tasks.subtitle.running", { count: moving }) : null,
        counts.waiting ? t("tasks.subtitle.waitingBackground", { count: counts.waiting }) : null,
        counts.queued ? t("tasks.subtitle.queued", { count: counts.queued }) : null,
      ]
        .filter(Boolean)
        .join(" · ")
    : t("tasks.subtitle.loading");

  let rowIndex = -1;
  const renderRow = (row: TreeRow<TaskSummary>) => {
    const task = row.item;
    rowIndex += 1;
    const index = rowIndex;
    return (
      <TaskRow
        key={task.id}
        task={task}
        tree={row}
        parentTitle={
          task.subtask_key && task.parent_id
            ? task.parent_title || titleById.get(task.parent_id)
            : undefined
        }
        now={now}
        active={activeId === task.id}
        tabIndex={activeId ? (activeId === task.id ? 0 : -1) : index === 0 ? 0 : -1}
        busy={quickBusy[task.id] ?? (pendingStops.has(task.id) ? "stop" : undefined)}
        repo={showRepo && elsewhere(task) ? repoName(task.repo_path) : undefined}
        repoColumn={showRepo}
        dependsOnTitle={task.depends_on ? titleById.get(task.depends_on) : undefined}
        onFocus={() => setActiveId(task.id)}
        onQuick={(action) =>
          action === "stop" ? requestStop(task) : void runQuickAction(task, action)
        }
        rowRef={(element) => {
          if (element) rowRefs.current.set(task.id, element);
          else rowRefs.current.delete(task.id);
        }}
      />
    );
  };

  const tableHead = (
    <div className="task-table__head" aria-hidden="true">
      <span>{t("tasks.head.status")}</span>
      <span>{t("tasks.head.task")}</span>
      <span>{t("tasks.head.agent")}</span>
      {showRepo ? <span className="task-table__repo-head">{t("tasks.head.repo")}</span> : null}
      <span>{t("tasks.head.updated")}</span>
    </div>
  );

  return (
    <section className="page page--tasks">
      <header className="page__header">
        <div>
          <PageTitle topic="tasks">{t("nav.tasks")}</PageTitle>
          <p className="page__subtitle">{subtitle}</p>
        </div>
      </header>

      {pageError && api.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("tasks.error.refresh", { error: <ErrorText error={pageError} /> })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={refreshPage} />
        </div>
      ) : null}

      <div className="filterbar task-filterbar" data-tour="tasks">
        <div className="seg-scroll" ref={segmentsRef}>
          <SegmentedControl
            label={t("tasks.filter.status")}
            value={questions ? "question" : status}
            onChange={(value) =>
              navigateWith({
                status: value === "all" || value === "question" ? undefined : value,
                question: value === "question" ? "true" : undefined,
              })
            }
          >
            <SegmentedControlItem value="all" label={segmentLabel(t("tasks.filter.all"), baseTotal)} />
            {visibleSegments.map((value) => (
              <SegmentedControlItem
                key={value}
                value={value}
                label={segmentLabel(statusLabel(value), counts[value])}
                data-empty={counts[value] === 0 ? "true" : undefined}
                icon={
                  <span
                    className="lamp segment-lamp"
                    data-status={value}
                    data-lit={counts[value] > 0 && !["queued", "done", "stopped"].includes(value)}
                    data-hollow={counts[value] > 0 && ["queued", "done"].includes(value)}
                    aria-hidden="true"
                  />
                }
              />
            ))}
            {questions || questionCount ? (
              <SegmentedControlItem
                value="question"
                label={segmentLabel(t("tasks.filter.questions"), questionCount)}
              />
            ) : null}
          </SegmentedControl>
        </div>

        <div className="filterbar__controls">
          <div className="filter-search">
            <TextInput
              ref={searchRef}
              data-search-input
              label={t("tasks.search.label")}
              isLabelHidden
              startIcon={<Icon name="search" size={14} />}
              hasClear
              value={search}
              onChange={(value) => {
                setSearch(value);
                // Clearing writes the URL at once, as the old clear button did;
                // typing waits for the debounce above.
                if (!value) {
                  lastWrittenQueryRef.current = "";
                  navigateWith({ q: undefined });
                }
              }}
              placeholder={t("tasks.search.placeholder")}
              hasSpellCheck={false}
            />
            {search ? null : <KeyHint className="filter-search__key">/</KeyHint>}
          </div>

          {profileOptions.length ? (
            <Selector
              label={t("tasks.filter.profile")}
              isLabelHidden
              containerClassName="filter-select"
              value={profileId}
              onChange={(value) => navigateWith({ profile: value || undefined })}
              options={[
                { value: "", label: t("tasks.filter.anyAgent") },
                ...profileOptions.map((profile) => ({
                  value: profile.id,
                  label: t("tasks.filter.archivedAgent", { name: profile.name }),
                })),
              ]}
            />
          ) : null}

          <Selector
            label={t("tasks.filter.cli")}
            isLabelHidden
            containerClassName="filter-select"
            value={agent}
            onChange={(value) => navigateWith({ agent: value === "all" ? undefined : value })}
            options={[
              { value: "all", label: t("tasks.filter.anyCli") },
              ...agentOptions.map((item) => ({
                value: item.kind,
                label: CLI_LABEL[item.kind] ?? item.label,
              })),
            ]}
          />

          <Selector
            label={t("tasks.filter.repo")}
            isLabelHidden
            containerClassName="filter-select"
            value={repo}
            onChange={(value) => navigateWith({ repo: value || undefined })}
            options={[
              { value: "", label: t("tasks.filter.anyRepo") },
              ...repoOptions.map((item) => ({
                value: item.path,
                label: item.name || shortPath(item.path),
              })),
            ]}
          />

          <Button
            label={
              sortDir === "desc" ? t("tasks.sort.newestLabel") : t("tasks.sort.oldestLabel")
            }
            variant="ghost"
            size="sm"
            endContent={<Icon
              name="arrow-down"
              size={12}
              className={sortDir === "asc" ? "sort-button__icon sort-button__icon--asc" : "sort-button__icon"}
            />}
            tooltip={t("tasks.sort.tooltip")}
            className="sort-button"
            onClick={() => setSortDir((direction) => (direction === "desc" ? "asc" : "desc"))}
          >
            {sortDir === "desc" ? t("tasks.sort.newest") : t("tasks.sort.oldest")}
          </Button>

          {/* An empty result offers its own Clear filters; one is enough. */}
          {filtersActive && tasks.length > 0 ? (
            <PlainButton
              label={t("common.clearFilters")}
              className="link-button filterbar__clear"
              onClick={clearFilters}
            />
          ) : null}
        </div>
      </div>

      {!api.data && api.loading ? (
        <div className="task-table">
          {tableHead}
          <SkeletonRows rows={8} height={58} />
        </div>
      ) : null}

      {!api.data && api.error ? (
        <EmptyState
          title={t("tasks.error.title")}
          body={errorMessage(api.error)}
          action={
            <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
          }
        />
      ) : null}

      {api.data ? (
        tasks.length ? (
          <div className="task-table" data-repo={showRepo}>
            {tableHead}
            {groups.map((group) => {
              if (group.key === "flat") {
                return (
                  <ul className="task-rows" key="flat">
                    {group.rows.map(renderRow)}
                  </ul>
                );
              }
              const meta = GROUPS.find((item) => item.key === group.key)!;
              const lamp = groupLamp(group.key, group.tasks);
              const headingId = `task-group-${group.key}`;
              return (
                <section
                  className="task-group"
                  key={group.key}
                  data-group={group.key}
                  data-tone={group.key === "needs" ? lamp.status : undefined}
                  aria-labelledby={headingId}
                >
                  <div className="task-group__head">
                    <span
                      className="lamp task-group__lamp"
                      data-status={lamp.status}
                      data-lit={lamp.lit}
                      data-hollow={!lamp.lit}
                      data-flash={lamp.flash}
                      aria-hidden="true"
                    />
                    <h2 className="task-group__title" id={headingId}>
                      {groupLabel(meta.key)}
                    </h2>
                    <span
                      className="task-group__count tabular"
                      data-tone={group.key === "needs" ? "attention" : undefined}
                    >
                      {group.tasks.length}
                    </span>
                    {group.key === "queued" && pausedBy ? (
                      <span className="task-group__hint queue-paused">
                        <Icon name="pause" size={12} />
                        {t("tasks.group.held")}
                      </span>
                    ) : meta.key === "queued" ? (
                      <span className="task-group__hint">{t("tasks.group.queueHint")}</span>
                    ) : null}
                  </div>
                  <ul className="task-rows">{group.rows.map(renderRow)}</ul>
                </section>
              );
            })}
          </div>
        ) : (
          <EmptyState
            title={
              filtersActive
                ? questions && !narrowed
                  ? t("tasks.empty.questions")
                  : status !== "all" && !narrowed
                  ? noTasksWithStatus(status)
                  : t("tasks.empty.noMatch")
                : t("tasks.empty.none")
            }
            body={
              filtersActive
                ? t("tasks.empty.filteredBody")
                : t("tasks.empty.noneBody", { key: "N" })
            }
            action={
              filtersActive ? (
                <Button label={t("common.clearFilters")} size="sm" onClick={clearFilters} />
              ) : (
                (operates ? <Button label={t("tasks.empty.newTask")} size="sm" onClick={onNewTask} /> : null)
              )
            }
          />
        )
      ) : null}

      {api.data && scoped.length > 0 && pageCount > 1 ? (
        <nav className="task-pager" aria-label={t("tasks.pager.label")}>
          <span className="task-pager__range tabular">
            {t("tasks.pager.range", {
              from: (currentPage - 1) * TASK_PAGE_SIZE + 1,
              to: Math.min((currentPage - 1) * TASK_PAGE_SIZE + scoped.length, totalCount),
              total: totalCount,
            })}
          </span>
          <span className="task-pager__controls">
            <PlainButton
              label={t("tasks.pager.previous")}
              className="link-button task-pager__button"
              isDisabled={currentPage <= 1}
              onClick={() => setPage(currentPage - 1)}
            />
            <span className="task-pager__page tabular" aria-hidden="true">
              {t("tasks.pager.page", { page: currentPage, pages: pageCount })}
            </span>
            <PlainButton
              label={t("tasks.pager.next")}
              className="link-button task-pager__button"
              isDisabled={currentPage >= pageCount}
              onClick={() => setPage(currentPage + 1)}
            />
          </span>
        </nav>
      ) : null}

      <div className="list-footnote">
        <span className="list-footnote__keys">
          <KeyHint>j</KeyHint>
          <KeyHint>k</KeyHint> {t("tasks.footnote.move")}
          <KeyHint>↵</KeyHint> {t("tasks.footnote.open")}
          <KeyHint>/</KeyHint> {t("tasks.footnote.search")}
        </span>
        {api.refreshing || countsApi.refreshing ? (
          <span className="list-footnote__updating">{t("tasks.footnote.updating")}</span>
        ) : null}
      </div>
    </section>
  );
}

function TaskRow({
  task,
  tree,
  parentTitle,
  now,
  active,
  tabIndex,
  busy,
  repo,
  repoColumn,
  dependsOnTitle,
  onFocus,
  onQuick,
  rowRef,
}: {
  task: TaskSummary;
  /** The row's place in its group's delegation tree. */
  tree: TreeRow<TaskSummary>;
  /** On a subtask: the title of the task that delegated it, when known. */
  parentTitle?: string;
  now: number;
  active: boolean;
  tabIndex: number;
  busy?: QuickAction;
  /** Set only when this row works outside the project's checkout. */
  repo?: string;
  /** The table shows a repo column, so this row keeps its cell (empty or not). */
  repoColumn: boolean;
  dependsOnTitle?: string;
  onFocus: () => void;
  onQuick: (action: QuickAction) => void;
  rowRef: (element: HTMLAnchorElement | null) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const duration = taskRunDurationSeconds(task, now);
  const cost = task.usage?.cost_usd ?? task.run?.usage?.cost_usd ?? 0;
  const failed = task.status === "failed" && task.error;
  const excerpt = promptExcerpt(task);
  const branch = task.run?.branch?.replace(/^platform\//, "");
  const depth = tree.guides.length;
  const subtask = Boolean(task.subtask_key && task.parent_id);
  const parentName = parentTitle || t("tasks.row.anotherTask");
  const subtasks = task.subtasks ?? [];
  const waiting = task.status === "waiting";
  // What a waiting task waits on: the subtasks it delegated that are still
  // open, the background work its agent left running, or both.
  const openSubtasks = waiting ? openSubtaskCount(subtasks) : 0;
  const background = waiting && task.background?.length ? backgroundSummary(task.background) : "";
  const waitsOn = waiting
    ? [
        ...subtasks.filter((sub) => isOpenSubtask(sub.status)).map((sub) => t("tasks.row.waitsOnSubtask", { title: sub.title })),
        ...(task.background ?? []).map((job) => job.command || job.description || job.kind),
      ].join("\n")
    : "";

  return (
    <li className="task-row-item" data-status={task.status} data-bake-off={task.bake_off_id ? "true" : undefined}>
      <Link
        to={`/tasks/${encodeURIComponent(task.id)}`}
        className="task-row"
        data-active={active}
        data-tree={depth || tree.stem ? "true" : undefined}
        data-depth={depth || undefined}
        style={depth ? ({ "--depth": depth } as CSSProperties) : undefined}
        ref={rowRef}
        tabIndex={tabIndex}
        onFocus={onFocus}
      >
        <TreeLines guides={tree.guides} stem={tree.stem} />
        <span className="task-row__status">
          <StatusPill status={task.status} />
        </span>

        <span className="task-row__main">
          <span className="task-row__title-line">
            {subtask && depth ? (
              <span className="sr-only">
                {t("tasks.row.subtaskOfAbove", {
                  known: parentTitle ? "yes" : "no",
                  parent: parentTitle,
                })}
              </span>
            ) : null}
            {task.status === "queued" && task.queue_position ? (
              <span className="queue-chip queue-chip--position" title={t("tasks.row.queuePosition")}>
                #{task.queue_position}
              </span>
            ) : null}
            <span className="task-row__title" title={task.title}>
              {task.title}
            </span>
          </span>
          <span className="task-row__line">
            {/* First on the line, so Full auto rows line up down the list;
                the agent column has no room to spare for it. */}
            <PermissionModeChip mode={task.permission_mode} sandboxed={task.sandbox_state === "sandbox"} cautionOnly />
            <OutsideSandboxChip state={task.sandbox_state} />
            {task.question ? <CodeQuestionMark /> : null}
            {repo ? (
              <span className="task-row__repo-inline" title={task.repo_path}>
                {repo}
              </span>
            ) : null}
            {branch ? (
              <span
                className="task-row__branch"
                title={`${task.run?.branch} · ${task.run?.worktree_path ?? ""}`}
              >
                <Icon name="branch" size={12} />
                {branch}
              </span>
            ) : null}
            {task.status === "queued" && task.queue_hold ? (
              <QueueHoldChip hold={task.queue_hold} />
            ) : null}
            {task.depends_on ? (
              <span
                className="relation-chip task-row__relation"
                title={t("tasks.row.waitsFor", { title: dependsOnTitle ?? task.depends_on })}
              >
                {t("tasks.row.after", { title: dependsOnTitle ?? t("tasks.row.anotherTask") })}
              </span>
            ) : null}
            {subtask ? (
              // Under its parent the tree says it; anywhere else the row names it.
              depth ? null : (
                <span
                  className="relation-chip relation-chip--subtask task-row__parent"
                  title={t("tasks.row.subtaskOf", { parent: parentName })}
                >
                  <Icon name="subtask" size={12} />
                  <span className="relation-chip__text">
                    {tRich("tasks.row.subtaskChip", {
                      words: (chunks) => <span className="task-row__parent-words">{chunks}</span>,
                      parent: parentName,
                    })}
                  </span>
                </span>
              )
            ) : task.parent_id ? (
              <span className="relation-chip" title={t("tasks.row.followUpOf", { id: task.parent_id })}>
                {t("tasks.row.followUp")}
              </span>
            ) : null}
            <SecretChip count={task.pending_secret_requests} />
            <SandboxAskChip count={task.pending_sandbox_questions} />
            {failed ? (
              <span className="task-row__excerpt" data-tone="error" title={task.error}>
                {task.error}
              </span>
            ) : openSubtasks || background ? (
              <span className="task-row__excerpt task-row__excerpt--background" title={waitsOn}>
                {tRich(
                  openSubtasks && background
                    ? "tasks.row.waitsOnBoth"
                    : openSubtasks
                      ? "tasks.row.waitsOnSubtasks"
                      : "tasks.row.waitsOnBackground",
                  {
                    subtasks: (chunks) => <span className="task-row__waits-on">{chunks}</span>,
                    background: (chunks) => <code className="mono">{chunks}</code>,
                    noun: subtaskNoun(openSubtasks),
                    work: background,
                  },
                )}
              </span>
            ) : task.warning ? (
              <span className="task-row__excerpt" data-tone="warning" title={warningText(task)}>
                <Icon name="warning" size={12} />
                {warningText(task)}
              </span>
            ) : (
              <span className="task-row__excerpt" title={excerpt}>
                {excerpt || (task.question ? null : t("tasks.row.noBrief"))}
              </span>
            )}
          </span>
          {subtasks.length ? (
            <span className="task-row__family">
              <SubtaskLamps subtasks={subtasks} />
              <span className="task-row__family-text">
                {t("tasks.row.family", {
                  noun: subtaskNoun(subtasks.length),
                  breakdown: subtaskBreakdown(subtasks),
                })}
              </span>
            </span>
          ) : null}
        </span>

        <span className="task-row__who">
          {task.profile ? (
            <span className="task-row__profile" title={task.profile.role || task.profile.name}>
              <ProfileAvatar
                emoji={task.profile.emoji}
                accent={task.profile.accent}
                name={task.profile.name}
                size="xs"
              />
              <span className="task-row__profile-name">{task.profile.name}</span>
            </span>
          ) : null}
          <AgentBadge kind={task.agent_kind} className="task-row__kind" />
        </span>

        {repoColumn ? (
          <span className="task-row__where" title={repo ? task.repo_path : undefined}>
            {repo ? <span className="task-row__repo">{repo}</span> : null}
          </span>
        ) : null}

        <span className="task-row__time">
          <time
            className="task-row__updated"
            dateTime={task.updated_at}
            title={formatDateTime(task.updated_at)}
          >
            {formatRelative(task.updated_at, now)}
          </time>
          <span
            className="task-row__run tabular"
            title={
              duration !== undefined
                ? cost > 0
                  ? t("tasks.row.runTimeCost", { cost: formatCost(cost) })
                  : t("tasks.row.runTime")
                : t("tasks.row.noRunYet")
            }
          >
            {duration !== undefined ? formatDurationSeconds(duration) : t("tasks.row.noRun")}
            {cost > 0 ? <span className="task-row__cost"> · {formatCost(cost)}</span> : null}
          </span>
        </span>
      </Link>

      {/* A link of its own: one link cannot hold another. */}
      {task.bake_off_id ? (
        <Link
          to={bakeOffHref(task.bake_off_id)}
          className="task-row__bake-off"
          aria-label={t("tasks.row.bakeOffLabel", { title: task.title })}
        >
          <Icon name="board" size={12} />
          {t("tasks.row.bakeOff")}
          <Icon name="chevron-right" size={12} />
        </Link>
      ) : null}

      <div className="task-row__actions">
        {QUICK_STOP.includes(task.status) && operates ? (
          <IconButton
            label={t("tasks.row.stop", { title: task.title })}
            icon={<Icon name="stop" size={13} />}
            variant="destructive"
            size="sm"
            className="plain-button task-row__action task-row__action--danger"
            onClick={() => onQuick("stop")}
            isDisabled={Boolean(busy)}
            aria-busy={busy === "stop"}
            tooltip={t("tasks.row.stopTooltip", { seconds: STOP_UNDO_MS / 1000 })}
          />
        ) : null}
        {QUICK_RETRY.includes(task.status) && operates ? (
          <IconButton
            label={t("tasks.row.retry", { title: task.title })}
            icon={<Icon name="retry" size={13} />}
            variant="ghost"
            size="sm"
            className="plain-button task-row__action"
            onClick={() => onQuick("retry")}
            isDisabled={Boolean(busy)}
            aria-busy={busy === "retry"}
            tooltip={t("tasks.row.retryTooltip")}
          />
        ) : null}
      </div>
    </li>
  );
}
