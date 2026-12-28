import type { AgentAction, AgentTaskRef, Check, Rubric, Task } from "./api";
import type { MockResponse } from "./mock";

/*
 * What a demo agent does with checks and rubrics, following the server
 * (internal/orchestrator/thread_check_actions.go): it runs only checks that the
 * project defines, a new or changed one is a card on every level and needs an
 * admin, and a rubric follows the ordinary rules.
 */

const NAMES = ["run_checks", "propose_check", "save_rubric"] as const;

/** An action on checks that a demo reply asks for. */
export interface MockCheckAction {
  name: (typeof NAMES)[number];
  input: Record<string, unknown>;
}

export const isCheckAction = (action: { name: string }): action is MockCheckAction => (NAMES as readonly string[]).includes(action.name);

type CheckFacts = Pick<Check, "name" | "command" | "timeout_seconds" | "enabled" | "run_on_review">;
interface RubricFacts {
  name: string;
  description?: string;
  criteria: { text: string; check_id?: string; check?: string }[];
  archived?: boolean;
}

/** What these actions need from the rest of the mock. */
export interface AgentChecks {
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  /** Whether the person may change checks on the Work screen. */
  admin(): boolean;
  task(id: string): Task | undefined;
  /** Whether a check of the task still runs. */
  checking(id: string): boolean;
  checks(): readonly Check[];
  rubrics(): readonly Rubric[];
  /** Runs these checks of a task; ended is called once none of them runs. */
  run(task: string, check: string | undefined, ended: () => void): void;
  /** Adds the check, or changes the one with this id: the refusal when it cannot be. */
  saveCheck(projectId: string, id: string, facts: CheckFacts): MockResponse | null;
  saveRubric(projectId: string, id: string, facts: Omit<RubricFacts, "criteria"> & { criteria: string[]; check_ids: string[] }): MockResponse | null;
}

const text = (value: unknown) => (typeof value === "string" ? value.trim() : "");
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const NOT_SETTLED: readonly string[] = ["queued", "starting", "running", "needs_input", "done"];

