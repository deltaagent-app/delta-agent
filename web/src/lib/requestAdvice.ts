import type { AgentDialog, AgentMessage, RequestAdvice, ServerEvent } from "./api";
import { touchesRequest } from "./taskCards";

/*
 * What a thread's agent recommends for a permission request of a task it
 * started (internal/orchestrator/request_advice.go). It belongs to the one time
 * that the request is open, which `request_id` names: the same command asked
 * again has another, so an old recommendation never stands beside it.
 */

const all = (messages: readonly AgentMessage[]): RequestAdvice[] => messages.flatMap(({ advice }) => advice ?? []);

/** The recommendation for exactly the request that `task` shows now. */
export function adviceFor(messages: readonly AgentMessage[], task: string, dialog: Pick<AgentDialog, "request_id"> | undefined): RequestAdvice | undefined {
  const request = dialog?.request_id;
  if (!request) return undefined;
  return all(messages).filter((advice) => advice.task_id === task && advice.request_id === request && advice.state === "open").at(-1);
}

/** The tasks with a recommendation that was open when the thread was read. */
export const advisedTasks = (messages: readonly AgentMessage[]): ReadonlySet<string> =>
  new Set(all(messages).filter(({ state }) => state === "open").map(({ task_id }) => task_id));

/** Whether an event can settle a request that a recommendation is about. */
export const settlesAdvice = (event: ServerEvent, tasks: ReadonlySet<string>): boolean =>
  event.task_id !== undefined && tasks.has(event.task_id) && touchesRequest(event, event.task_id);
