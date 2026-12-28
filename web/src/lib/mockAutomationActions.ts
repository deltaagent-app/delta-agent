import type { AgentAction, AgentTaskRef, IssueRef, Schedule, Trigger } from "./api";
import type { MockResponse } from "./mock";

/*
 * What a demo agent does with schedules and triggers, following the server
 * (internal/orchestrator/thread_automation_actions.go): creating, changing and
 * resuming always are a card, pausing and running follow the agent's level,
 * and a card whose facts are others by now asks again. No secret of a trigger
 * is ever in an action.
 */

const NAMES = ["save_schedule", "save_trigger", "run_automation", "pause_automation", "resume_automation"] as const;

type Kind = "schedule" | "trigger";
type Automation = Schedule | Trigger;

/** An action on a schedule or trigger that a demo reply asks for. */
export interface MockAutomationAction {
  name: (typeof NAMES)[number];
  input: Record<string, unknown> & { id?: string };
}

export const isAutomationAction = (action: { name: string }): action is MockAutomationAction => (NAMES as readonly string[]).includes(action.name);

/** What these actions need from the rest of the mock. */
export interface AgentAutomations {
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  find(id: string, projectId: string): { type: Kind; record: Automation } | undefined;
  /** What it would be with these fields, or why that cannot be. Stores nothing. */
  draft(type: Kind, id: string | undefined, fields: Record<string, unknown>, projectId: string): { record: Automation } | { error: string };
  /** The next runs of a schedule from now. */
  runs(schedule: Schedule): string[];
  template(id: string): string | undefined;
  /** The project's own folder. */
  folder(projectId: string): string | undefined;
  save(type: Kind, id: string | undefined, fields: Record<string, unknown>, projectId: string): MockResponse;
  turn(id: string, on: boolean): void;
  /** Runs it once: the task or issue it made, or the refusal. */
  run(id: string, projectId: string): { task?: AgentTaskRef; issue?: IssueRef; refused?: MockResponse };
}

