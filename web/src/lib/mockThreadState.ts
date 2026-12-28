import { suggestedReplies } from "./agentChat";
import type { AgentMessage, AgentTaskRef, AgentThread, AgentThreadView, LimitStop, ThreadList, ThreadReason, ThreadState } from "./api";
import type { MockResponse } from "./mock";

/*
 * The one state of a demo thread, following the server
 * (internal/orchestrator/thread_state.go): it needs its person, works, or is
 * recent, decided on each read. A reason ends when it is dealt with; a reply
 * nobody answered and a failure also when the person marks them as handled.
 */

/** A task a thread started, as it is now. */
export interface MockTaskState extends AgentTaskRef {
  updated_at?: string;
  /** What it waits for in needs_input. */
  waits: "question" | "permission" | "spend_limit" | "input";
  /** The usage limit that stopped it. */
  limit?: LimitStop;
  /** In review it is a question about the code that Delta Agent still closes itself. */
  closing?: boolean;
}

const RANK: Record<ThreadState, number> = { needs_you: 0, working: 1, recent: 2 };
/** maxThreadPage in thread_state.go. */
const MAX_PAGE = 200;
/** model.AgentSkipsPassing: a skipped run that is no failure. */
const PASSING: readonly string[] = ["paused", "agent_paused", "missed", "busy", "platform_budget_reached", "automation_budget_reached"];

