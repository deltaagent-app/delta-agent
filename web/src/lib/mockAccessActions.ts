import type { AgentAction, AgentAutonomy, AgentLimits, DialogRule, PermissionMode } from "./api";
import type { MockResponse } from "./mock";
import { LIMIT_DEFAULTS, readLimits } from "./mockAgentLimits";

/* What an agent proposes about what agents do without asking, as the server
   handles it (internal/orchestrator/thread_agent_rules_action.go,
   thread_project_permissions_action.go and thread_dialog_rule_action.go): a
   card at every level, how far an agent goes for its owner only and the other
   two for an admin, and nothing changed when the value moved since. */

export interface MockAgentRules {
  autonomy: AgentAutonomy;
  limits: AgentLimits;
  close_tasks: boolean;
  close_issues: boolean;
  push_branches: boolean;
  pull_branches: boolean;
  paused: boolean;
}

export interface MockProjectPermissions {
  permission_mode: PermissionMode;
  unattended_permission_mode: PermissionMode;
  close_merged_tasks: boolean;
}

export type MockAskedRule = Pick<DialogRule, "kind" | "match" | "pattern" | "enabled">;

export type MockAccessAction =
  | { name: "change_agent_rules"; input: Partial<MockAgentRules> & { agent: string; reason: string } }
  | { name: "change_project_permissions"; input: Partial<MockProjectPermissions> & { project_id: string; reason: string } }
  | { name: "change_dialog_rule"; input: { project_id: string; rule_id?: string; to: MockAskedRule | null; reason: string } };

export interface AccessDeps {
  fail(status: number, code: string, message: string): MockResponse;
  nowIso(): string;
  /** The person may change projects. */
  admin(): boolean;
  name(project: string): string;
  permissions(project: string): MockProjectPermissions | undefined;
  setPermissions(project: string, to: MockProjectPermissions): void;
  rule(project: string, id: string): MockAskedRule | undefined;
  /** Writes a rule: a new one without an id, removed when `to` is null. */
  setRule(project: string, id: string | undefined, to: MockAskedRule | null): void;
  /** Keeps a step in the settings history. */
  log(type: string, payload: Record<string, unknown>): void;
}

/** An agent of the person as the threads mock holds it; undefined when it is not theirs. */
interface AgentsDeps {
  read(agent: string): { name: string; shared: boolean; rules: MockAgentRules } | undefined;
  write(agent: string, to: MockAgentRules): void;
}

const NAMES = ["change_agent_rules", "change_project_permissions", "change_dialog_rule"];
export const isAccessAction = (action: { name: string }): action is MockAccessAction => NAMES.includes(action.name);

/** What an agent does without asking (thread_agent_alone.go; the server is tested against its own tools, this only shows a demo). */
export function aloneOf({ autonomy, limits, close_tasks, close_issues, push_branches, pull_branches, paused }: MockAgentRules): string[] {
  if (paused) return [];
  const holds = { ...LIMIT_DEFAULTS[autonomy], ...limits };
  const acts = autonomy !== "ask", autopilot = autonomy === "autopilot";
  const starts = holds.tasks_before_asking > 0 && holds.tasks_per_day > 0 && holds.spend_per_day_cents > 0;
  const does: [string, boolean][] = [
    ["issues", acts], ["tasks", acts && starts], ["tracker", autopilot], ["second_task", autopilot && starts], ["new_project", autopilot],
    ["stop_all", autopilot], ["close_task", close_tasks], ["close_issue", close_issues], ["push", push_branches && acts], ["pull", pull_branches],
    ["finish", autopilot], ["go_on", holds.turns_unlimited || holds.turns_per_day > 0],
  ];
  return does.filter(([, alone]) => alone).map(([key]) => key);
}

const stateOf = (rules: MockAgentRules) => ({ ...rules, holds: { ...LIMIT_DEFAULTS[rules.autonomy], ...rules.limits }, alone: aloneOf(rules) });
const ORDER: PermissionMode[] = ["read_only", "ask", "edit", "sandbox", "cli", "full"];
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