export function createCheckActionsMock(deps: AgentChecks) {
  const conflict = (why: string) => deps.fail(409, "conflict", why);
  const invalid = (why: string) => deps.fail(400, "invalid_input", why);
  const toRef = ({ id, title, status }: Task): AgentTaskRef => ({ id, title, status });

  function checkShown(input: Record<string, unknown>): { before?: CheckFacts; after: CheckFacts } {
    const is = deps.checks().find(({ id }) => id === input.check_id);
    const facts = ({ name, command, timeout_seconds, enabled, run_on_review }: CheckFacts): CheckFacts => ({ name, command, timeout_seconds, enabled, run_on_review });
    const before = is && facts(is);
    const base = before ?? { name: "", command: "", timeout_seconds: 600, enabled: true, run_on_review: true };
    return {
      ...(before ? { before } : {}),
      after: {
        name: input.name === undefined ? base.name : text(input.name),
        command: input.command === undefined ? base.command : text(input.command),
        timeout_seconds: typeof input.timeout_seconds === "number" ? input.timeout_seconds : base.timeout_seconds,
        enabled: typeof input.enabled === "boolean" ? input.enabled : base.enabled,
        run_on_review: typeof input.run_on_review === "boolean" ? input.run_on_review : base.run_on_review,
      },
    };
  }

  function rubricShown(input: Record<string, unknown>): { before?: RubricFacts; after: RubricFacts } {
    const is = deps.rubrics().find(({ id }) => id === input.rubric_id);
    const criterion = (content: string, id = "") => {
      const check = deps.checks().find((candidate) => candidate.id === id);
      return { text: content, ...(id ? { check_id: id } : {}), ...(check ? { check: check.name } : {}) };
    };
    const before: RubricFacts | undefined = is && {
      name: is.name, description: is.description, criteria: is.criteria.map((content, index) => criterion(content, is.check_ids?.[index])),
      ...(is.archived ? { archived: true } : {}),
    };
    const asked = Array.isArray(input.criteria) ? (input.criteria as { text: string; check_id?: string }[]) : undefined;
    const archived = typeof input.archived === "boolean" ? input.archived : before?.archived;
    return {
      ...(before ? { before } : {}),
      after: {
        name: input.name === undefined ? before?.name ?? "" : text(input.name),
        description: input.description === undefined ? before?.description ?? "" : text(input.description),
        // A criterion that keeps its text keeps its check.
        criteria: asked?.map((item) => criterion(text(item.text), item.check_id ?? before?.criteria.find((old) => old.text.toLowerCase() === text(item.text).toLowerCase())?.check_id))
          ?? before?.criteria ?? [],
        ...(archived ? { archived: true } : {}),
      },
    };
  }

  const shown = ({ name, input }: Pick<AgentAction, "name" | "input">) => (name === "propose_check" ? checkShown(input) : rubricShown(input));

  /** The action's title, what its card shows, and the task it names. */
  function describe({ name, input }: MockCheckAction): Pick<AgentAction, "title" | "tasks" | "input"> {
    if (name === "run_checks") {
      const task = deps.task(text(input.task_id));
      const checks = deps.checks().filter(({ id, enabled }) => (input.check_id ? id === input.check_id : enabled)).map((check) => check.name);
      return { title: task?.title ?? text(input.task_id), input: { ...input, checks }, ...(task ? { tasks: [toRef(task)] } : {}) };
    }
    const now = shown({ name, input });
    return { title: now.after.name, input: { ...input, shown: now } };
  }

  /** Why the action cannot be done now; null when it can. */
  function refuse({ name, input }: Pick<AgentAction, "name" | "input">): MockResponse | null {
    if (name === "run_checks") {
      const task = deps.task(text(input.task_id));
      if (!task) return deps.fail(404, "not_found", `task ${text(input.task_id)} not found`);
      if (NOT_SETTLED.includes(task.status)) return deps.fail(409, "illegal_transition", `checks run on a settled task; this one is ${task.status}`);
      const check = deps.checks().find(({ id }) => id === input.check_id);
      if (input.check_id && !check) return deps.fail(404, "not_found", `check ${text(input.check_id)} not found`);
      if (check && !check.enabled) return conflict(`the check "${check.name}" is switched off`);
      if (!check && !deps.checks().some(({ enabled }) => enabled)) return invalid("the project has no enabled checks");
      return deps.checking(task.id) ? conflict("the checks of this task are running already; get_task has their results when they are finished") : null;
    }
    if (name === "propose_check") {
      if (!deps.admin()) return deps.fail(403, "role_forbidden", "only an admin can add or change checks");
      if (input.check_id && !deps.checks().some(({ id }) => id === input.check_id)) return deps.fail(404, "not_found", `check ${text(input.check_id)} not found`);
      const { before, after } = checkShown(input);
      if (before && same(before, after)) return invalid("the check is like this already");
      if (!after.name || !after.command) return invalid(`check ${after.name ? "command" : "name"} is required`);
      return deps.checks().some(({ id, name: other }) => id !== input.check_id && other.toLowerCase() === after.name.toLowerCase())
        ? invalid(`a check named ${after.name} already exists`) : null;
    }
    if (input.rubric_id && !deps.rubrics().some(({ id }) => id === input.rubric_id)) return deps.fail(404, "not_found", `rubric ${text(input.rubric_id)} not found`);
    const { before, after } = rubricShown(input);
    if (!after.name) return invalid("rubric name is required");
    if (!after.criteria.length) return invalid("a rubric needs at least one criterion");
    if (before) return same(before, after) ? invalid("the rubric is like this already") : null;
    return deps.rubrics().some(({ name: other }) => other.toLowerCase() === after.name.toLowerCase())
      ? conflict(`a rubric named "${after.name}" exists already: change that one, or give this one another name`) : null;
  }

  /** Why the action waits for the person: a check always does. */
  const approval = ({ name }: MockCheckAction, level: string, rests: string | undefined) =>
    rests === "untrusted" ? rests : name === "propose_check" ? "check_command" : rests ?? (level === "ask" ? "ask_first" : undefined);

  /**
   * Carries out an action; the refusal when it cannot. A card whose check or
   * rubric is another by now stays, shows that and asks again. ended is called
   * when the checks it ran are finished.
   */
  function carryOut(action: AgentAction, projectId: string, ended: () => void): MockResponse | null {
    const { name, input } = action;
    const refused = refuse(action);
    if (refused) return refused;
    const settle = (became: Partial<AgentAction>) => Object.assign(action, became, { updated_at: deps.nowIso() });
    delete action.error;
    if (name === "run_checks") {
      settle({ state: "done" });
      deps.run(text(input.task_id), text(input.check_id) || undefined, ended);
      return null;
    }
    const now = shown(action);
    if (!same(now, input.shown)) {
      settle({ input: { ...input, shown: now }, error: `the ${name === "propose_check" ? "check" : "rubric"} has changed since you were asked: look at it again` });
      return null;
    }
    let failed: MockResponse | null;
    if (name === "propose_check") failed = deps.saveCheck(projectId, text(input.check_id), (now as { after: CheckFacts }).after);
    else {
      const { criteria, ...facts } = (now as { after: RubricFacts }).after;
      failed = deps.saveRubric(projectId, text(input.rubric_id), { ...facts, criteria: criteria.map((item) => item.text), check_ids: criteria.map((item) => item.check_id ?? "") });
    }
    if (failed) return failed;
    settle({ state: "done" });
    return null;
  }

  /** Why the agent cannot do this now, as it tells the person. */
  const refusal = (action: MockCheckAction) => (refuse(action)?.body as { error?: { message?: string } } | undefined)?.error?.message;

  return { describe, refuse, refusal, approval, carryOut };
}
