import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { ApiError, getTask, type AgentMessage, type RequestAdvice, type Task, type ThreadNeeds } from "../../lib/api";
import { adviceFor } from "../../lib/requestAdvice";
import { useServerEvents } from "../../lib/serverEvents";
import { pendingQuestions } from "../../lib/sandboxAsk";
import {
  changesCard, heldBy, limitGroups, mayAsk, neededTasks, pendingSecrets, reachableTasks, touchesRequest, waitsForReset,
  type CardedTask, type LimitGroup,
} from "../../lib/taskCards";
import { canOperate, isAdmin, ProjectViewerProvider, useViewer } from "../../lib/viewer";
import { useLimitWaits, type Limited } from "./LimitStops";

/*
 * Every task that the thread's agent started, followed in one place whether
 * its card is on the page or not. The requests above the message box
 * (WaitingRequests.tsx) and the bar beside the chat (TaskBar.tsx) both read
 * from here, so what is settled in one is gone from the other at once, and a
 * request has one open form at a time.
 */

export interface ThreadTask {
  id: string;
  title: string;
  status: string;
  project: string;
  carded: CardedTask;
  /** Its own read; null until that is in, and for one that ended and nobody opened. */
  task: Task | null;
  error: unknown;
  /** It has a request that this person can settle. */
  asks: boolean;
  /** What the thread's agent recommends for exactly the request it shows now. */
  advice?: RequestAdvice;
  setTask: (task: Task) => void;
  refresh: () => void;
}

/** What following a task found. */
interface Found extends Pick<ThreadTask, "task" | "error" | "asks" | "setTask" | "refresh"> {
  /** A usage limit keeps it from going on, and this person may switch it. */
  limited: boolean;
  /** It is out of the person's reach: nothing about it is shown. */
  lost: boolean;
}
type OnFound = (task: string, found: Found | null) => void;

interface ThreadTasks {
  tasks: readonly ThreadTask[];
  /** The tasks this thread needs its person for, as the server says. */
  needed: ReadonlySet<string>;
  /** Tasks that a usage limit stopped, by limit. */
  limits: readonly LimitGroup<Limited>[];
  /** Whether a limit's tasks wait for its reset, as the person chose. */
  isWaitedOut: (group: LimitGroup) => boolean;
  setWaits: (stops: readonly string[], wait: boolean) => void;
  /** The task open in the bar, and whether the bar shows it now: it can be folded, or a closed sheet. */
  open: string | null;
  setOpen: (task: string | null) => void;
  shown: boolean;
  setShown: (shown: boolean) => void;
}

const ThreadTasksContext = createContext<ThreadTasks | null>(null);

export function useThreadTasks(): ThreadTasks {
  const value = useContext(ThreadTasksContext);
  if (!value) throw new Error("useThreadTasks needs a ThreadTasksProvider");
  return value;
}

/** Tells what the person may do about the task, by their role in its project. */
function Report({ id, onFound, ...found }: Omit<Found, "asks" | "limited"> & { id: string; onFound: OnFound }): ReactNode {
  const { role } = useViewer();
  const { task, error, lost, setTask, refresh } = found;
  const operates = canOperate(role);
  const asks = task !== null && ((operates && heldBy(task) !== null) || pendingQuestions(task, operates).length > 0 || pendingSecrets(task, isAdmin(role)).length > 0);
  const limited = operates && Boolean(task?.limit_stop);
  useEffect(() => {
    onFound(id, { task, error, lost, asks, limited, setTask, refresh });
  }, [id, task, error, lost, asks, limited, setTask, refresh, onFound]);
  useEffect(() => () => onFound(id, null), [id, onFound]);
  return null;
}

