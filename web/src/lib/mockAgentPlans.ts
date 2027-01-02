import { MAX_PLAN_ITEMS, planCircle, removeItem } from "./agentPlans";
import type {
  AgentAction, AgentAutonomy, AgentLimitReason, AgentMessage, AgentPlan, AgentThreadView, IssueDetail, IssueRef, IssueTrackerProvider,
  PlanEdit, PlanIssue, PlanItem, PlanProject, PlanWait,
  SandboxState,
} from "./api";
import type { MockResponse } from "./mock";

/*
 * Plans in the demo, following the server (internal/orchestrator/
 * thread_plans.go, thread_plan_approval.go, thread_plan_starts.go): the same
 * checks, one approval that creates everything, and work that starts once
 * what it waits for is done and merged. A plan is stored on the opener of the
 * turn that last wrote it. The starts of its work are stored with the turn's
 * other actions, where the limits and the log find them, and are shown on the
 * plan.
 */

/** What a demo reply does with plans. */
export interface MockPlanAction {
  name: "draft_plan" | "revise_plan";
  input: { new_project?: PlanProject; parent?: PlanIssue; items?: PlanItem[]; change?: (Partial<PlanItem> & { id: string })[]; remove?: string[] };
}

export const isPlanAction = (action: { name: string }): action is MockPlanAction => action.name === "draft_plan" || action.name === "revise_plan";

/** A plan as it is stored: with the level its starts were agreed on. */
interface StoredPlan extends AgentPlan {
  level?: AgentAutonomy;
}

/** What the plans need from the rest of the mock. */
export interface AgentPlanDeps {
  nowIso(): string;
  makeId(prefix: string): string;
  fail(status: number, code: string, message: string): MockResponse;
  changed(thread: AgentThreadView): void;
  /** Every thread there is, with whose it is. */
  threads(): Iterable<[owner: string, thread: AgentThreadView]>;
  /** What the thread's agent may do now; undefined when it is out of reach. */
  rules(owner: string, thread: AgentThreadView): { level: AgentAutonomy; paused: boolean; atOnce: number; limit?: AgentLimitReason } | undefined;
  /** Whether the agent is linked to the project. */
  allows(owner: string, thread: AgentThreadView, project: string): boolean;
  /** The project as the person may see it now. */
  project(id: string): NonNullable<AgentPlan["project"]>;
  /** Why the person can file no issue in the project. */
  refuse(project: string): MockResponse | null;
  /** The pause of everything. */
  paused(): MockResponse | null;
  issue(ref: unknown, project: string): IssueDetail | undefined;
  tracker(project: string): IssueTrackerProvider | undefined;
  /** Files the issues, blockers first: their ids by item, the parent's under "". */
  file(owner: string, thread: AgentThreadView, project: string, plan: AgentPlan): Map<string, string> | MockResponse;
  /** What is missing before the work of a task that ended is where it was meant for. */
  unmerged(task: string): "unmerged" | "uncommitted" | undefined;
  /** Carries out a start; the refusal when it cannot begin. */
  start(owner: string, thread: AgentThreadView, action: AgentAction, ended: () => void): MockResponse | null;
  /** Creates the project; ended is called once a clone is over. */
  createProject(owner: string, thread: AgentThreadView, action: AgentAction, runsIn: SandboxState, ended: () => void): MockResponse | null;
  stopProject(action: AgentAction): void;
}

const LEVELS: readonly AgentAutonomy[] = ["ask", "manage", "autopilot"];
const DIFFICULTIES: readonly unknown[] = ["small", "normal", "hard", "very_hard"];
/** How long changes gather, and when a start that was refused for a while is tried again (ms). */
const GATHER = 300;
const RETRY = 60_000;

const message = (refused: MockResponse) => (refused.body as { error?: { message?: string } }).error?.message ?? "";
const toRef = ({ id, identifier, title, status, priority }: IssueDetail): IssueRef => ({ id, identifier, title, status, priority });
const plansOf = (thread: AgentThreadView): StoredPlan[] => thread.messages.flatMap(({ plans }) => plans ?? []);
const startId = (plan: string, item: string) => `act_${plan}_${item}`;

