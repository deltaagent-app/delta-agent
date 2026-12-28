import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type Dispatch,
  type SetStateAction,
} from "react";
import {
  getConversation,
  getTask,
  type Message,
  type Task,
} from "../lib/api";
import { isTaskDetailEvent } from "../lib/eventRouting";
import { sameResponse } from "../lib/sameResponse";
import { useServerEvents } from "../lib/serverEvents";
import { useApi } from "./useApi";
import { useEventRefresh } from "./useEventRefresh";

/** Messages asked for per conversation request; a full page means read on. */
const CONVERSATION_PAGE = 500;

export interface UseTaskOptions {
  pollMs: number;
}

/** Tasks whose events can change this task's view: its parents, children and subtasks. */
function relationIds(task: Task | null): ReadonlySet<string> {
  const ids = new Set<string>();
  if (!task) return ids;
  if (task.parent_id) ids.add(task.parent_id);
  if (task.depends_on) ids.add(task.depends_on);
  for (const id of task.children ?? []) ids.add(id);
  for (const sub of task.subtasks ?? []) ids.add(sub.id);
  return ids;
}

export interface UseTaskResult {
  task: Task | null;
  messages: Message[];
  loading: boolean;
  error: unknown;
  refreshing: boolean;
  conversationLoading: boolean;
  conversationError: unknown;
  refresh: () => void;
  refreshConversation: () => void;
  setTask: Dispatch<SetStateAction<Task | null>>;
}

/**
 * Reads every message after afterSeq. The server returns at most one page per
 * request, so a long run (or a gap after a missed event) takes several; stopping
 * at the first page would leave the newest messages, the final reply among
 * them, off screen until some later event.
 */
async function readConversation(
  id: string,
  afterSeq: number,
  signal: AbortSignal,
): Promise<{ messages: Message[]; cursor: number }> {
  const messages: Message[] = [];
  let cursor = afterSeq;
  for (;;) {
    const response = await getConversation(id, cursor, CONVERSATION_PAGE, signal);
    messages.push(...response.messages);
    let next = Math.max(cursor, response.cursor || 0);
    for (const message of response.messages) {
      if (message.seq > next) next = message.seq;
    }
    const full = response.messages.length >= CONVERSATION_PAGE;
    if (!full || next <= cursor) return { messages, cursor: next };
    cursor = next;
  }
}

function mergeMessages(previous: Message[], incoming: Message[]): Message[] {
  const byId = new Map<string, Message>();
  for (const message of previous) byId.set(message.id, message);
  for (const message of incoming) byId.set(message.id, message);
  // Transcript messages arrive asynchronously, so a local user turn can get a
  // lower seq than the assistant reply it followed. Render in wall-clock order
  // and use seq only to break ties.
  return [...byId.values()].sort((a, b) => {
    const at = Date.parse(a.created_at);
    const bt = Date.parse(b.created_at);
    if (!Number.isNaN(at) && !Number.isNaN(bt) && at !== bt) return at - bt;
    return a.seq - b.seq;
  });
}

export function useTask(id: string, options: UseTaskOptions): UseTaskResult {
  const relatedRef = useRef<ReadonlySet<string>>(new Set());
  const issueRef = useRef<string>("");
  const taskRefresh = useEventRefresh((event) => {
    if (event.type.startsWith("issue.")) {
      return Boolean(issueRef.current) && event.issue_id === issueRef.current;
    }
    return isTaskDetailEvent(event, id, relatedRef.current);
  });
  const taskApi = useApi(
    (signal) => getTask(id, signal),
    [id, taskRefresh],
    { pollMs: options.pollMs },
  );
  const task = taskApi.data;
  relatedRef.current = relationIds(task);
  issueRef.current = task?.issue?.id ?? task?.issue_id ?? "";
  const runId = task?.run?.id ?? null;

  const [messages, setMessages] = useState<Message[]>([]);
  const [conversationLoading, setConversationLoading] = useState(false);
  const [conversationError, setConversationError] = useState<unknown>(null);

  const cursorRef = useRef(0);
  // The read in flight, and whether something asked for another while it ran.
  const readingRef = useRef<AbortController | null>(null);
  const againRef = useRef(false);
  const lastRunRef = useRef<string | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      readingRef.current?.abort();
    };
  }, []);

  /**
   * Brings the conversation up to date. replace rebuilds it from seq zero and
   * cancels any read in flight. An incremental call while a read is running
   * does not cancel it, which under a busy event stream could cancel every read
   * before one lands; it marks the read to go once more after the cursor.
   */
  const loadConversation = useCallback(
    async (replace: boolean): Promise<void> => {
      if (!runId) return;
      if (!replace && readingRef.current) {
        againRef.current = true;
        return;
      }
      readingRef.current?.abort();
      const controller = new AbortController();
      readingRef.current = controller;
      if (replace) setConversationLoading(true);

      let fresh = replace;
      try {
        do {
          againRef.current = false;
          const result = await readConversation(
            id,
            fresh ? 0 : cursorRef.current,
            controller.signal,
          );
          if (controller.signal.aborted || !mountedRef.current) return;
          const reset = fresh;
          if (reset || result.messages.length > 0) {
            setMessages((previous) => {
              const next = mergeMessages(reset ? [] : previous, result.messages);
              return sameResponse(previous, next) ? previous : next;
            });
          }
          cursorRef.current = result.cursor;
          fresh = false;
          setConversationError(null);
        } while (againRef.current);
      } catch (error) {
        if (controller.signal.aborted || !mountedRef.current) return;
        setConversationError(error);
      } finally {
        if (readingRef.current === controller) {
          readingRef.current = null;
          if (mountedRef.current) setConversationLoading(false);
        }
      }
    },
    [id, runId],
  );

  useEffect(() => {
    if (!runId) {
      lastRunRef.current = null;
      cursorRef.current = 0;
      setMessages([]);
      setConversationLoading(false);
      return;
    }
    if (lastRunRef.current === runId) return;
    lastRunRef.current = runId;
    cursorRef.current = 0;
    setMessages([]);
    void loadConversation(true);
  }, [runId, loadConversation]);

  // Each event is handled on its own: several frames can land in one render,
  // and a turn's last message.appended must not hide behind another task's
  // event in the same batch. Only a message of this task changes the
  // conversation; task and run events belong to the task read above.
  useServerEvents((event) => {
    if (event.type === "resync") {
      // The server could not replay the gap: rebuild the conversation from
      // sequence zero instead of appending after the cursor.
      cursorRef.current = 0;
      void loadConversation(true);
      return;
    }
    if (event.type !== "message.appended" || event.task_id !== id) return;
    // A frame for a message at or before the cursor is already on screen.
    if (event.seq && event.seq <= cursorRef.current) return;
    void loadConversation(false);
  });

  useEffect(() => {
    if (!runId || !options.pollMs || options.pollMs <= 0) return;
    const interval = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      void loadConversation(false);
    }, options.pollMs);
    return () => window.clearInterval(interval);
  }, [runId, options.pollMs, loadConversation]);

  const refreshConversation = useCallback(() => {
    void loadConversation(false);
  }, [loadConversation]);

  const refresh = useCallback(() => {
    taskApi.refresh();
    void loadConversation(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [taskApi.refresh, loadConversation]);

  return {
    task,
    messages,
    loading: taskApi.loading && !taskApi.data,
    error: taskApi.error,
    refreshing: taskApi.refreshing,
    conversationLoading,
    conversationError,
    refresh,
    refreshConversation,
    setTask: taskApi.setData,
  };
}