export function createThreadStateMock(deps: {
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  /** Whether the person can open the project now. */
  reaches(project: string): boolean;
  task(id: string): MockTaskState | undefined;
}) {
  /** Since when a task has its status, by its id. */
  const statusOf = new Map<string, { status: string; at: string }>();
  /** Activity that is no message: a failed turn, or news of a task. */
  const active = new WeakMap<AgentThreadView, string>();
  /** When a turn failed, by its opener. */
  const failedAt = new WeakMap<AgentMessage, string>();
  const handled = new WeakMap<AgentThreadView, Set<string>>();
  /** The last reply the person saw, and their own unread mark. */
  const reading = new WeakMap<AgentThreadView, { seen: number; marked: boolean }>();

  const lastReply = (thread: AgentThreadView) =>
    thread.messages.filter((message) => message.role === "assistant" && !message.stopped).at(-1)?.seq ?? 0;

  /** As after the upgrade, what a thread holds at the first look counts as read. */
  function readOf(thread: AgentThreadView) {
    let state = reading.get(thread);
    if (!state) reading.set(thread, (state = { seen: lastReply(thread), marked: Boolean(thread.unread) }));
    return state;
  }

  function since({ id, status, updated_at }: MockTaskState): string {
    const known = statusOf.get(id);
    if (known?.status === status) return known.at;
    const at = known ? deps.nowIso() : updated_at ?? deps.nowIso();
    statusOf.set(id, { status, at });
    return at;
  }

  function lastActivity(thread: AgentThreadView): string {
    return [thread.created_at, thread.messages.at(-1)?.created_at ?? "", active.get(thread) ?? ""].sort().at(-1)!;
  }

  /** Every reason, also those marked as handled. off: its agent is out of reach. */
  function needs(thread: AgentThreadView, off: boolean): { reasons: ThreadReason[]; working: boolean } {
    const reasons: ThreadReason[] = [];
    const openers = thread.messages.filter(({ role }) => role === "user");
    let working = openers.at(-1)?.state === "pending";
    if (!off) {
      // Going back to what the person last wrote: a turn nobody typed answers
      // nothing for them.
      let failed = false;
      let settled = false;
      for (const opener of openers.slice().reverse()) {
        const typed = !opener.follow_up && !opener.schedule;
        const reply = thread.messages.find(({ role, turn }) => role === "assistant" && turn === opener.turn);
        if (opener.state === "failed" && !settled && !failed && !(opener.schedule && PASSING.includes(opener.failure ?? ""))) {
          failed = true;
          reasons.push({ reason: "reply_failed", since: failedAt.get(opener) ?? opener.created_at, handle: `failed:${opener.seq}` });
        }
        if (reply) {
          if (!reply.stopped && suggestedReplies(reply.content).length) reasons.push({ reason: "reply", since: reply.created_at, handle: `reply:${reply.seq}` });
          break;
        }
        if (opener.state === "pending" || opener.state === "cancelled") settled = true;
        if (typed) break;
      }
    }
    const actions = thread.messages.flatMap((message) => message.actions ?? []);
    const asks = new Set<string>();
    const looked = new Set<string>();
    for (const { name, state, tasks = [], project } of actions) {
      const id = tasks[0]?.id;
      if (state !== "done" || !id || looked.has(id) || !/^(start_|ask_code|retry_task)/.test(name) || (project && !deps.reaches(project.id))) continue;
      looked.add(id);
      const task = deps.task(id);
      if (!task || task.status === "done" || task.status === "stopped") continue;
      const at = since(task);
      const about = { id: task.id, title: task.title, status: task.status };
      if (task.limit) {
        const { since: stopped, reset, queued } = task.limit;
        reasons.push({ reason: "usage_limit", since: stopped, task: about, handle: `limit:${id}:${Date.parse(stopped)}${reset ? ":reset" : ""}` });
        if (queued) working = true;
      } else if (task.status === "needs_input") {
        asks.add(id);
        reasons.push({ reason: task.waits, since: at, task: about });
      } else if (task.status === "failed") reasons.push({ reason: "task_failed", since: at, task: about, handle: `task:${id}:${Date.parse(at)}` });
      else if (task.status === "review" && !task.closing) reasons.push({ reason: "review", since: at, task: about });
      else working = true;
    }
    for (const { name, state, tasks = [], project, created_at } of actions) {
      if (project && !deps.reaches(project.id)) continue;
      if (state === "running") working = true;
      if (state !== "waiting" || off || (name === "answer_task" && asks.has(tasks[0]?.id ?? ""))) continue;
      reasons.push({ reason: "approval", since: created_at });
    }
    for (const { turn, plans = [] } of thread.messages) {
      for (const { state, project } of plans) {
        if (project && !deps.reaches(project.id)) continue;
        if (state === "creating") working = true;
        const written = thread.messages.find((message) => message.role === "assistant" && message.turn === turn);
        if (state === "draft" && !off) reasons.push({ reason: "plan", since: written?.created_at ?? thread.updated_at });
      }
    }
    return { reasons, working };
  }

  /** The thread with its state; shown is it as its person sees it, without its messages. */
  function describe(thread: AgentThreadView, shown: AgentThread): AgentThread {
    const { reasons, working } = needs(thread, Boolean(shown.agent_off));
    const [first, ...others] = reasons
      .filter(({ handle }) => !handle || !handled.get(thread)?.has(handle))
      .sort((a, b) => a.since.localeCompare(b.since));
    const read = readOf(thread);
    return {
      ...shown,
      unread: read.marked || lastReply(thread) > read.seen,
      last_activity_at: lastActivity(thread),
      state: first ? "needs_you" : working ? "working" : "recent",
      ...(first ? { needs_you: { ...first, count: others.length + 1, ...(others.length ? { others } : {}) } } : {}),
    };
  }

  const compare = (a: AgentThread, b: AgentThread) =>
    RANK[a.state ?? "recent"] - RANK[b.state ?? "recent"]
    || (a.needs_you && b.needs_you ? a.needs_you.since.localeCompare(b.needs_you.since) : b.last_activity_at.localeCompare(a.last_activity_at))
    || a.id.localeCompare(b.id);

  /** GET /api/threads: matches are what the search leaves, active every thread that counts. */
  function list(matches: AgentThread[], active: AgentThread[], params: URLSearchParams): ThreadList | MockResponse {
    const agent = params.get("agent") ?? "";
    const limit = params.get("limit") ? Number(params.get("limit")) : 0;
    const cursor = params.get("cursor");
    const from = cursor ? Number(cursor) : 0;
    if (params.get("limit") && (!Number.isInteger(limit) || limit < 1 || limit > MAX_PAGE)) {
      return deps.fail(400, "invalid_input", `limit must be 1 to ${MAX_PAGE}`);
    }
    if (!Number.isInteger(from) || from < 0) return deps.fail(400, "invalid_input", "cursor is not one this list gave");
    const keyOf = ({ agent_id }: AgentThread) => agent_id || "builtin";
    const agents: Record<string, number> = {};
    let total = 0;
    let elsewhere = 0;
    for (const thread of active) {
      if (thread.state !== "needs_you") continue;
      total++;
      agents[keyOf(thread)] = (agents[keyOf(thread)] ?? 0) + 1;
      if (agent && keyOf(thread) !== agent) elsewhere++;
    }
    const all = matches.filter((thread) => !agent || keyOf(thread) === agent).sort(compare);
    const needing = all.filter(({ state }) => state === "needs_you");
    const rest = all.slice(needing.length);
    const to = limit ? from + limit : rest.length;
    return {
      threads: [...(cursor ? [] : needing), ...rest.slice(from, to)],
      needs_you: { total, other_agents: elsewhere, agents },
      ...(to < rest.length ? { next_cursor: String(to) } : {}),
    };
  }

  return {
    describe,
    list,
    /** POST /api/threads/{id}/read: whether anything changed, or the refusal. */
    read(thread: AgentThreadView, seq: unknown, opened: unknown): MockResponse | boolean {
      if (!Number.isInteger(seq) || Number(seq) < 0) return deps.fail(400, "invalid_input", "seq must not be negative");
      const state = readOf(thread);
      const last = lastReply(thread);
      let changed = false;
      if (last > state.seen && last <= Number(seq)) {
        state.seen = last;
        changed = true;
      }
      if (opened === true && state.marked) {
        state.marked = false;
        changed = true;
      }
      return changed;
    },
    /** POST /api/threads/{id}/unread: whether anything changed. */
    markUnread(thread: AgentThreadView): boolean {
      const state = readOf(thread);
      const changed = !state.marked;
      state.marked = true;
      return changed;
    },
    /** The person wrote in the thread, so their own mark goes. */
    wrote(thread: AgentThreadView) {
      readOf(thread).marked = false;
    },
    /** Something happened in the thread that is no message; failed is the opener of a turn that did. */
    touch(thread: AgentThreadView, failed?: AgentMessage) {
      active.set(thread, deps.nowIso());
      if (failed) failedAt.set(failed, deps.nowIso());
    },
    /** Whether the task's status is new, so open pages read the threads that show it again. */
    taskChanged(id: string): boolean {
      const task = deps.task(id);
      if (!task) return statusOf.delete(id);
      const before = statusOf.get(id)?.status;
      since(task);
      return before !== task.status;
    },
    /** POST /api/threads/{id}/handled: null once it is marked. */
    handle(thread: AgentThreadView, off: boolean, handle: unknown): MockResponse | null {
      if (typeof handle !== "string" || !handle) return deps.fail(400, "invalid_input", "handle is required");
      if (!needs(thread, off).reasons.some((reason) => reason.handle === handle)) {
        return deps.fail(409, "illegal_transition", "the thread no longer waits for this");
      }
      handled.set(thread, (handled.get(thread) ?? new Set()).add(handle));
      return null;
    },
  };
}