export function createAgentPlansMock(deps: AgentPlanDeps) {
  /** The projects that are being made, by plan. */
  const making = new Map<string, AgentAction>();
  /** Why a start was refused for now, by its id. */
  const refused = new Map<string, string>();
  let timer: ReturnType<typeof setTimeout> | undefined;

  const stale = (text = "the plan has changed since: look at it again") => deps.fail(409, "plan_stale", text);
  const wrongState = () => deps.fail(409, "plan_state", "the plan is approved already or being created: that is not possible any more");
  const invalid = (text: string) => deps.fail(400, "invalid_input", text);
  const missing = () => deps.fail(404, "not_found", "Thread or turn not found.");

  // --- the checks ---

  /** checkPlanIssues: why these cannot be a plan. */
  function check(parent: PlanIssue, items: readonly PlanItem[]): MockResponse | null {
    if (!items.length || items.length > MAX_PLAN_ITEMS) return invalid(`a plan has 1 to ${MAX_PLAN_ITEMS} items`);
    if (!parent.title.trim()) return invalid("title is required");
    const ids = items.map(({ id }) => id);
    for (const [index, { id, title, difficulty, reason, blocked_by = [] }] of items.entries()) {
      if (!/^[a-z0-9-]{1,32}$/.test(id)) return invalid(`item id "${id}": use 1 to 32 lowercase letters, digits and dashes`);
      if (ids.indexOf(id) !== index) return invalid(`two items have the id "${id}"`);
      if (!title.trim()) return invalid(`item "${id}": title is required`);
      if (!DIFFICULTIES.includes(difficulty)) return invalid(`item "${id}": difficulty must be one of ${DIFFICULTIES.join(", ")}`);
      if ([...(reason ?? "")].length > 300) return invalid(`item "${id}": the reason has ${[...(reason ?? "")].length} characters; at most 300`);
      const unknown = blocked_by.find((other) => !ids.includes(other));
      if (unknown !== undefined) return invalid(`item "${id}" waits for "${unknown}", which is not in the plan`);
    }
    const circle = planCircle(items);
    if (!circle) return null;
    const name = (id: string) => `"${items.find((item) => item.id === id)?.title}"`;
    if (circle.length === 1) return invalid(`${name(circle[0]!)} waits for itself, so it could never start`);
    const steps = circle.map((id, index) => `${name(id)} waits for ${name(circle[(index + 1) % circle.length]!)}`);
    return invalid(`these items wait for each other, so none of them could ever start: ${steps.slice(0, -1).join(", ")} and ${steps.at(-1)}. Take one of these away`);
  }

  const issueOf = ({ title, description, priority, labels }: PlanIssue): PlanIssue =>
    ({ title: title.trim(), description: description?.trim() ?? "", priority, labels: labels ?? [] });
  const itemOf = (items: readonly PlanItem[]) => (item: PlanItem): PlanItem => ({
    ...issueOf(item), id: item.id, difficulty: item.difficulty, reason: item.reason?.trim() ?? "",
    blocked_by: items.filter(({ id }) => item.blocked_by?.includes(id)).map(({ id }) => id),
  });

  /** Writes a new revision, or refuses it. */
  function write(plan: StoredPlan, parent: PlanIssue, items: readonly PlanItem[], edited: boolean, project?: PlanProject): MockResponse | null {
    const wrong = check(parent, items);
    if (wrong) return wrong;
    Object.assign(plan, {
      parent: issueOf(parent), items: items.map(itemOf(items)), revision: plan.revision + 1, updated_at: deps.nowIso(), ...(project ? { new_project: project } : {}),
    });
    delete plan.error;
    if (edited) plan.edited = true;
    else delete plan.edited;
    return null;
  }

  // --- what the agent writes ---

  const draftOf = (thread: AgentThreadView) => plansOf(thread).find(({ state }) => state !== "created");

  /** Why the reply cannot do this, in the agent's words. */
  function refusal(thread: AgentThreadView, { name }: MockPlanAction): string | undefined {
    const open = draftOf(thread);
    if (name === "draft_plan" && open) return "This conversation has a plan that waits for you already. Approve or discard that one first, or ask me to change the plan.";
    if (name === "revise_plan" && !open) return "There is no plan here that I can still change. What is approved I change in its issues.";
    return undefined;
  }

  /** Drafts a plan as a reply asks, or changes the one that waits, from the person's own edits. */
  function act(thread: AgentThreadView, opener: AgentMessage, { name, input }: MockPlanAction, project: { id: string } | undefined, rests: string | undefined) {
    const now = deps.nowIso();
    const marks = { turn: opener.seq, ...(rests === "untrusted" ? { untrusted: true } : {}), ...(rests === "task_output" ? { task_output: true } : {}) };
    if (name === "draft_plan") {
      if (!input.parent || !input.items || (!input.new_project && !project)) return;
      const plan: StoredPlan = {
        id: deps.makeId("pln"), state: "draft", revision: 0, parent: input.parent, items: [], ...marks,
        ...(input.new_project ? { new_project: input.new_project } : { project: { id: project!.id, access: "ok" } }), created_at: now, updated_at: now,
      };
      if (!write(plan, input.parent, input.items, false)) (opener.plans ??= []).push(plan);
      return;
    }
    const plan = draftOf(thread);
    if (plan?.state !== "draft") return;
    const kept = (input.remove ?? []).reduce<PlanItem[]>((items, id) => removeItem(items, id), plan.items)
      .map((item) => ({ ...item, ...input.change?.find(({ id }) => id === item.id) }));
    const added = (input.items ?? []).filter(({ id }) => !kept.some((item) => item.id === id));
    if (write(plan, input.parent ?? plan.parent, [...kept, ...added], false)) return;
    // It goes with the turn that wrote it last.
    for (const message of thread.messages) {
      if (message.plans?.includes(plan)) message.plans = message.plans.filter((other) => other !== plan);
      if (!message.plans?.length) delete message.plans;
    }
    delete plan.untrusted;
    delete plan.task_output;
    Object.assign(plan, marks);
    (opener.plans ??= []).push(plan);
  }

  // --- approval ---

  function approve(owner: string, thread: AgentThreadView, plan: StoredPlan, input: Record<string, unknown>): MockResponse | null {
    if (plan.revision !== input.revision) return stale();
    if (plan.state !== "draft") return null; // approved already
    const rules = deps.rules(owner, thread);
    if (!rules || rules.paused) return deps.fail(409, "agent_paused", "this agent is paused: it changes nothing in Work until it is resumed in its settings");
    const start = input.start === true;
    const unlinked = () => invalid("this agent is not linked to the plan's project, so it cannot start its work; approve the plan without starting it");
    const paused = deps.paused();
    if (paused) return paused;
    if (plan.new_project) {
      if (input.runs_in !== "sandbox" && input.runs_in !== "host") return invalid('choose where the project\'s tasks run: runs_in must be "sandbox" or "host"');
      if (start && plan.new_project.unlinked) return unlinked();
      return approveWithProject(owner, thread, plan, start, rules.level, input.runs_in);
    }
    if (input.runs_in) return invalid("runs_in is for a plan that creates a project");
    const project = plan.project?.id ?? "";
    const closed = deps.refuse(project);
    if (closed) return closed;
    if (start && !deps.allows(owner, thread, project)) return unlinked();
    const tracker = deps.tracker(project);
    if (tracker && tracker !== input.tracker) return stale(`these issues would now be created in ${tracker} too: look at the plan again`);
    return file(owner, thread, plan, project, start, rules.level);
  }

  /** Creates the issues: all of them, or none and the reason. */
  function file(owner: string, thread: AgentThreadView, plan: StoredPlan, project: string, start: boolean, level: AgentAutonomy): MockResponse | null {
    const made = deps.file(owner, thread, project, plan);
    if (!(made instanceof Map)) return made;
    plan.parent.issue_id = made.get("");
    for (const item of plan.items) item.issue_id = made.get(item.id);
    Object.assign(plan, { state: "created", project: { id: project, access: "ok" }, updated_at: deps.nowIso(), ...(start ? { starts: "on", level } : {}) });
    delete plan.new_project;
    delete plan.error;
    kick();
    return null;
  }

  function approveWithProject(owner: string, thread: AgentThreadView, plan: StoredPlan, start: boolean, level: AgentAutonomy, runsIn: SandboxState): MockResponse | null {
    const now = deps.nowIso();
    const project: AgentAction = {
      id: plan.id, turn: plan.turn, name: "create_project", title: plan.new_project!.name, input: { ...plan.new_project }, state: "waiting", created_at: now, updated_at: now,
    };
    const settle = () => {
      making.delete(plan.id);
      const failed = project.state === "done" ? file(owner, thread, plan, project.project!.id, start, level) : undefined;
      if (project.state === "done" && !failed) return;
      plan.state = "draft";
      plan.error = failed ? message(failed) : project.error || "the clone was stopped";
      // Only the issues are missing: the next approval goes on from there.
      if (failed) {
        plan.project = { id: project.project!.id, access: "ok" };
        delete plan.new_project;
      }
      plan.updated_at = deps.nowIso();
    };
    plan.state = "creating";
    delete plan.error;
    making.set(plan.id, project);
    const cannot = deps.createProject(owner, thread, project, runsIn, () => {
      if (!making.has(plan.id)) return; // the thread is gone
      settle();
      deps.changed(thread);
    });
    if (cannot) Object.assign(project, { state: "failed", error: message(cannot) });
    if (project.state !== "running") settle();
    return null;
  }

  // --- the starts of its work ---

  /** Why an issue is not finished for the ones that wait for it. */
  function blockerWait(id: string, project: string): PlanWait["why"] | undefined {
    const issue = deps.issue(id, project);
    if (!issue) return "gone";
    if (issue.status === "cancelled") return "cancelled";
    const gaveUp = (status: string) => status === "failed" || status === "stopped";
    const finished = issue.task_list.some(({ status }) => !gaveUp(status));
    if (issue.status !== "done") return finished && issue.task_list.every(({ status }) => status === "done" || gaveUp(status)) ? "issue_open" : "blocked";
    const missing = issue.task_list.filter(({ status }) => !finished || !gaveUp(status))
      .map(({ id: task, status }) => (["done", "review", "failed", "stopped"].includes(status) ? deps.unmerged(task) : "unmerged"));
    return missing.includes("unmerged") ? "unmerged" : missing.find(Boolean);
  }

  /** What an open issue of a plan waits for in Work. */
  function itemWait(plan: StoredPlan, item: PlanItem, issue: IssueDetail): PlanWait | undefined {
    if (issue.status !== "todo") return { why: "parked" };
    if (issue.task_list.length) return { why: "task" };
    const ids = new Set(issue.blocked_by_issues.map(({ id }) => id));
    for (const other of plan.items) {
      if (item.blocked_by?.includes(other.id) && other.issue_id && !deps.issue(other.issue_id, issue.project_id)) ids.add(other.issue_id);
    }
    const found = [...ids].map((id) => ({ id, why: blockerWait(id, issue.project_id) }));
    for (const why of ["cancelled", "gone", "issue_open", "blocked", "unmerged", "uncommitted"]) {
      const these = found.filter((blocker) => blocker.why === why);
      if (these.length) return { why, issues: these.map(({ id }) => refOf(plan, id)) };
    }
    return undefined;
  }

  /** An issue as it is now; one that was deleted keeps the title it has in the plan. */
  function refOf(plan: StoredPlan, id: string): IssueRef {
    const issue = deps.issue(id, plan.project?.id ?? "");
    if (issue) return toRef(issue);
    return { id, identifier: "", title: plan.items.find(({ issue_id }) => issue_id === id)?.title ?? "", status: "cancelled", priority: 0 };
  }

  /** What keeps all of the plan from starting. */
  function holdOf(owner: string, thread: AgentThreadView, plan: StoredPlan): string | undefined {
    const project = plan.project?.id ?? "";
    if (thread.archived) return "thread";
    if (deps.paused()) return "paused";
    const rules = deps.rules(owner, thread);
    if (!rules) return "agent";
    if (rules.paused) return "agent_paused";
    if (LEVELS.indexOf(rules.level) < LEVELS.indexOf(plan.level ?? "ask")) return "level";
    const { access } = deps.project(project);
    if (access === "no_access" || access === "missing") return "project";
    if (!deps.allows(owner, thread, project)) return "link";
    const code = (deps.refuse(project)?.body as { error?: { code?: string } } | undefined)?.error?.code;
    if (code) return code === "project_archived" ? "archived" : code === "module_off" ? "module" : "project";
    const parent = plan.parent.issue_id && deps.issue(plan.parent.issue_id, project);
    return !parent || parent.status === "done" || parent.status === "cancelled" ? "parent" : undefined;
  }

  const startsOf = (thread: AgentThreadView, plan: StoredPlan) => thread.messages[plan.turn - 1]?.actions ?? [];

  /** The items whose work has not started, with what each waits for; ready ones may start now. */
  function look(owner: string, thread: AgentThreadView, plan: StoredPlan): { hold?: string; open: { item: PlanItem; wait?: PlanWait; ready?: boolean }[] } {
    const hold = holdOf(owner, thread, plan);
    const open = plan.items.flatMap((item) => {
      const id = startId(plan.id, item.id);
      const start = startsOf(thread, plan).find((action) => action.id === id);
      const issue = item.issue_id ? deps.issue(item.issue_id, plan.project?.id ?? "") : undefined;
      if ((start && start.state !== "failed") || !issue || issue.status === "done" || issue.status === "cancelled") return [];
      if (hold || issue.status === "in_progress" || issue.status === "in_review") return [{ item }];
      const limit = deps.rules(owner, thread)?.limit;
      const wait = itemWait(plan, item, issue)
        ?? (start ? { why: "failed", text: start.error } : refused.has(id) ? { why: "usage", text: refused.get(id) } : limit ? { why: limit } : undefined);
      return [wait ? { item, wait } : { item, ready: true }];
    });
    return { ...(hold ? { hold } : {}), open };
  }

  function begin(owner: string, thread: AgentThreadView, plan: StoredPlan, item: PlanItem) {
    const project = deps.project(plan.project?.id ?? "");
    const issue = deps.issue(item.issue_id, project.id);
    const now = deps.nowIso();
    const action: AgentAction = {
      id: startId(plan.id, item.id), turn: plan.turn, name: "start_issue", title: issue?.title ?? item.title,
      input: { project_id: project.id, issue: issue?.identifier, difficulty: item.difficulty, reason: item.reason || "Part of an approved plan" },
      ...(issue ? { issue: toRef(issue) } : {}), state: "waiting", project, created_at: now, updated_at: now,
    };
    const opener = thread.messages[plan.turn - 1];
    if (!opener) return;
    (opener.actions ??= []).push(action);
    const cannot = deps.start(owner, thread, action, () => {
      if (action.state === "waiting") {
        // Nobody is asked here: what is kept free makes it wait.
        opener.actions = opener.actions?.filter((other) => other !== action);
        refused.set(action.id, action.error ?? "");
        setTimeout(() => {
          refused.delete(action.id);
          kick();
        }, RETRY);
      }
      deps.changed(thread);
    });
    if (cannot) Object.assign(action, { state: "failed", error: message(cannot) });
  }

  /** Starts what may start of every plan whose work starts by itself. */
  function sync() {
    for (const [owner, thread] of deps.threads()) {
      for (const plan of plansOf(thread)) {
        if (plan.starts !== "on") continue;
        let begun = false;
        for (;;) {
          const { hold, open } = look(owner, thread, plan);
          if (!open.length) plan.starts = "done";
          const next = hold ? undefined : open.find(({ ready }) => ready);
          if (!next) break;
          begin(owner, thread, plan, next.item);
          begun = true;
        }
        if (begun || plan.starts !== "on") deps.changed(thread);
      }
    }
  }

  /** Something changed that a start may have waited for. */
  function kick() {
    timer ??= setTimeout(() => {
      timer = undefined;
      sync();
    }, GATHER);
  }

  // --- what the person sees ---

  function describe(owner: string, thread: AgentThreadView, stored: StoredPlan): AgentPlan {
    const { level: _level, ...plan } = stored;
    const project = plan.project && deps.project(plan.project.id);
    if (project && !project.name) {
      const { id, turn, state, revision, starts, created_at, updated_at } = plan;
      return { id, turn, state, revision, project, parent: { title: "", priority: 0 }, items: [], ...(starts ? { starts } : {}), created_at, updated_at };
    }
    const atOnce = deps.rules(owner, thread)?.atOnce;
    const shown: AgentPlan = { ...plan, ...(project ? { project } : {}), ...(atOnce ? { at_once: atOnce } : {}) };
    if (plan.state === "draft") {
      const tracker = project && deps.tracker(project.id);
      return tracker ? { ...shown, tracker } : shown;
    }
    if (plan.state === "creating") {
      const job = making.get(plan.id)?.clone_job;
      return job ? { ...shown, clone_job: job } : shown;
    }
    const { hold, open } = plan.starts === "on" ? look(owner, thread, stored) : { open: [] };
    if (open.some(({ ready }) => ready) && !hold) kick();
    const withIssue = <T extends PlanIssue>(about: T): T => {
      const issue = about.issue_id ? deps.issue(about.issue_id, project?.id ?? "") : undefined;
      return issue ? { ...about, issue: toRef(issue) } : about;
    };
    return {
      ...shown, parent: withIssue(plan.parent), ...(hold ? { hold: { why: hold } } : {}),
      items: plan.items.map((item) => {
        const wait = open.find((candidate) => candidate.item === item)?.wait;
        return { ...withIssue(item), ...(wait ? { wait } : {}) };
      }),
    };
  }

  /** The messages with each plan as it is now, and the starts of its work on its items instead of among the actions. */
  function describeAll(owner: string, thread: AgentThreadView, messages: readonly AgentMessage[]): AgentMessage[] {
    const starts = new Set(plansOf(thread).flatMap(({ id, items }) => items.map((item) => startId(id, item.id))));
    if (!plansOf(thread).length) return [...messages];
    return messages.map(({ plans, actions, ...message }) => {
      const own = actions?.filter(({ id }) => !starts.has(id));
      return {
        ...message, ...(own?.length ? { actions: own } : {}),
        ...(plans ? { plans: plans.map((plan) => {
          const shown = describe(owner, thread, plan);
          return { ...shown, items: shown.items.map((item) => {
            const start = actions?.find(({ id }) => id === startId(plan.id, item.id));
            return start ? { ...item, start } : item;
          }) };
        }) } : {}),
      };
    });
  }

  /** /api/threads/{id}/plans/{plan}[/approve|/starts]. */
  function route(owner: string, thread: AgentThreadView, method: string, id: string, what: string | undefined, input: Record<string, unknown>): MockResponse {
    const plan = plansOf(thread).find((candidate) => candidate.id === id);
    if (!plan) return missing();
    const answer = (cannot: MockResponse | null): MockResponse => {
      if (cannot) return cannot;
      deps.changed(thread);
      const shown = describeAll(owner, thread, thread.messages).flatMap(({ plans }) => plans ?? []).find((candidate) => candidate.id === id);
      return { status: 200, body: structuredClone(shown) };
    };
    if (!what && method === "DELETE") {
      if (plan.state !== "draft") return wrongState();
      for (const opener of thread.messages) {
        opener.plans = opener.plans?.filter((other) => other !== plan);
        if (!opener.plans?.length) delete opener.plans;
      }
      deps.changed(thread);
      return { status: 200, body: { deleted: true, id } };
    }
    if (!what && method === "PUT") {
      const edit = input as unknown as PlanEdit;
      if (plan.state !== "draft") return wrongState();
      if (edit.new_project && !plan.new_project) return invalid("this plan is for a project that exists");
      const closed = plan.project && deps.refuse(plan.project.id);
      if (closed) return closed;
      const wrong = check(edit.parent, edit.items);
      if (wrong) return wrong;
      return edit.revision === plan.revision ? answer(write(plan, edit.parent, edit.items, true, edit.new_project)) : stale();
    }
    if (what === "approve" && method === "POST") return answer(approve(owner, thread, plan, input));
    if (what !== "starts" || method !== "POST") return missing();
    if (plan.state !== "created") return wrongState();
    if (input.on !== true) {
      if (plan.starts === "on") plan.starts = "stopped";
      return answer(null);
    }
    const level = deps.rules(owner, thread)?.level ?? "ask";
    Object.assign(plan, { starts: "on", level });
    // What failed is tried again.
    const opener = thread.messages[plan.turn - 1];
    if (opener?.actions) opener.actions = opener.actions.filter(({ id: action, state }) => state !== "failed" || !plan.items.some((item) => startId(plan.id, item.id) === action));
    kick();
    return answer(null);
  }

  /** Whether the issue is a step of an approved plan of this agent for this person. */
  const isStep = (owner: string, agent: string | undefined, project: string, issue: string) => [...deps.threads()].some(([whose, thread]) =>
    whose === owner && thread.agent_id === agent && plansOf(thread).some((plan) =>
      plan.state === "created" && plan.project?.id === project && plan.items.some(({ issue_id }) => issue_id === issue)));

  return {
    refusal, act, route, kick, describeAll, isStep,
    /** The thread goes: a project of its plans that is being cloned stops. */
    drop(thread: AgentThreadView | undefined) {
      for (const { id } of thread ? plansOf(thread) : []) {
        const project = making.get(id);
        making.delete(id);
        if (project) deps.stopProject(project);
      }
    },
  };
}
