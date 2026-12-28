import type { AgentAction } from "./api";
import { isDeleteAction } from "./deleteActions";
import type { MockResponse } from "./mock";
import { branchProtected } from "./mockAgentFinish";
import { acceptTaskDecision, isTaskDecision, taskDecisionCard, type MockTaskDecision, type TaskDecisionDeps } from "./mockTaskDecisions";
import { isCredentialMock, type createCredentialActionsMock, type MockCredentialAction } from "./mockCredentialActions";
import type { createDeleteActionsMock, MockDeleteAction } from "./mockDeleteActions";

/* What agents propose and never do by themselves, as the server handles it
   (internal/orchestrator/thread_sensitive_actions.go): a card at every level,
   for an admin only, with the typed text compared, and nothing changed when the
   value moved since. */

export interface MockProtectedAction {
  name: "change_protected_branches";
  input: { project_id: string; add?: string[]; remove?: string[]; reason: string };
}

export type MockSensitiveAction = MockProtectedAction | MockTaskDecision | MockCredentialAction | MockDeleteAction;

interface Deps {
  fail(status: number, code: string, message: string): MockResponse;
  nowIso(): string;
  /** The person may change projects. */
  admin(): boolean;
  name(project: string): string;
  read(project: string): string[];
  write(project: string, branches: string[]): void;
  deletes?: ReturnType<typeof createDeleteActionsMock>;
  /** Keeps a step in the settings history. */
  log(type: string, payload: Record<string, unknown>): void;
  /** The decisions about a task (mockTaskDecisions.ts). */
  tasks?: TaskDecisionDeps;
  /** Secrets and connections (mockCredentialActions.ts). */
  credentials?: ReturnType<typeof createCredentialActionsMock>;
}

export const isSensitiveAction = (action: { name: string }): action is MockSensitiveAction => action.name === "change_protected_branches" || isTaskDecision(action) || isCredentialMock(action) || isDeleteAction(action);

/** What the settings history keeps of a change. */
function changeOf(action: AgentAction): Record<string, unknown> {
  const { name, input } = action;
  if (isCredentialMock(action)) return { name: action.title };
  if (isDeleteAction(action)) return { delete: input.items ?? [{ title: action.title }] };
  const label = (value: unknown) => (value as { label?: string } | undefined)?.label;
  if (name === "switch_subscription") return { task_id: input.task_id, from: label(input.from), to: label(input.to) };
  if (name === "lift_spend_pause") return { task_id: input.task_id, spent_usd: input.spent_usd, limit_usd: input.limit_usd };
  if (name === "confirm_criterion") return { task_id: input.task_id, criterion: input.criterion };
  return { ...(input.task_id ? { task_id: input.task_id } : {}), from: input.from, to: input.to };
}

export function createSensitiveActionsMock(deps: Deps) {
  const same = (a: string[], b: string[]) => a.length === b.length && a.every((name, i) => name === b[i]);
  const log = (step: string, action: AgentAction) => deps.log(`agent_action.${step}`, {
    action: action.name, project_id: action.project?.id ?? action.input.project_id, project_name: action.project?.name ?? (isDeleteAction(action) ? action.title : undefined), change: changeOf(action),
  });
  return {
    /** The card of a proposal; null when it is refused or leaves nothing to decide. */
    propose(asked: MockSensitiveAction, id: string, turn: number, approval?: string): AgentAction | null {
      if (isTaskDecision(asked)) {
        const card = deps.tasks && taskDecisionCard(deps.tasks, asked, id, turn, deps.nowIso(), approval);
        if (card) log("proposed", card);
        return card ?? null;
      }
      if (isCredentialMock(asked)) {
        if (!deps.credentials) throw new Error("no mock for secrets and connections");
        const card = deps.credentials.propose(asked, id, turn, approval);
        log("proposed", card);
        return card;
      }
      if (asked.name !== "change_protected_branches") {
        const card = deps.deletes?.propose(asked);
        if (!card || typeof card === "string") return null;
        const now = deps.nowIso();
        const project = asked.input.project_id;
        const action: AgentAction = {
          id, turn, name: asked.name, approval: approval ?? "sensitive", sensitive: true, state: "waiting", created_at: now, updated_at: now,
          ...card, project: { id: project, name: deps.name(project), access: "ok" },
        };
        log("proposed", action);
        return action;
      }
      const { name, input: { project_id, add = [], remove = [], reason } } = asked;
      const from = [...deps.read(project_id)];
      const removed = from.filter((branch) => remove.includes(branch));
      const added = add.filter((branch) => !from.includes(branch));
      const to = [...from.filter((branch) => !removed.includes(branch)), ...added];
      const title = deps.name(project_id);
      const now = deps.nowIso();
      const action: AgentAction = {
        id, turn, name, title, approval: approval ?? "sensitive", sensitive: true, state: "waiting", created_at: now, updated_at: now,
        input: { project_id, from, to, added, removed, covered: removed.filter((branch) => branchProtected(to, branch)), reason },
        project: { id: project_id, name: title, access: "ok" },
      };
      log("proposed", action);
      return action;
    },
    /** What keeps the person from accepting it, null when it was carried out. */
    accept(action: AgentAction, typed: unknown, values?: unknown, leaveOut?: unknown): MockResponse | null {
      if (isDeleteAction(action)) {
        if (values != null) return deps.fail(400, "invalid_input", "invalid input: a value was sent that this card does not ask for");
        const refused = deps.deletes ? deps.deletes.accept(action, typed, leaveOut) : deps.fail(404, "not_found", "nothing to delete");
        if (!refused) log("accepted", action);
        return refused;
      }
      if (Array.isArray(leaveOut) && leaveOut.length) return deps.fail(400, "invalid_input", "this action has no list to leave something out of");
      if (isTaskDecision(action)) {
        const refused = deps.tasks ? acceptTaskDecision(deps.tasks, deps.fail, action) : deps.fail(404, "not_found", "no such task");
        if (!refused) log("accepted", action);
        return refused;
      }
      if (!deps.admin()) {
        return deps.fail(403, "role_forbidden", `not allowed for this account: only an admin can ${isCredentialMock(action) ? "add or change secrets and connections" : "change the protected branches of a project"}`);
      }
      if (isCredentialMock(action)) {
        const refused = deps.credentials?.accept(action, values) ?? null;
        if (!refused) log("accepted", action);
        return refused;
      }
      if (values != null) return deps.fail(400, "invalid_input", "invalid input: a value was sent that this card does not ask for");
      if (action.confirm && String(typed ?? "").trim() !== action.confirm) {
        return deps.fail(400, "confirmation_required", "to accept this, type the text on the card exactly as it is shown");
      }
      const project = String(action.input.project_id);
      const now = deps.read(project);
      if (!same(now, action.input.from as string[])) {
        return deps.fail(409, "conflict", `the protected branches of ${action.title} were changed after the agent proposed this; they are now ${now.join(", ") || "none"}. Nothing was changed. Reject this card and ask the agent again`);
      }
      deps.write(project, action.input.to as string[]);
      log("accepted", action);
      return null;
    },
    rejected: (action: AgentAction) => log("rejected", action),
  };
}
