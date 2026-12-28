import type { AgentAction, AgentMessage, AgentTaskRef } from "./api";
import type { MockResponse } from "./mock";

/* The decisions about a task that an agent proposes and only the person makes
   (internal/orchestrator/thread_task_decision_actions.go), and what it
   recommends for a permission request (request_advice.go). What a card shows is
   read again when it is accepted: a task that moved on stays as it is. */

const NAMES = ["change_task_permission", "switch_subscription", "lift_spend_pause", "confirm_criterion"] as const;

export interface MockTaskDecision {
  name: (typeof NAMES)[number];
  /** The task, the agent's reason or evidence, and what it asks for. */
  input: { task_id: string; reason?: string; evidence?: string; to?: unknown; criterion?: number };
}

export interface TaskDecisionDeps {
  /** The person may change tasks. */
  may(): boolean;
  task(id: string): AgentTaskRef | undefined;
  project(id: string): { id: string; name: string };
  /** What the server finds for the card, or why it cannot be done now. */
  facts(action: MockTaskDecision): Record<string, unknown> | string;
  carryOut(action: MockTaskDecision, input: Record<string, unknown>): MockResponse;
}

export const isTaskDecision = (action: { name: string }): action is MockTaskDecision => (NAMES as readonly string[]).includes(action.name);

/** The card of a decision as it waits, undefined when it cannot be proposed. */
export function taskDecisionCard(deps: TaskDecisionDeps, action: MockTaskDecision, id: string, turn: number, at: string, approval = "sensitive"): AgentAction | undefined {
  const task = deps.task(action.input.task_id);
  const input = task && deps.facts(action);
  if (!task || !input || typeof input === "string") return undefined;
  return {
    id, turn, name: action.name, title: task.title, approval, sensitive: true, state: "waiting", created_at: at, updated_at: at,
    input, tasks: [task], project: { ...deps.project(task.id), access: "ok" },
  };
}

/** What keeps the person from accepting it, null when it was carried out. */
export function acceptTaskDecision(deps: TaskDecisionDeps, fail: (status: number, code: string, message: string) => MockResponse, card: AgentAction): MockResponse | null {
  if (!deps.may()) return fail(403, "role_forbidden", "not allowed for this account: a viewer only reads");
  const action = { name: card.name, input: card.input } as unknown as MockTaskDecision;
  const now = deps.facts(action);
  const again = "Nothing was changed. Reject this card and ask the agent again";
  if (typeof now === "string") return fail(409, "conflict", `${now}. ${again}`);
  if (JSON.stringify(now) !== JSON.stringify(card.input)) return fail(409, "conflict", `the task changed after the agent proposed this. ${again}`);
  const made = deps.carryOut(action, now);
  return made.status < 400 ? null : made;
}

/** The recommendations of a thread, each as its request stands now. */
export function describeAdvice(messages: AgentMessage[], open: (task: string) => string | undefined): AgentMessage[] {
  return messages.map((message) => (message.advice ? {
    ...message,
    advice: message.advice.map((advice) => (advice.state === "open" && open(advice.task_id) !== advice.request_id ? { ...advice, state: "closed" as const } : advice)),
  } : message));
}
