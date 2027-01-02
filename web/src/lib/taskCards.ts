import type { AgentAction, AgentDialog, AgentMessage, AgentTaskRef, DiffResult, LimitStop, ServerEvent, SwitchRecommendation, SwitchTaskInput, Task, TaskSwitchOptions, ThreadNeeds } from "./api";

/* What the live task cards of an Agent chat go by (pages/agent/TaskCard.tsx).
   No React and no i18n, so node --test can import it (scripts/taskCards.test.mjs). */

/** Actions that set a task to work: the newest one for a task carries its card. */
const STARTS: readonly string[] = ["start_issue", "start_task", "ask_code", "retry_task", "start_queued_task", "follow_up_task", "run_automation"];

/** A task that has a card in the thread, and the action that carries it. */
export interface CardedTask {
  task: AgentTaskRef;
  action: AgentAction;
}

/** Every task the thread's agent set to work, the first started one first. */
export function cardedTasks(messages: readonly AgentMessage[]): CardedTask[] {
  const cards = new Map<string, CardedTask>();
  const note = (action: AgentAction) => {
    const task = action.tasks?.[0];
    if (action.state === "done" && STARTS.includes(action.name) && task) cards.set(task.id, { task, action });
  };
  // A plan starts its tasks once, so a later action on one is the newer.
  for (const { plans } of messages) for (const { items } of plans ?? []) for (const { start } of items) if (start) note(start);
  for (const { actions } of messages) for (const action of actions ?? []) note(action);
  return [...cards.values()];
}

/** Which action carries the card of each task: task id to action id. */
export const cardActions = (messages: readonly AgentMessage[]): Record<string, string> =>
  Object.fromEntries(cardedTasks(messages).map(({ task, action }) => [task.id, action.id]));

/** Where a card is on the page, for the marks of automatic turns that point at it. */
export const taskCardId = (task: string) => `agent-task-${task}`;

/**
 * Whether an event can change the card of `task`. A queued task's place and
 * hold also move with the queue, and the card of a done one follows its
 * `issue`, which is left to close. Changed accounts can put it out of reach.
 * Its own events are enough otherwise: a card names no other task.
 */
export function changesCard(event: ServerEvent, task: string, queued: boolean, issue?: string): boolean {
  if (event.type === "queue.updated") return queued;
  if (event.type === "users.updated") return true;
  return event.task_id === task || (issue !== undefined && event.issue_id === issue);
}

/* ── Requests above the message box (pages/agent/WaitingRequests.tsx) ───── */

const ENDED: readonly string[] = ["done", "stopped"];

/**
 * Whether to read a task for what it asks. One that ended asks nothing, until
 * an event says it works again: a thread can hold many of them. One that
 * failed may have reached a usage limit at its start.
 */
export const mayAsk = (status: string, touched: boolean): boolean => touched || !ENDED.includes(status);

const REQUEST_EVENTS: readonly string[] = ["task.needs_input", "task.question", "task.updated", "task.deleted", "run.updated"];

/** Whether an event says that `task` changed in a way that can change what it asks: not each message of a turn. */
export const touchesRequest = (event: ServerEvent, task: string): boolean =>
  event.task_id === task && REQUEST_EVENTS.includes(event.type);

/**
 * What a task waits for from the person: a dialog that can be answered here,
 * a screen Delta Agent could not read, or a message after its spend limit.
 */
export type HeldBy = "dialog" | "unread" | "spend";

export function heldBy({ status, dialog, spend, limit_stop }: Pick<Task, "status" | "dialog" | "spend" | "limit_stop">): HeldBy | null {
  // At a usage limit the menu on the screen is the CLI's own: LimitStops.tsx says how to go on.
  if (status !== "needs_input" || limit_stop) return null;
  if (dialog) return "dialog";
  return spend?.paused ? "spend" : "unread";
}

/** The secrets a task asks to read, for the admin who decides on them. */
export const pendingSecrets = ({ secret_requests }: Pick<Task, "secret_requests">, admin: boolean) =>
  admin ? (secret_requests ?? []).filter(({ status }) => status === "pending") : [];

const firstLine = (text: string | undefined) => text?.split("\n").map((line) => line.trim()).find(Boolean) ?? "";

/**
 * One line that names what a dialog is about: the command, file, address or
 * tool, else its question, with what it is about when that is one line too
 * (Antigravity's file).
 */
export function dialogLine({ request, question, title, context }: Pick<AgentDialog, "request" | "question" | "title" | "context">): string {
  const asked = request?.command || request?.lines?.[0] || request?.paths?.[0] || request?.url || request?.tool || request?.name || request?.title;
  if (firstLine(asked)) return firstLine(asked);
  const about = context?.trim().includes("\n") ? "" : firstLine(context);
  return [firstLine(question) || firstLine(title), about].filter(Boolean).join(" ") || firstLine(context);
}

/**
 * The request that is open among those that wait, in their order. `picked` is
 * the person's own choice: a task, or null once they closed it. Without one,
 * or when it was settled, the first is open.
 *
 * `beside` is the task open in the bar beside the chat. While it waits it is
 * answered there, so here it stays closed, and no other opens by itself: one
 * form at a time.
 */
export function openRequest(waiting: readonly string[], picked: string | null | undefined, beside?: string): string | undefined {
  if (beside !== undefined && waiting.includes(beside)) {
    return picked && picked !== beside && waiting.includes(picked) ? picked : undefined;
  }
  if (picked === null) return undefined;
  return picked !== undefined && waiting.includes(picked) ? picked : waiting[0];
}

/* ── Every task of a thread, beside the chat (pages/agent/TaskBar.tsx) ──── */

