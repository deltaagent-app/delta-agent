import type { ActionRequest, AgentAction, AgentLimitReason, AgentLimits, AgentTaskRef, IssueDetail, Task } from "./api";
import type { MockTaskState } from "./mockThreadState";
import type { MockResponse } from "./mock";
import { limitReached, type AgentDay } from "./mockAgentLimits";
import type { AgentBy } from "./mockIssueActions";
import type { createStartOptionsMock } from "./mockStartOptions";
import { cleanOptions, optionsOf } from "./startOptions";

/*
 * What a demo agent does with tasks, following the server
 * (internal/orchestrator/thread_task_actions.go, thread_answer_action.go,
 * thread_close_action.go, thread_push_action.go, thread_finish_action.go, thread_task_manage.go): the same inputs, the same reasons to wait and the
 * same refusals. The tasks themselves are the demo's
 * own, so a start answers later: the card runs until then.
 */

const NAMES = ["start_issue", "start_task", "ask_code", "reply_task", "retry_task", "stop_task", "answer_task", "reorder_queue", "close_task", "push_task", "finish_task",
  "edit_task", "start_queued_task", "link_task", "unlink_task", "follow_up_task", "hand_back_subtasks",
  "pause_project", "resume_project", "stop_all_tasks", "watch_task"] as const;
/** The brakes of a project and watching (internal/orchestrator/thread_control_actions.go). */
const CONTROLS: readonly string[] = ["pause_project", "resume_project", "stop_all_tasks", "watch_task"];
const STARTS: readonly string[] = ["start_issue", "start_task", "ask_code", "retry_task", "start_queued_task", "follow_up_task", "run_automation"];
const ENDED: readonly string[] = ["done", "failed", "stopped"];

/** An action on tasks that a demo reply asks for; a new task starts where the agent acts. */
export interface MockTaskAction {
  name: (typeof NAMES)[number];
  input: Record<string, unknown>;
}

export const isTaskAction = (action: { name: string }): action is MockTaskAction => (NAMES as readonly string[]).includes(action.name);

/** An ordinary question of a task's agent: never a permission prompt. */
export interface MockQuestion {
  id: string;
  text: string;
  options: readonly string[];
}

/** What these actions need from the rest of the mock. */
export interface AgentTasks {
  /** The question a task waits on; undefined when only the person can decide. */
  question?(id: string): MockQuestion | undefined;
  /** Gives the answer as the task's page does. */
  answer?(id: string, answer: { question: string; options: readonly number[]; text: string }): Promise<MockResponse>;
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  task(id: string): Task | undefined;
  /** An issue of the project by identifier or id. */
  issue(ref: unknown, projectId: string): IssueDetail | undefined;
  /** Every task of an issue. */
  issueTasks(issueId: string): Task[];
  /** The project pause, stop-all and watching, as the person's own routes do them. */
  paused(projectId: string): boolean;
  stoppable(projectId: string): { tasks: string[]; queued: number };
  brake(path: string, body: Record<string, unknown>): Promise<MockResponse>;
  watch(id: string, on: boolean): Promise<MockResponse>;
  /** The options a start can have (mockStartOptions.ts). */
  options?: ReturnType<typeof createStartOptionsMock>;
  /** What a task cost today, in cents. */
  cost?(id: string): number;
  /** Whether the subscription a task runs on has less left than this percentage. */
  nearlyUsed?(task: Task, percent: number): boolean;
  /** Starts a task, for an issue or without one: 201 with the task, or the refusal. choose.keep_free is what no subscription it picks may have less left than. */
  start(by: AgentBy, projectId: string, input: { issue?: string; title?: string; prompt?: string; choose: unknown } & Record<string, unknown>): Promise<MockResponse>;
  /** Asks something about the code: 201 with the task that answers, or 200 when the earlier one goes on. */
  ask?(by: AgentBy, projectId: string, input: { question: string; task_id: string; route: string; choose: unknown }): Promise<MockResponse>;
  /** Does what the task's page does; reply signs the message with the agent's name. */
  change(by: AgentBy, id: string, what: "reply" | "retry" | "stop", message?: string): Promise<MockResponse>;
  reorder(projectId: string, ids: string[]): Promise<MockResponse>;
  /** Calls a route of the demo, as the person's page does. */
  request?(method: string, path: string, body?: unknown): Promise<MockResponse>;
  /** Merges a task's work and marks it done when every condition holds (mockAgentFinish.ts). */
  finish?(by: AgentBy, id: string): MockResponse;
  /** Why an agent cannot mark a task done on its judgement, and doing it (mockAgentFinish.ts). */
  closeRefusal?(id: string): string | undefined;
  close?(by: AgentBy, id: string, reason: string, accepted: boolean): MockResponse;
  /** Why the branch of a task cannot be pushed, what a push sends out, and doing it (mockTaskPush.ts). */
  pushRefusal?(id: string, draft: boolean): string | undefined;
  pushShown?(id: string, draft: boolean): Record<string, unknown>;
  push?(by: AgentBy, id: string, draft: boolean): MockResponse;
  /** Whether a check of the task still runs. */
  checking?(id: string): boolean;
  /** What a task in needs_input waits for. */
  waits?(id: string): MockTaskState["waits"];
  /** The usage limit that stopped the task. */
  limit?(id: string): MockTaskState["limit"];
}