export function createAccessActionsMock(deps: AccessDeps, agents: AgentsDeps) {
  const facts = ({ name, input }: MockAccessAction): { title: string; input: Record<string, unknown> } | undefined => {
    if (name === "change_agent_rules") {
      const { agent: id, reason, ...asked } = input;
      const agent = agents.read(id);
      if (!agent) return undefined;
      const limits = readLimits({ ...agent.rules.limits, ...asked.limits }) ?? {};
      const to = { ...agent.rules, ...asked, limits };
      const member = (level: AgentAutonomy) => (level === "ask" ? "ask" : "manage");
      const others = agent.shared && member(to.autonomy) !== member(agent.rules.autonomy) ? { others: member(to.autonomy) } : {};
      return { title: agent.name, input: { agent: id, name: agent.name, shared: agent.shared, ...others, from: stateOf(agent.rules), to: stateOf(to), reason } };
    }
    const title = deps.name(input.project_id);
    if (name === "change_dialog_rule") {
      const { project_id, rule_id, to, reason } = input;
      return { title, input: { project_id, ...(rule_id ? { rule_id } : {}), from: (rule_id && deps.rule(project_id, rule_id)) || null, to, reason } };
    }
    const { project_id, reason, ...asked } = input;
    const from = deps.permissions(project_id);
    if (!from) return undefined;
    const to = { ...from, ...asked };
    const wider = (key: keyof MockProjectPermissions) => (key === "close_merged_tasks" ? to[key] : ORDER.indexOf(to[key]) > ORDER.indexOf(from[key]));
    const changed = (Object.keys(from) as (keyof MockProjectPermissions)[]).filter((key) => from[key] !== to[key]);
    return { title, input: { project_id, from, to, more: changed.filter(wider), less: changed.filter((key) => !wider(key)), reason } };
  };
  const logged = ({ autonomy, holds, close_tasks, close_issues, push_branches, pull_branches, paused }: ReturnType<typeof stateOf>) =>
    ({ autonomy, limits: holds, close_tasks, close_issues, push_branches, pull_branches, paused });
  const log = (step: string, { name, title, input, project }: AgentAction) => deps.log(`agent_action.${step}`, {
    action: name, ...(project ? { project_id: project.id, project_name: title } : {}),
    change: name === "change_agent_rules"
      ? { target: title, from: logged(input.from as ReturnType<typeof stateOf>), to: logged(input.to as ReturnType<typeof stateOf>) }
      : { from: input.from, to: input.to },
  });
  const moved = (what: string) => deps.fail(409, "conflict", `${what} was changed after the agent proposed this. Nothing was changed. Reject this card and ask the agent again`);
  return {
    /** The card of a proposal; undefined when what it is about is not there. */
    propose(asked: MockAccessAction, self: string, id: string, turn: number, approval?: string): AgentAction | undefined {
      const found = facts(asked);
      if (!found) return undefined;
      const now = deps.nowIso();
      const agent = asked.name === "change_agent_rules";
      const action: AgentAction = {
        id, turn, name: asked.name, title: found.title, approval: approval ?? "work_text", sensitive: true, state: "waiting", created_at: now, updated_at: now,
        input: agent ? { ...found.input, self: found.input.agent === self } : found.input,
        ...(agent ? {} : { project: { id: asked.input.project_id, name: found.title, access: "ok" as const } }),
      };
      log("proposed", action);
      return action;
    },
    /** What keeps the person from accepting it, null when it was carried out. */
    accept(action: AgentAction): MockResponse | null {
      const { name, input, title } = action;
      if (name === "change_agent_rules") {
        const id = String(input.agent);
        const agent = agents.read(id);
        if (!agent) return deps.fail(403, "role_forbidden", "not allowed for this account: only the owner of an agent can change it");
        if (!same(stateOf(agent.rules), input.from)) return moved(`what ${title} may do`);
        const { holds: _, alone: _alone, ...to } = input.to as ReturnType<typeof stateOf>;
        agents.write(id, to);
      } else {
        const project = String(input.project_id);
        if (!deps.admin()) return deps.fail(403, "role_forbidden", "not allowed for this account: only an admin can change what tasks of a project may do without asking");
        if (name === "change_dialog_rule") {
          const id = typeof input.rule_id === "string" ? input.rule_id : undefined;
          if (id && !same(deps.rule(project, id), input.from)) return moved(`this rule of ${title}`);
          deps.setRule(project, id, input.to as MockAskedRule | null);
        } else {
          if (!same(deps.permissions(project), input.from)) return moved(`what agents may do without asking in ${title}`);
          deps.setPermissions(project, input.to as MockProjectPermissions);
        }
      }
      log("accepted", action);
      return null;
    },
    rejected: (action: AgentAction) => log("rejected", action),
  };
}