/** The tasks a person may see: the server names the project only for who can open it. */
export const reachableTasks = (messages: readonly AgentMessage[]): CardedTask[] =>
  cardedTasks(messages).filter(({ action }) => Boolean(action.project?.name));

/** Where a task stands for the person: it waits for them, goes on, or is over. */
export type TaskTier = "waiting" | "active" | "finished";

/** The tasks that the server says the thread needs its person for, those they set aside left out. */
export const neededTasks = (needs: ThreadNeeds | undefined): ReadonlySet<string> =>
  new Set((needs ? [needs, ...(needs.others ?? [])] : []).flatMap(({ task }) => task?.id ?? []));

/**
 * What a task is to the person now. `asks`: it has a request they can settle,
 * or a usage limit they have not decided on. Work to review, a failure and a
 * request that is not read yet count while the thread needs them for it, as in
 * the list of threads.
 */
export function taskTier({ id, status, asks }: { id: string; status: string; asks: boolean }, needed: ReadonlySet<string>): TaskTier {
  if (asks || (needed.has(id) && ["needs_input", "review", "failed"].includes(status))) return "waiting";
  return status === "failed" || ENDED.includes(status) ? "finished" : "active";
}

/** Within a tier: a request before a review before a failure, and a failure before what ended well. */
const urgency = ({ status, asks }: { status: string; asks: boolean }) => (asks ? 0 : status === "review" ? 1 : status === "failed" ? 2 : 3);

/** The tasks by tier, in the order they were started; of the finished ones the newest first. */
export function tasksByTier<T extends { id: string; status: string; asks: boolean }>(tasks: readonly T[], needed: ReadonlySet<string>): Record<TaskTier, T[]> {
  const tiers: Record<TaskTier, T[]> = { waiting: [], active: [], finished: [] };
  for (const task of tasks) tiers[taskTier(task, needed)].push(task);
  tiers.waiting.sort((a, b) => urgency(a) - urgency(b));
  tiers.finished.reverse().sort((a, b) => urgency(a) - urgency(b));
  return tiers;
}

const FINISHED_SHOWN = 3;

/** How many finished tasks stand in the list before the rest is asked for: a button for one more would take its place. */
export const finishedShown = (count: number): number => (count <= FINISHED_SHOWN + 1 ? count : FINISHED_SHOWN);

/* ── Tasks that a usage limit stopped (pages/agent/LimitStops.tsx) ──────── */

/** Tasks that the same limit of the same subscription stopped: one suggestion for all of them. */
export interface LimitGroup<T extends LimitedTask = LimitedTask> {
  key: string;
  stop: LimitStop;
  tasks: T[];
}
type LimitedTask = Pick<Task, "id" | "limit_stop">;

/** The first reset is the group's: from then on it is worth a look. */
export function limitGroups<T extends LimitedTask>(tasks: readonly T[]): LimitGroup<T>[] {
  const groups = new Map<string, LimitGroup<T>>();
  for (const task of tasks) {
    const stop = task.limit_stop;
    if (!stop) continue;
    // A queued task and one that ran can name the limit differently, and only
    // one that ran knows of a reset.
    const key = JSON.stringify([stop.kind, stop.account, stop.runner ?? "", stop.window ?? "", Boolean(stop.reset)]);
    const group = groups.get(key);
    if (!group) {
      groups.set(key, { key, stop, tasks: [task] });
      continue;
    }
    group.tasks.push(task);
    if (stop.resets_at && (!group.stop.resets_at || Date.parse(stop.resets_at) < Date.parse(group.stop.resets_at))) group.stop = stop;
  }
  return [...groups.values()];
}

/** What a person set aside until the reset: this stop of this task, so that the next one asks again. */
export const limitWait = ({ id, limit_stop }: LimitedTask): string => `${id} ${limit_stop?.since ?? ""}`;

/** Whether a group waits for its reset, as the person chose for each task in it. Once the limit has reset it asks again. */
export const waitsForReset = ({ stop, tasks }: LimitGroup, waits: readonly string[]): boolean =>
  !stop.reset && tasks.every((task) => waits.includes(limitWait(task)));

/** What a switch to the recommendation asks of the server. */
export const switchInput = ({ kind, account, model, effort }: SwitchRecommendation, keepSession: boolean): SwitchTaskInput => ({
  agent_kind: kind, ...(kind === "claude" ? { agent_account: account } : {}), agent_model: model, agent_effort: effort ?? "",
  ...(keepSession ? { keep_session: true } : {}),
});

/** Whether a switch to the recommendation can keep the agent's session. */
export const keepsSession = ({ recommended, subscriptions }: TaskSwitchOptions): boolean =>
  subscriptions.some((sub) => sub.keeps_session && sub.kind === recommended?.kind && sub.account === recommended.account);

/** How a task goes on where it is once its limit has reset: null when only its own page can. */
export function goOnBy({ status, run }: Pick<Task, "status" | "run">): "message" | "retry" | null {
  if (status === "failed") return "retry";
  if (status !== "review") return null;
  return run && run.status !== "ended" ? "message" : "retry";
}

export interface ChangeStats {
  files: number;
  additions: number;
  deletions: number;
}

/**
 * What a task changed, in numbers. In a shared checkout where the task's own
 * edits are known, only the files it touched count: the rest is other work.
 */
export function changeStats({ mode, attributed, files }: Pick<DiffResult, "mode" | "attributed" | "files">): ChangeStats {
  const own = mode === "snapshot" && attributed ? files.filter((file) => file.touched) : files;
  return own.reduce(
    (sum, file) => ({
      files: sum.files + 1,
      additions: sum.additions + file.additions,
      deletions: sum.deletions + file.deletions,
    }),
    { files: 0, additions: 0, deletions: 0 },
  );
}