/** Follows one task of the thread. */
function Follower({ carded, pollMs, opened, onLost, onFound }: {
  carded: CardedTask;
  pollMs: number;
  /** The bar shows all of it, so more events matter. */
  opened: boolean;
  onLost: () => void;
  onFound: OnFound;
}): ReactNode {
  const { id, status } = carded.task;
  // One that ended can be started again in Work, which the thread does not hear.
  const [touched, setTouched] = useState(false);
  useServerEvents((event) => {
    if (touchesRequest(event, id)) setTouched(true);
  });
  const known = useRef<{ status: string; issue?: string }>({ status });
  // A changed account can put the task out of reach, or change what the person may do.
  const nonce = useEventRefresh((event) => event.type === "users.updated" || touchesRequest(event, id)
    || (opened && changesCard(event, id, known.current.status === "queued", known.current.status === "done" ? known.current.issue : undefined)));
  const enabled = mayAsk(status, touched || opened);
  const { data, error, refresh, setData } = useApi((signal) => getTask(id, signal), [id, nonce], { enabled, pollMs });
  // What was read before it ended says nothing of how it is now.
  const task = enabled ? data : null;
  known.current = { status: task?.status ?? status, issue: task?.issue?.id };

  const lost = error instanceof ApiError && (error.status === 403 || error.status === 404);
  const onLostRef = useRef(onLost);
  onLostRef.current = onLost;
  useEffect(() => {
    if (lost) onLostRef.current();
  }, [lost]);
  return (
    <ProjectViewerProvider projectId={task?.project_id ?? carded.action.project?.id}>
      <Report id={id} task={lost ? null : task} error={error} lost={lost} setTask={setData} refresh={refresh} onFound={onFound} />
    </ProjectViewerProvider>
  );
}

const unread = () => {};

export function ThreadTasksProvider({ messages, needs, pollMs, onLost, children }: {
  /** The whole conversation, also what the page does not draw. */
  messages: readonly AgentMessage[];
  needs: ThreadNeeds | undefined;
  /** How often to look while the event stream is down; 0 while it is up. */
  pollMs: number;
  /** A task is out of the person's reach since the thread was read. */
  onLost: () => void;
  children: ReactNode;
}): ReactNode {
  const followed = useMemo(() => reachableTasks(messages), [messages]);
  const [found, setFound] = useState<Record<string, Found>>({});
  const onFound = useCallback<OnFound>((task, now) => {
    setFound(({ [task]: _, ...others }) => (now ? { ...others, [task]: now } : others));
  }, []);
  const [waits, setWaits] = useLimitWaits();
  const [open, setOpen] = useState<string | null>(null);
  const [shown, setShown] = useState(false);

  const value = useMemo<ThreadTasks>(() => {
    const tasks = followed.flatMap((carded): ThreadTask[] => {
      const { task: named, action } = carded;
      const { [named.id]: known } = found;
      if (known?.lost) return [];
      return [{
        id: named.id, carded, project: action.project?.name ?? "",
        title: known?.task?.title ?? named.title, status: known?.task?.status ?? named.status,
        task: known?.task ?? null, error: known?.error, asks: known?.asks ?? false, advice: adviceFor(messages, named.id, known?.task?.dialog),
        setTask: known?.setTask ?? unread, refresh: known?.refresh ?? unread,
      }];
    });
    const limits = limitGroups(tasks.flatMap(({ id, task, carded, setTask, refresh }): Limited[] =>
      (task && found[id]?.limited ? [{ id, limit_stop: task.limit_stop, task, carded, setTask, refresh }] : [])));
    return {
      tasks, limits, needed: neededTasks(needs),
      isWaitedOut: (group) => waitsForReset(group, waits),
      setWaits,
      open: tasks.some(({ id }) => id === open) ? open : null,
      setOpen, shown, setShown,
    };
  }, [messages, followed, found, needs, waits, setWaits, open, shown]);

  return (
    <ThreadTasksContext.Provider value={value}>
      {followed.map((carded) => (
        <Follower
          key={carded.task.id}
          carded={carded}
          pollMs={pollMs}
          opened={value.open === carded.task.id}
          onLost={onLost}
          onFound={onFound}
        />
      ))}
      {children}
    </ThreadTasksContext.Provider>
  );
}