const text = (value: unknown) => (typeof value === "string" ? value : "");
const numbers = (value: unknown) => (Array.isArray(value) ? value.filter((item): item is number => typeof item === "number") : []);
const toRef = ({ id, title, status }: Task): AgentTaskRef => ({ id, title, status });
const message = (refused: MockResponse) =>
  (refused.body as { error?: { message?: string } }).error?.message?.replace(/^queue_full: (.*)$/, "there is no place for another run now ($1); try again when a task has ended");

export function createTaskActionsMock(deps: AgentTasks) {
  const conflict = (why: string) => deps.fail(409, "conflict", why);
  const open = (issueId: string) => deps.issueTasks(issueId).filter((task) => !ENDED.includes(task.status));
  const ref = (id: string) => {
    const task = deps.task(id);
    return task && toRef(task);
  };

  /** Whether the task of a question takes the next one itself. */
  const goesOnIn = ({ question, status }: Task) =>
    Boolean(question) && !question?.taken_over && !question?.cleaned && (status === "done" || status === "review");

  /** The action's title, and the issue or tasks its card names. */
  function describe({ name, input }: MockTaskAction, project: { id: string; name: string }): Pick<AgentAction, "title" | "issue" | "tasks" | "queued"> {
    if (name === "pause_project" || name === "resume_project") return { title: project.name };
    if (name === "stop_all_tasks") {
      const { tasks, queued } = deps.stoppable(project.id);
      return { title: project.name, queued, tasks: tasks.map(ref).filter((task) => task !== undefined) };
    }
    if (name === "start_task") return { title: text(input.title) };
    if (name === "ask_code") {
      // Where a next question goes is settled when it is asked, as on the server.
      const earlier = deps.task(text(input.task_id));
      if (earlier) input.route = !input.named && goesOnIn(earlier) ? "same_session" : "new_task";
      const title = text(input.question).replace(/\s+/g, " ").trim();
      return { title: title.length > 120 ? `${title.slice(0, 119)}…` : title, ...(earlier ? { tasks: [toRef(earlier)] } : {}) };
    }
    if (name === "start_issue") {
      const issue = deps.issue(input.issue, project.id);
      if (!issue) return { title: text(input.issue) };
      const { id, identifier, title, status, priority } = issue;
      return { title, issue: { id, identifier, title, status, priority } };
    }
    if (name === "reorder_queue") {
      return { title: project.name, tasks: (input.task_ids as string[]).map(ref).filter((task) => task !== undefined) };
    }
    const task = ref(text(input.task_id));
    if (name === "follow_up_task") {
      input.parent = task?.title ?? "";
      return { title: text(input.title) };
    }
    if (name === "answer_task") {
      // The card shows the question and the chosen options in words.
      const asked = deps.question?.(text(input.task_id));
      Object.assign(input, { asked: asked?.text ?? "", picked: numbers(input.options).map((index) => asked?.options[index] ?? "") });
    }
    if (name === "push_task" && task) {
      input.title = text(input.title) || task.title;
      if (!deps.pushRefusal?.(task.id, Boolean(input.draft))) input.shown = deps.pushShown?.(task.id, Boolean(input.draft));
    }
    return { title: task?.title ?? text(input.task_id), ...(task ? { tasks: [task] } : {}) };
  }

  /** Why the action cannot be done now; null when it can. */
  function refuse({ name, input }: Pick<AgentAction, "name" | "input">, projectId: string): MockResponse | null {
    if (name === "pause_project" || name === "stop_all_tasks") return null;
    if (name === "resume_project") return deps.paused(projectId) ? null : conflict("this project is not paused");
    if (name === "start_task" || name === "start_issue") {
      const refused = deps.options?.refuse(input.options);
      if (refused) return refused;
    }
    if (name === "start_task") return null;
    if (name === "ask_code") {
      if (!text(input.question)) return deps.fail(400, "invalid_input", "question is required");
      if (!input.task_id) return null;
      const earlier = deps.task(text(input.task_id));
      if (!earlier) return deps.fail(404, "not_found", `task ${text(input.task_id)} not found`);
      if (!earlier.question) return conflict("this task does not answer a question about the code; leave out task_id");
      return ["done", "review", "failed", "stopped"].includes(earlier.status) ? null : conflict("this task still works on the question before; ask when it has answered");
    }
    if (name === "start_issue") {
      const issue = deps.issue(input.issue, projectId);
      if (!issue) return deps.fail(404, "not_found", `issue ${text(input.issue)} not found`);
      if (issue.status === "triage" || issue.status === "deferred") return conflict(`this issue is in ${issue.status}; a person accepts it first`);
      if (issue.status === "done" || issue.status === "cancelled") return conflict("this issue is closed; only a person reopens it");
      const running = open(issue.id)[0];
      return running && !input.again
        ? conflict(`${issue.identifier} already has a task that is not finished: “${running.title}”`)
        : null;
    }
    if (name === "reorder_queue") {
      return (input.task_ids as string[]).some((id) => deps.task(id)?.status !== "queued") ? conflict("a task is not in the queue any more") : null;
    }
    const task = deps.task(text(input.task_id));
    if (!task) return deps.fail(404, "not_found", `task ${text(input.task_id)} not found`);
    if (name === "edit_task" || name === "start_queued_task") {
      return task.status === "queued" ? null : conflict(`this task has left the queue: it is ${task.status.replace("_", " ")}`);
    }
    if (name === "link_task" || name === "unlink_task") {
      const issue = deps.issue(input.issue, projectId);
      if (!issue) return deps.fail(404, "not_found", `issue ${text(input.issue)} not found`);
      if (name === "unlink_task") return task.issue_id === issue.id ? null : conflict(`this task is not linked to ${issue.identifier}`);
      return task.issue_id === issue.id ? conflict(`this task is linked to ${issue.identifier} already`) : null;
    }
    if (name === "follow_up_task") return text(input.brief).trim() ? null : deps.fail(400, "invalid_input", "brief is required: the task knows nothing but its brief");
    if (name === "hand_back_subtasks") return null; // the route refuses
    if (name === "reply_task" && task.question) return conflict("this task only answers a question about the code; ask the next one with ask_code and its task_id");
    if (name === "watch_task") return null;
    if (name === "stop_task") return ENDED.includes(task.status) ? conflict(`this task has ended already: it is ${task.status}`) : null;
    if (name === "retry_task") {
      return task.status === "failed" || task.status === "stopped" ? null : conflict(`this task has not ended: it is ${task.status}`);
    }
    if (name === "finish_task" && task.question) return conflict("this task only answers a question about the code: there is nothing to merge");
    if (name === "finish_task") return task.status === "done" ? conflict("this task is done already") : null;
    if (name === "close_task") {
      if (!text(input.reason)) return deps.fail(400, "invalid_input", "reason must be 1 to 500 characters");
      const holds = task.status === "done" ? "this task is done already" : deps.closeRefusal?.(task.id);
      return holds ? conflict(holds) : null;
    }
    if (name === "push_task") {
      const holds = deps.pushRefusal?.(task.id, Boolean(input.draft));
      return holds ? conflict(holds) : null;
    }
    if (name === "answer_task") {
      if (task.status !== "needs_input") return conflict(`this task asks nothing now: it is ${task.status.replace("_", " ")}`);
      const asked = deps.question?.(task.id);
      if (!asked) return conflict("this task waits for a decision that only the person makes; they do that on the task's card or page");
      if (asked.id !== input.question_id) return conflict("this task asks something else now; read it again with get_task");
      const picks = numbers(input.options);
      if (picks.some((index) => !asked.options[index])) return deps.fail(400, "invalid_input", "that is not an option that answers this question");
      return picks.length || text(input.text) ? null : deps.fail(400, "invalid_input", "name an option, or give text");
    }
    if (task.status === "needs_input") {
      return conflict("this task waits for an answer: read it with get_task; answer_task answers a question, and only the person decides on anything else");
    }
    return task.status === "review" || task.status === "waiting" ? null : conflict("this task is still working; it takes a message when its turn ends");
  }

  /** An answer in the agent's own words can carry text of the chat into the task. */
  const ownWords = ({ name, input }: MockTaskAction) => name === "answer_task" && text(input.text) !== "";

  /** Why the action waits for the person, nothing when the agent may do it, and the limit it reached. */
  function approval(
    { name, input }: MockTaskAction, projectId: string, level: string, limits: Required<AgentLimits>, day: AgentDay,
  ): { approval?: string; limit?: AgentLimitReason } {
    if (name === "resume_project") return { approval: "resuming" };
    if (name === "stop_all_tasks" && level !== "autopilot") return { approval: level === "ask" ? "ask_first" : "stop_all" };
    if (CONTROLS.includes(name)) return level === "ask" ? { approval: "ask_first" } : {};
    if (name === "finish_task") return {}; // done or refused, never a question (mayFinish)
    if (name === "close_task") return { approval: "closing" }; // unless the person allows it (mayClose)
    if (name === "push_task") return { approval: "pushing" }; // unless the person allows it (mayPush)
    if (ownWords({ name, input })) return { approval: "own_words" };
    const starts = STARTS.includes(name);
    const limit = starts || name === "reply_task" ? limitReached(limits, day, starts) : undefined;
    const issue = name === "start_issue" ? deps.issue(input.issue, projectId)?.id : deps.task(text(input.task_id))?.issue_id;
    const asks = level === "manage" && starts && issue && open(issue).length ? "open_task" : undefined;
    const why = asks ?? limit ?? (level === "ask" ? "ask_first" : undefined);
    return { ...(why ? { approval: why } : {}), ...(limit ? { limit } : {}) };
  }

  /** The actions of thread_task_manage.go, through the routes of the task's page. */
  async function manage(name: string, input: Record<string, unknown>, projectId: string): Promise<MockResponse> {
    const id = text(input.task_id);
    const path = `/api/tasks/${encodeURIComponent(id)}`;
    const send = async (method: string, at: string, body?: unknown) =>
      (await deps.request?.(method, at, body)) ?? deps.fail(404, "not_found", "not found");
    const about = (answer: MockResponse) => (answer.status < 300 ? { status: 200, body: deps.task(id) } : answer);
    switch (name) {
      case "edit_task": {
        const { title, brief, add_to_brief: add, depends_on, worktree } = input;
        const prompt = add ? `${deps.task(id)?.prompt ?? ""}\n\n${text(add)}`.trim() : brief;
        return send("PATCH", path, { title, prompt, depends_on, worktree });
      }
      case "start_queued_task":
        return send("POST", `${path}/start`, {});
      case "follow_up_task":
        return send("POST", `${path}/followup`, { title: input.title, prompt: input.brief });
      case "hand_back_subtasks":
        return about(await send("POST", `${path}/handback`, { subtask_ids: input.subtask_ids ?? [] }));
      default: {
        const issue = encodeURIComponent(deps.issue(input.issue, projectId)?.id ?? "");
        const linked = name === "link_task"
          ? await send("POST", `/api/issues/${issue}/tasks`, { task_id: id })
          : await send("DELETE", `/api/issues/${issue}/tasks/${encodeURIComponent(id)}`);
        return about(linked);
      }
    }
  }

  const keptFree = () => deps.fail(409, "kept_free", "less is left of the subscription than the part kept free for the person");

  async function act(by: AgentBy, { name, input, approval: asked }: Pick<AgentAction, "name" | "input" | "approval">, projectId: string, keep: number): Promise<MockResponse> {
    const choose = { difficulty: input.difficulty, reason: input.reason, ...(input.named ? { named: input.named } : {}), ...(keep ? { keep_free: keep } : {}) };
    const goesOn = name === "reply_task" || name === "retry_task" ? deps.task(text(input.task_id)) : undefined;
    if (goesOn && keep && deps.nearlyUsed?.(goesOn, keep)) return keptFree();
    switch (name) {
      case "start_issue": {
        const issue = deps.issue(input.issue, projectId);
        const options = optionsOf({ input });
        const prompt = input.brief || options.template ? [issue?.description.trim() || issue?.title, text(input.brief)].filter(Boolean).join("\n\n") : undefined;
        return deps.start(by, projectId, { issue: issue?.id, choose, ...(deps.options?.fields(options, prompt) ?? { prompt }) });
      }
      case "start_task":
        return deps.start(by, projectId, {
          title: text(input.title), choose, ...(deps.options?.fields(optionsOf({ input }), text(input.brief)) ?? { prompt: text(input.brief) }),
        });
      case "ask_code":
        return deps.ask?.(by, projectId, {
          question: text(input.question), task_id: text(input.task_id), route: text(input.route),
          choose: {
            ...choose, difficulty: input.hard ? "hard" : "small",
            reason: input.hard ? "a hard question about the code, which only reads" : "a question about the code, which only reads",
          },
        }) ?? Promise.resolve(deps.fail(404, "not_found", "not found"));
      case "reply_task":
        return deps.change(by, text(input.task_id), "reply", `Message from the agent "${by.agent}", not typed by a person:\n\n${text(input.message)}`);
      case "answer_task":
        return deps.answer?.(text(input.task_id), { question: text(input.question_id), options: numbers(input.options), text: text(input.text) })
          ?? Promise.resolve(conflict("this task asks nothing now"));
      case "finish_task":
        return deps.finish?.(by, text(input.task_id)) ?? conflict("this task stays in review");
      case "close_task":
        return deps.close?.(by, text(input.task_id), text(input.reason), asked !== undefined) ?? conflict("this task stays in review");
      case "push_task":
        return deps.push?.(by, text(input.task_id), Boolean(input.draft)) ?? conflict("this task has no branch to push");
      case "pause_project":
        return deps.brake("/api/pause", { project_id: projectId, reason: text(input.reason) });
      case "resume_project":
        return deps.brake("/api/resume", { project_id: projectId });
      case "stop_all_tasks": {
        const { queued } = deps.stoppable(projectId);
        const answer = await deps.brake("/api/stop-all", { project_id: projectId, reason: text(input.reason) });
        if (answer.status < 300) input.result = { stopped: (answer.body as { stopped: { id: string }[] }).stopped.map(({ id }) => id), queued };
        return answer;
      }
      case "watch_task":
        return deps.watch(text(input.task_id), input.watch === true);
      case "reorder_queue":
        return deps.reorder(projectId, input.task_ids as string[]);
      case "edit_task":
      case "start_queued_task":
      case "link_task":
      case "unlink_task":
      case "follow_up_task":
      case "hand_back_subtasks":
        return manage(name, input, projectId);
      default:
        return deps.change(by, text(input.task_id), name === "stop_task" ? "stop" : "retry");
    }
  }

  /** Puts the options the person chose on the card of a start; the refusal when it cannot have them, and then the card stays as it was. */
  function choose(action: AgentAction, options: unknown): MockResponse | null {
    if (action.name !== "start_issue" && action.name !== "start_task") return deps.fail(400, "invalid_input", "this action has no options to change");
    const refused = deps.options?.refuse(options);
    if (refused) return refused;
    const { options: _agents, ...input } = action.input;
    const chosen = cleanOptions((options ?? {}) as Record<string, unknown>);
    action.input = { ...input, ...(Object.keys(chosen).length ? { options: chosen } : {}) };
    return null;
  }

  /** What the options of a waiting start are called now. */
  function nameOptions(action: AgentAction) {
    delete action.option_names;
    const options = optionsOf(action);
    if (action.state === "waiting" && Object.keys(options).length) action.option_names = deps.options?.names(options);
  }

  /** Carries out an action; the refusal when it cannot start. keep is the share of a subscription to leave to the person; changed announces how it ended. */
  function carryOut(by: AgentBy, action: AgentAction, projectId: string, keep: number, changed: () => void): MockResponse | null {
    const refused = refuse(action, projectId);
    if (refused) return refused;
    Object.assign(action, { state: "running", updated_at: deps.nowIso() });
    delete action.error;
    void act(by, action, projectId, keep).then((answer) => {
      if ((answer.body as { error?: { code?: string } }).error?.code === "kept_free") {
        // Only the person decides about what they keep free, whatever let it start.
        Object.assign(action, { state: "waiting", approval: "kept_free", limit: "kept_free", error: message(answer) });
      } else if (answer.status >= 300) {
        // An accepted card waits again with the reason; the agent's own change failed.
        // A push of its own becomes a card too: the person can try it again.
        if (action.name === "push_task") action.approval ??= "push_failed";
        Object.assign(action, { state: action.approval ? "waiting" : "failed", error: message(answer) });
      } else {
        action.state = "done";
        if (action.name === "push_task") {
          const { task, request } = answer.body as { task: Task; request: ActionRequest };
          Object.assign(action, { request });
          answer = { status: 200, body: task };
        }
        if (action.name === "stop_all_tasks") {
          delete action.queued;
          action.tasks = (action.input.result as { stopped: string[] }).stopped.map(ref).filter((task) => task !== undefined);
        } else if (action.name !== "reorder_queue" && !CONTROLS.includes(action.name)) action.tasks = [toRef(answer.body as Task)];
        if (action.issue) action.issue = { ...action.issue, status: deps.issue(action.issue.id, projectId)?.status ?? action.issue.status };
      }
      action.updated_at = deps.nowIso();
      changed();
    });
    return null;
  }

  /** What the limits count of these actions. except is a task that is started again. */
  function count(actions: readonly AgentAction[], except?: unknown): AgentDay {
    const starts = actions.filter(({ name, state }) => STARTS.includes(name) && (state === "done" || state === "running"));
    const ids = [...new Set(starts.filter(({ state }) => state === "done").flatMap(({ tasks }) => (tasks ?? []).map(({ id }) => id)))];
    const today = deps.nowIso().slice(0, 10);
    return {
      open: starts.filter(({ state }) => state === "running").length
        + ids.filter((id) => id !== except && !ENDED.includes(deps.task(id)?.status ?? "done")).length,
      started: starts.filter(({ updated_at }) => updated_at.startsWith(today)).length,
      cents: ids.reduce((sum, id) => sum + (deps.cost?.(id) ?? 0), 0),
    };
  }

  /** Why the agent cannot do this now, as it tells the person. */
  const refusal = (action: MockTaskAction, projectId: string) => {
    const refused = refuse(action, projectId);
    return refused ? message(refused) : undefined;
  };

  /** The task only answers a question about the code. */
  const asks = (id: string) => Boolean(deps.task(id)?.question);
  /** Delta Agent closed this question itself. */
  const answered = (id: string) => Boolean(deps.task(id)?.question?.answered);

  /** Whether an agent may finish a task by itself: on Autopilot, one it started, before it read what others wrote. */
  const mayFinish = (id: unknown, level: string, rests: string | undefined, actions: readonly AgentAction[]) =>
    level === "autopilot" && !rests && began(id, actions);

  /** Whether an agent may mark a task done without asking: the person allows it, it started the task, and no web page or file steers it. The result of a task does not matter. */
  const mayClose = (id: unknown, allowed: boolean, rests: string | undefined, actions: readonly AgentAction[]) =>
    allowed && rests !== "untrusted" && began(id, actions);

  /** Whether an agent may push the branch of a task without asking: the person allows it and it started the task. The result of a task does not matter; a web page, a file and the level Ask first still do. */
  const mayPush = (id: unknown, allowed: boolean, actions: readonly AgentAction[]) => allowed && began(id, actions);

  const began = (id: unknown, actions: readonly AgentAction[]) =>
    actions.some(({ name, state, tasks }) => /^(start_|ask_code$)/.test(name) && state === "done" && tasks?.[0]?.id === id);

  /** The task as the state of a thread needs it (mockThreadState.ts). */
  function stateOf(id: string): MockTaskState | undefined {
    const task = deps.task(id);
    return task && {
      ...toRef(task), updated_at: task.updated_at, waits: deps.waits?.(id) ?? "input", limit: deps.limit?.(id),
      closing: Boolean(task.question && (task.question.pending || !task.question.held)),
    };
  }

  return { describe, refuse, refusal, approval, choose, nameOptions, carryOut, count, ref, stateOf, asks, answered, mayFinish, mayClose, mayPush, issueOf: (id: string) => deps.task(id)?.issue_id, checking: (id: string) => Boolean(deps.checking?.(id)) };
}