interface Shown {
  type: Kind;
  name?: string;
  prompt?: string;
  paused?: boolean;
  now?: Record<string, unknown>;
  next: Record<string, unknown>;
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const isSchedule = (record: Automation): record is Schedule => "kind" in record;
/** As the server's omitempty: what is off or empty is left out. */
const filled = (facts: Record<string, unknown>) =>
  Object.fromEntries(Object.entries(facts).filter(([, value]) => value && !(Array.isArray(value) && !value.length)));

export function createAutomationActionsMock(deps: AgentAutomations) {
  function factsOf(record: Automation, projectId: string): Record<string, unknown> {
    const at = isSchedule(record)
      ? { repeats: record.kind, interval_minutes: record.interval_minutes, times: record.times, weekdays: record.weekdays, timezone: record.timezone, missed_run: record.missed_run }
      : { action: record.action, skip_while_active: record.skip_while_active, min_interval_seconds: record.min_interval_seconds };
    if ("action" in at && at.action === "issue") return filled(at);
    return filled({
      ...at,
      template: record.template_id && (deps.template(record.template_id) ?? record.template_id),
      agent_kind: record.agent_kind, agent_model: record.agent_model, agent_effort: record.agent_effort,
      permission_mode: record.permission_mode, worktree: record.worktree, keeps: record.kept_settings?.name,
      folder: record.repo_path === deps.folder(projectId) ? "" : record.repo_path,
    });
  }

  const fieldsOf = ({ id: _id, shown: _shown, project_id: _project, ...fields }: Record<string, unknown>): Record<string, unknown> => ({
    ...fields, ...(fields.times || fields.weekdays ? { kind: "calendar" } : fields.interval_minutes ? { kind: "interval" } : {}),
  });

  /** What the action would do, "nothing" with the words for it, or why not. */
  function facts({ name, input }: { name: string; input: Record<string, unknown> }, projectId: string): { title: string; shown?: Shown; record?: Automation; nothing?: string; refused?: string } {
    const id = typeof input.id === "string" ? input.id : "";
    const found = id ? deps.find(id, projectId) : undefined;
    if (id && !found) return { title: "", refused: `there is no schedule or trigger ${id} in this project` };
    if (name === "save_schedule" || name === "save_trigger") {
      const type = name === "save_schedule" ? "schedule" : "trigger";
      if (found && found.type !== type) return { title: found.record.name, refused: `${id} is a ${found.type}` };
      const draft = deps.draft(type, id || undefined, fieldsOf(input), projectId);
      if ("error" in draft) return { title: found?.record.name ?? "", refused: draft.error };
      const was = found?.record;
      return {
        title: draft.record.name, record: draft.record,
        shown: { type, ...(was ? { name: was.name, prompt: was.prompt, ...(was.enabled ? {} : { paused: true }), now: factsOf(was, projectId) } : {}), next: factsOf(draft.record, projectId) },
      };
    }
    if (!found) return { title: "", refused: "id is required" };
    const { type, record } = found;
    const paused = !record.enabled && name !== "run_automation";
    const about = { title: record.name, record, shown: { type, name: record.name, prompt: record.prompt, ...(paused ? { paused } : {}), next: factsOf(record, projectId) } };
    if (name === "pause_automation" && !record.enabled) return { ...about, nothing: `“${record.name}” is paused already.` };
    if (name === "resume_automation" && record.enabled) return { ...about, nothing: `“${record.name}” is on already.` };
    return about;
  }

  /** The next runs a waiting card shows: of a schedule that will be on. */
  function nextRuns({ name, state, input }: Pick<AgentAction, "name" | "state" | "input">, projectId: string): string[] | undefined {
    if (state !== "waiting" || (name !== "save_schedule" && name !== "resume_automation")) return undefined;
    const { record, shown } = facts({ name, input }, projectId);
    return record && isSchedule(record) && !(name === "save_schedule" && shown?.paused) ? deps.runs(record) : undefined;
  }

  /** The action's title and what its card shows. */
  function describe({ name, input }: MockAutomationAction, projectId: string): Pick<AgentAction, "title" | "input" | "next_runs"> {
    const { title, shown } = facts({ name, input }, projectId);
    const runs = nextRuns({ name, state: "waiting", input }, projectId);
    return { title, input: { ...input, ...(shown ? { shown } : {}) }, ...(runs ? { next_runs: runs } : {}) };
  }

  /** Why the action waits for the person. Only pausing and running can go without them. */
  const approval = ({ name }: MockAutomationAction, level: string, rests: string | undefined, limit: string | undefined) => {
    if (name === "pause_automation") return rests ?? (level === "ask" ? "ask_first" : undefined);
    if (name === "run_automation") return rests ?? limit ?? (level === "ask" ? "ask_first" : undefined);
    return rests === "untrusted" ? rests : "automation";
  };

  /** Carries out an action that is allowed or accepted; the refusal when it cannot. */
  function carryOut(action: AgentAction, projectId: string): MockResponse | null {
    const { name, input } = action;
    delete action.error;
    const settled = (became: Partial<AgentAction>) => {
      Object.assign(action, became, { updated_at: deps.nowIso() });
      if (action.state !== "waiting") delete action.next_runs;
      return null;
    };
    const now = facts({ name, input }, projectId);
    if (now.refused) return deps.fail(409, "conflict", now.refused);
    if (now.nothing) return settled({ state: "done" }); // somebody was first
    if (name !== "pause_automation" && !same(now.shown, input.shown)) {
      return settled({ title: now.title, input: { ...input, shown: now.shown }, error: "it is not what this card showed any more; look at it again" });
    }
    const id = typeof input.id === "string" ? input.id : "";
    if (name === "pause_automation" || name === "resume_automation") {
      deps.turn(id, name === "resume_automation");
      return settled({ state: "done" });
    }
    if (name === "run_automation") {
      const { task, issue, refused } = deps.run(id, projectId);
      return refused ?? settled({ state: "done", ...(task ? { tasks: [task] } : {}), ...(issue ? { issue } : {}) });
    }
    const saved = deps.save(name === "save_schedule" ? "schedule" : "trigger", id || undefined, fieldsOf(input), projectId);
    return saved.status >= 400 ? saved : settled({ state: "done" });
  }

  return { facts, describe, approval, nextRuns, carryOut };
}
