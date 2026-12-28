import { createAccessActionsMock, isAccessAction, type AccessDeps, type MockAccessAction, type MockAgentRules } from "./mockAccessActions";
import { isSensitiveAction, type createSensitiveActionsMock, type MockSensitiveAction } from "./mockSensitiveActions";
import { describeAdvice } from "./mockTaskDecisions";
import type {
  AgentAction,
  AgentAutonomy,
  AgentLimits,
  AgentOff,
  TurnResearch,
  AgentMessage,
  AgentSchedule,
  AgentThread,
  AgentThreadView,
  BuiltinAgent,
  TaskStarter,
  ChatChoice,
  ChatOutcome,
  ChatRun,
  ThreadAgent,
  ThreadAgentGroup,
  TurnSources,
  IssueRef,
  ThreadProposalInput,
  ThreadProposalResult,
  ThreadProposalStatus,
} from "./api";
import { sameChoice } from "./chatChoice";
import type { MockMethod, MockResponse } from "./mock";
import { activityOf, LIMIT_DEFAULTS, limitReached, readLimits } from "./mockAgentLimits";
import { createAgentPlansMock, isPlanAction, type MockPlanAction } from "./mockAgentPlans";
import type { createChatChoiceMock } from "./mockChatChoice";
import type { createProjectActionsMock, MockProjectAction, MockProjectInput } from "./mockProjectActions";
import type { AgentBy, createIssueActionsMock, MockAction } from "./mockIssueActions";
import { isBakeOffAction, type createBakeOffActionsMock, type MockBakeOffAction } from "./mockBakeOffActions";
import { isCheckAction, type createCheckActionsMock, type MockCheckAction } from "./mockCheckActions";
import { isTaskAction, type createTaskActionsMock, type MockTaskAction } from "./mockTaskActions";
import type { createAgentLibraryMock, MockLibraryAction } from "./mockAgentLibrary";
import { isCheckoutAction, type createCheckoutActionsMock, type MockCheckoutAction } from "./mockCheckoutActions";
import { isAutomationAction, type createAutomationActionsMock, type MockAutomationAction } from "./mockAutomationActions";
import type { createAgentNotesMock, MockNoteAction, NotesAgent } from "./mockAgentNotes";
import type { WorkSourcesMock } from "./mockSources";
import type { createThreadFilesMock } from "./mockThreadFiles";
import type { MockReportDraft, createReportsMock } from "./mockReports";
import type { createAgentSchedulesMock } from "./mockAgentSchedules";
import { composeMockNews, createFollowUpsMock } from "./mockFollowUps";
import { createThreadStateMock } from "./mockThreadState";

/** What filing proposals needs from the rest of the mock: the target checks and Issues. */
export interface ThreadProposalDeps {
  /** 403 when the caller is no member or only a viewer of the project. */
  access(projectId: string): MockResponse | null;
  /** 400, 404 or 409 when the project is unnamed, missing, archived or has Issues off. */
  target(projectId: string): MockResponse | null;
  /** Files one triage issue with the Agent origin: 201 with its IssueRef, or the error. */
  file(projectId: string, fields: Omit<ThreadProposalInput, "key">): MockResponse;
  /** The issue as it is now, undefined once deleted. */
  ref(issueId: string): IssueRef | undefined;
  /** True when the caller can still read the project (GET .../proposals). */
  readable(projectId: string): boolean;
  /** The project's id, name and archived flag; undefined once deleted. */
  project(projectId: string): { id: string; name: string; archived: boolean } | undefined;
  /** True when the issue's last triage decision was a dismissal. */
  dismissed(issueId: string): boolean;
  /** The fingerprint of a filed text (agentProposals.ts), injected: node --test loads this file without a bundler. */
  textHash?(title: string, description: string): string;
}

const PROPOSAL_FIELDS = new Set(["key", "title", "description", "priority", "labels"]);
const THREAD_LINK = /(thr|rpt)_[0-9a-f]{24}/;

const bytes = (value: string) => new TextEncoder().encode(value).length;
const fold = (value: string) => value.replace(/[A-Z]/g, (c) => c.toLowerCase());

function summary({ messages: _, sources: __, ...thread }: AgentThreadView): AgentThread {
  return thread;
}

/** What the demo agent answers: the reply to stream, or how the turn fails. */
export interface MockReplyPlan {
  text: string;
  /** Settle as failed with this code once `failAfter` chunks have streamed. */
  failure?: string;
  failAfter?: number;
  /** Delay before the first words, and between chunks (ms). */
  delayMs?: number;
  chunkMs?: number;
  /** What web research did before the reply; its phases show first. */
  research?: TurnResearch;
  /** What the agent does in Work once it has replied, or proposes when it may not. */
  actions?: (MockAction | MockProjectAction | MockTaskAction | MockNoteAction | MockPlanAction | MockCheckAction | MockLibraryAction | MockSettingsAction | MockCheckoutAction | MockAutomationAction | MockBakeOffAction | MockSensitiveAction | MockAccessAction)[];
  /** It read what a task's agent wrote, so every change waits from here on. */
  readsTask?: true;
}

/** What Claude Code picks in the demo when no model is chosen. */
const DEFAULT_MODEL = "claude-opus-5-6";

const LEVELS: readonly unknown[] = ["ask", "manage", "autopilot"];
const LIBRARY_ACTION = /^save_(skill|memory|template)$|^decide_learning$/;
const SETTINGS_ACTION = /^change_(project_settings|spend_limits)$/;

/** A change of settings as a demo reply asks for it: what each value becomes. */
export interface MockSettingsAction {
  name: "change_project_settings" | "change_spend_limits";
  input: { project_id?: string; changes: { field: string; to: unknown }[] };
}

/** What a person last chose for an agent of someone else, and the instructions they had read. */
export interface MockAgentChoice {
  autonomy?: AgentAutonomy;
  limits?: AgentLimits;
  version: number;
}

/** What stays possible in a thread whose agent is out of reach: reading,
 *  renaming, archiving, stopping, turning a change down or putting one back, and deleting. */
function readOnlyAllows(method: MockMethod, action: string | undefined, extra: string | undefined, input: Record<string, unknown>): boolean {
  if (method === "GET" || method === "DELETE" || action === "read" || action === "unread") return true;
  if (!action) return input.research == null && input.choice == null;
  if (action === "actions") return extra === "undo" || input.decision === "reject";
  if (action === "plans") return extra === "starts" && input.on === false;
  if (action === "schedules") return method === "PATCH" && input.enabled === false && Object.keys(input).length === 1;
  return method === "PUT" && (action === "turns" || action === "reports");
}

/** Splits a reply into the drafts a stream would show: a few words at a time. */
function chunks(text: string, size = 4): string[] {
  const words = text.match(/\S+\s*/g) ?? [text];
  const out: string[] = [];
  for (let i = 0; i < words.length; i += size) out.push(words.slice(i, i + size).join(""));
  return out;
}

export function createThreadsMock(deps: {
  makeId(prefix: string): string;
  nowIso(): string;
  emit(id: string): void;
  fail(status: number, code: string, message: string): MockResponse;
  /** The reply to a new message; without it the mock echoes the message. */
  compose?(content: string, earlier: readonly AgentMessage[], thread: string, research: boolean, run?: ChatRun): MockReplyPlan;
  /** What the demo agent read on the Git host, when the message asks for that. */
  readGit?(content: string, projectId?: string): string | undefined;
  /** Which account, model and effort chats run on (mockChatChoice.ts). */
  models?: ReturnType<typeof createChatChoiceMock>;
  /** The skills, memories and templates the demo agent changes. */
  library?: ReturnType<typeof createAgentLibraryMock>;
  /** A refusal for a new turn (the instance-wide pause), or null. */
  refuse?(): MockResponse | null;
  /** Threads an owner starts with (demo content). */
  seed?(owner: string): AgentThreadView[];
  /** Agents an owner starts with (demo content). */
  seedAgents?(owner: string): ThreadAgent[];
  seedAgentGroups?(owner: string): ThreadAgentGroup[];
  /** The levels an owner starts with for agents of others, by agent (demo content). */
  seedAgentChoices?(owner: string): Record<string, MockAgentChoice>;
  /** The agents an owner starts with paused, "" for the built-in one (demo content). */
  seedPaused?(owner: string): string[];
  /** Every account; none where nobody can share. */
  people?(): { id: string; name: string; disabled?: boolean }[];
  /** The project the built-in Agent acts in (demo content). */
  actsIn?(): string;
  /** The person's timezone, for the first Work sources of an agent's thread. */
  zone?(): string;
  proposals: ThreadProposalDeps;
  /** The settings and spend limits an agent proposes to change ("" for all projects). */
  settings?: {
    name(project: string): string;
    read(project: string, field: string): unknown;
    write(project: string, field: string, value: unknown): void;
  };
  /** What never happens without a signed-in person (mockSensitiveActions.ts). */
  sensitive?: ReturnType<typeof createSensitiveActionsMock>;
  /** The request_id of the dialog a task shows now. */
  openRequest?(task: string): string | undefined;
  /** What agents may do without asking (mockAccessActions.ts). */
  access?: AccessDeps;
  /** Creates projects for agents (mockProjectActions.ts). */
  projectActions?: ReturnType<typeof createProjectActionsMock>;
  /** What agents change in issues (mockIssueActions.ts), and the person they do it for. */
  issueActions?: ReturnType<typeof createIssueActionsMock>;
  /** What agents do with tasks (mockTaskActions.ts). */
  taskActions?: ReturnType<typeof createTaskActionsMock>;
  /** What agents do with bake-offs (mockBakeOffActions.ts). */
  bakeOffActions?: ReturnType<typeof createBakeOffActionsMock>;
  /** What agents do with checks and rubrics (mockCheckActions.ts), and how those of a task ended last. */
  checkActions?: ReturnType<typeof createCheckActionsMock>;
  /** What agents do with the main checkout of a project (mockCheckoutActions.ts). */
  checkoutActions?: ReturnType<typeof createCheckoutActionsMock>;
  /** What agents do with schedules and triggers (mockAutomationActions.ts). */
  automationActions?: ReturnType<typeof createAutomationActionsMock>;
  checkResults?(task: string): string;
  actor?(): AgentBy["actor"];
  /** What is missing before the work of a task that ended is merged. */
  unmerged?(task: string): "unmerged" | "uncommitted" | undefined;
  /** What agents remember for each person (mockAgentNotes.ts). */
  notes?: ReturnType<typeof createAgentNotesMock>;
  /** Work sources (mockSources.ts): the selection route and each turn's data. */
  sources?: WorkSourcesMock;
  /** A thread's private files (mockThreadFiles.ts). */
  files?: ReturnType<typeof createThreadFilesMock>;
  /** A thread's private reports (mockReports.ts). */
  reports?: ReturnType<typeof createReportsMock>;
  /** A thread's schedules (mockAgentSchedules.ts), what a report run writes, and the end of a run. */
  schedules?: ReturnType<typeof createAgentSchedulesMock>;
  scheduledReport?(question: string, used: TurnSources | undefined, text: string): MockReportDraft;
  scheduledEnded?(thread: string, turn: number): void;
  /** A thread that went on by itself waits for its person. */
  waits?(thread: string): void;
}) {
  const owners = new Map<string, Map<string, AgentThreadView>>();
  const agentsOf = new Map<string, Map<string, ThreadAgent>>();
  const groupsOf = new Map<string, ThreadAgentGroup[]>();
  const builtinOf = new Map<string, BuiltinAgent>();
  const builtinFor = (owner: string): BuiltinAgent => builtinOf.get(owner) ?? { autonomy: "manage", limits: {} };
  /** The agents each person paused, "" for the built-in one. */
  const pausedOf = new Map<string, Set<string>>();
  const builtinChoiceOf = new Map<string, ChatChoice>();
  const choicesOf = new Map<string, Map<string, MockAgentChoice>>();
  /** thread id → submission key → what it filed; never part of an issue. */
  const filed = new Map<string, Map<string, { digest: string; textHash?: string; projectId: string; issueId: string; at: string }>>();
  /** What a stopped reply had left to say, by its opener: continuing says it. */
  const unsaid = new WeakMap<AgentMessage, string>();
  const missing = () => deps.fail(404, "not_found", "Thread or turn not found.");
  const invalid = () => deps.fail(400, "invalid_input", "Invalid thread request.");
  const conflict = () => deps.fail(409, "illegal_transition", "Thread or turn has changed.");
  const ok = (body: unknown, status = 200) => ({ status, body: structuredClone(body) });

  const states = createThreadStateMock({
    nowIso: deps.nowIso, fail: deps.fail,
    reaches: (project) => linkRef(project).access === "ok",
    task: (id) => deps.taskActions?.stateOf(id),
  });
  /** A thread as every list and change of it returns it. */
  const stated = (owner: string, thread: AgentThreadView) => states.describe(thread, summary(marked(owner, thread)));

  const followUps = createFollowUpsMock({
    task: (id) => deps.taskActions?.ref(id),
    answered: (id) => deps.taskActions?.answered(id) ?? false,
    checking: (id) => Boolean(deps.taskActions?.checking(id)),
    *threads() {
      for (const [owner, threads] of owners) for (const thread of threads.values()) yield [owner, thread];
    },
    paused: () => Boolean(deps.refuse?.()),
    agent(owner, agent) {
      const { paused, limits } = rulesFor(owner, agent);
      return { paused, turns: limits.turns_per_day, unlimited: limits.turns_unlimited };
    },
    changed: ({ id }) => deps.emit(id),
    waits: (thread) => deps.waits?.(thread),
    settled: (thread) => states.touch(thread),
    start(owner, thread, opener, ended) {
      const { run } = outcomeOf(owner, thread);
      const seq = thread.messages.length + 1;
      const message: AgentMessage = {
        seq, turn: seq, role: "user", client_id: `followup:${seq}`, state: "pending", created_at: deps.nowIso(), ...opener, ...(run ? { run } : {}),
      };
      sendNotes(owner, thread, message);
      thread.messages.push(message);
      thread.updated_at = message.created_at;
      play(owner, thread, message, planOn(run, composeMockNews(opener.follow_up?.tasks ?? [], rulesFor(owner, thread.agent_id).level === "autopilot", deps.taskActions?.asks, rulesFor(owner, thread.agent_id).closes, deps.checkResults)), undefined, () => ended(message));
      deps.emit(thread.id);
    },
  });

  const plans = createAgentPlansMock({
    makeId: deps.makeId, nowIso: deps.nowIso, fail: deps.fail,
    changed(thread) {
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
    },
    *threads() {
      for (const [owner, threads] of owners) for (const thread of threads.values()) yield [owner, thread];
    },
    rules(owner, { agent_id: agent }) {
      if (agent && !usable(owner, agent)) return undefined;
      const { level, limits, paused } = rulesFor(owner, agent);
      const day = deps.taskActions?.count(actionsOf(owner, agent));
      const limit = day && limitReached(limits, day, true);
      return { level, paused, atOnce: limits.tasks_before_asking, ...(limit ? { limit } : {}) };
    },
    allows, project: linkRef,
    refuse: (project) => deps.proposals.access(project) ?? deps.proposals.target(project),
    paused: () => deps.refuse?.() ?? null,
    issue: (ref, project) => deps.issueActions?.detail(ref, project),
    tracker: (project) => deps.issueActions?.exportsTo(project),
    file: (owner, thread, project, plan) => deps.issueActions?.filePlan(byAgent(owner, thread), project, plan) ?? missing(),
    unmerged: (task) => deps.unmerged?.(task),
    start: (owner, thread, action, ended) => deps.taskActions?.carryOut(
      byAgent(owner, thread), action, action.project?.id ?? "", rulesFor(owner, thread.agent_id).limits.kept_free_percent, ended,
    ) ?? null,
    createProject: startProject,
    stopProject: (action) => deps.projectActions?.stop(action),
  });

  /** The person resumed an agent, or changed what it may do. */
  function rulesChanged(owner: string) {
    followUps.rulesChanged(owner);
    plans.kick();
  }

  function threadsFor(owner: string): Map<string, AgentThreadView> {
    let threads = owners.get(owner);
    if (!threads) {
      threads = new Map((deps.seed?.(owner) ?? []).map((thread) => [thread.id, thread]));
      owners.set(owner, threads);
    }
    return threads;
  }

  function agentsFor(owner: string): Map<string, ThreadAgent> {
    let agents = agentsOf.get(owner);
    if (!agents) {
      agents = new Map((deps.seedAgents?.(owner) ?? []).map((agent) => [agent.id, agent]));
      agentsOf.set(owner, agents);
    }
    return agents;
  }

  function groupsFor(owner: string): ThreadAgentGroup[] {
    let groups = groupsOf.get(owner);
    if (!groups) {
      groups = deps.seedAgentGroups?.(owner) ?? [];
      groupsOf.set(owner, groups);
    }
    return groups;
  }

  function choicesFor(owner: string): Map<string, MockAgentChoice> {
    let choices = choicesOf.get(owner);
    if (!choices) {
      choices = new Map(Object.entries(deps.seedAgentChoices?.(owner) ?? {}));
      choicesOf.set(owner, choices);
    }
    return choices;
  }

  function pausedFor(owner: string): Set<string> {
    let paused = pausedOf.get(owner);
    if (!paused) {
      paused = new Set(deps.seedPaused?.(owner));
      pausedOf.set(owner, paused);
    }
    return paused;
  }

  /** What a thread's agent may do by itself for this person now. */
  function rulesFor(owner: string, agent: string | undefined) {
    const chosen = usable(owner, agent) ?? builtinFor(owner);
    const { autonomy, limits } = chosen;
    // Never on an agent of someone else: these permissions are its owner's alone.
    const own = !("owner" in chosen && chosen.owner);
    const closes = Boolean(chosen.close_tasks) && own, closesIssues = Boolean(chosen.close_issues) && own, pushes = Boolean(chosen.push_branches) && own, pulls = Boolean(chosen.pull_branches) && own;
    return { level: autonomy, limits: { ...LIMIT_DEFAULTS[autonomy], ...limits }, paused: pausedFor(owner).has(agent ?? ""), closes, closesIssues, pushes, pulls };
  }

  /** How far the person's own agents go, for a card that changes it. */
  function accessFor(owner: string) {
    if (!deps.access) return undefined;
    const PERMISSIONS = ["close_tasks", "close_issues", "push_branches", "pull_branches"] as const;
    return createAccessActionsMock(deps.access, {
      read(id) {
        const agent = id === "builtin" ? undefined : agentsFor(owner).get(id);
        if (!agent && id !== "builtin") return undefined;
        const { autonomy, limits, close_tasks, close_issues, push_branches, pull_branches } = agent ?? builtinFor(owner);
        const rules: MockAgentRules = {
          autonomy, limits, close_tasks: Boolean(close_tasks), close_issues: Boolean(close_issues), push_branches: Boolean(push_branches),
          pull_branches: Boolean(pull_branches), paused: pausedFor(owner).has(agent ? id : ""),
        };
        return { name: agent?.name ?? "General agent", shared: Boolean(agent?.shared), rules };
      },
      write(id, { paused, autonomy, limits, ...given }) {
        const on = Object.fromEntries(PERMISSIONS.map((key) => [key, given[key] || undefined]));
        const agent = agentsFor(owner).get(id);
        if (agent) Object.assign(agent, { autonomy, limits, ...on });
        else builtinOf.set(owner, { autonomy, limits, ...on });
        if (paused) pausedFor(owner).add(agent ? id : "");
        else pausedFor(owner).delete(agent ? id : "");
        rulesChanged(owner);
      },
    });
  }

  /** An agent as it is for this person, or why they cannot use it: the
   *  server's agentFor, asked again on every use. */
  function agentFor(person: string, id: string): ThreadAgent | AgentOff {
    const own = agentsFor(person).get(id);
    if (own) return own;
    const owner = (deps.people?.() ?? []).find((other) => other.id !== person && agentsFor(other.id).has(id));
    const agent = owner && agentsFor(owner.id).get(id);
    if (!owner || !agent) return "deleted";
    if (!agent.shared) return "not_shared";
    const projects = agent.projects.map((project) => linkRef(project.id)).filter(({ access }) => access === "ok" || access === "archived");
    if (!projects.length) return "no_access";
    if (owner.disabled) return "owner_off";
    const { links_notice: _, close_tasks: _tasks, close_issues: _issues, push_branches: _pushes, pull_branches: _pulls, ...rest } = agent;
    const choice = choicesFor(person).get(id);
    const changed = Boolean(choice && choice.version !== agent.instructions_version);
    const ended = changed && choice?.autonomy === "autopilot";
    return {
      ...rest, owner: owner.name, projects,
      autonomy: ended ? "manage" : choice?.autonomy ?? (agent.autonomy === "ask" ? "ask" : "manage"),
      limits: choice?.limits ?? {},
      ...(changed ? { instructions_changed: true } : {}), ...(ended ? { autopilot_ended: true } : {}),
    };
  }

  function usable(person: string, id: string | undefined): ThreadAgent | undefined {
    const agent = id ? agentFor(person, id) : undefined;
    return typeof agent === "object" ? agent : undefined;
  }

  /** The person's own agents, then those others share with them. */
  function agentsOfPerson(person: string): ThreadAgent[] {
    const others = (deps.people?.() ?? []).filter(({ id }) => id !== person).flatMap(({ id }) => [...agentsFor(id).keys()]);
    return [...agentsFor(person).values(), ...others.map((id) => usable(person, id)).filter((agent) => agent !== undefined)];
  }

  /** An agent as its notes need it: "" is the built-in one. */
  function notesAgent(person: string, id: string): NotesAgent {
    const agent = id ? agentFor(person, id) : undefined;
    if (typeof agent === "string") return { id, off: agent, linked: () => false };
    return { id, linked: (project) => !agent || agent.projects.some((link) => link.id === project) };
  }

  /** A thread with someone else's agent says what that is called and, when it
   *  is out of reach, why. */
  function marked(owner: string, thread: AgentThreadView): AgentThreadView {
    if (!thread.agent_id || agentsFor(owner).has(thread.agent_id)) return thread;
    const agent = agentFor(owner, thread.agent_id);
    if (typeof agent === "string") return { ...thread, agent_off: agent };
    thread.agent_name = agent.name;
    return thread;
  }

  /** Whether the thread's agent may work with the project, as the server
   *  decides: a linked one, or any for the built-in Agent. */
  function allows(owner: string, thread: AgentThreadView | undefined, projectId: string): boolean {
    return !thread?.agent_id || Boolean(usable(owner, thread.agent_id)?.projects.some((project) => project.id === projectId));
  }
  /** What chats with the agent start on for this person. */
  function startOf(owner: string, agentId = ""): ChatOutcome {
    const agent = usable(owner, agentId);
    return deps.models?.start(agentId, agent ? agent.choice : builtinChoiceOf.get(owner), Boolean(agent?.owner)) ?? {};
  }

  /** What the thread runs on next, or why it cannot. */
  function outcomeOf(owner: string, thread: AgentThreadView): ChatOutcome {
    return thread.choice && deps.models ? deps.models.check(thread.choice, thread.agent_id ?? "") : startOf(owner, thread.agent_id);
  }

  function refuseChoice({ problem }: ChatOutcome): MockResponse | null {
    if (!problem) return null;
    return deps.fail(409, problem.code.endsWith("_blocked") ? "blocked_by_preferences" : problem.code, problem.message);
  }

  /** The `choice` of a request: absent, cleared (undefined) or checked. */
  function askedChoice(input: Record<string, unknown>, agentId = ""): { choice?: ChatChoice; refused?: MockResponse | null } {
    if (input.choice == null || !deps.models) return {};
    const choice = deps.models.parse(input.choice);
    if (choice === null) return { refused: invalid() };
    return { choice, refused: choice && refuseChoice(deps.models.check(choice, agentId)) };
  }

  /** The reply's plan on an account: a full plan and a missing sign-in end it before the first word. */
  function planOn(run: ChatRun | undefined, plan: MockReplyPlan): MockReplyPlan {
    const account = deps.models?.accountOf(run);
    if (account?.budget_reached) return { text: "", failure: "platform_budget_reached", delayMs: 600 };
    if (!account || (account.signed_in && !account.room(run?.model).full)) return plan;
    return { text: "", failure: account.signed_in ? "usage_exhausted" : "credentials_unavailable", delayMs: 600 };
  }

  const refuseBound = () => deps.fail(403, "agent_bound", "This agent is not linked to that project.");

  /** A project as the person may see it now. */
  function linkRef(id: string): ThreadAgent["projects"][number] {
    const project = deps.proposals.project(id);
    if (!deps.proposals.readable(id)) return { id, access: "no_access" };
    if (!project) return { id, access: "missing" };
    return { id, name: project.name, access: project.archived ? "archived" : "ok" };
  }

  /** /api/thread-agents: the person's own agents, and the ones shared with them. */
  function routeAgents(owner: string, method: MockMethod, url: URL, input: Record<string, unknown>, newId = deps.makeId("tag")): MockResponse {
    const threads = threadsFor(owner);
    const agents = agentsFor(owner);
    const [, , , id, sub, note] = url.pathname.split("/");
    const now = deps.nowIso();
    if (sub === "notes" && deps.notes) {
      const agent = notesAgent(owner, id === "builtin" ? "" : id);
      // Out of reach, it exists only for someone who has notes or a thread with it.
      if (agent.off && !deps.notes.has(owner, id) && ![...threads.values()].some((thread) => thread.agent_id === id)) return missing();
      return deps.notes.route(owner, method, agent, note || undefined, input);
    }
    if (sub === "pause") {
      const agent = id === "builtin" ? "" : id;
      if (method !== "PUT" || (agent && !usable(owner, agent))) return missing();
      if (typeof input.paused !== "boolean" || Object.keys(input).length !== 1) return deps.fail(400, "invalid_input", "Say whether it is paused.");
      if (input.paused) pausedFor(owner).add(agent);
      else pausedFor(owner).delete(agent);
      rulesChanged(owner);
      deps.emit("");
      return ok({ paused: input.paused });
    }
    if (sub === "activity") {
      const agent = id === "builtin" ? "" : id;
      const own = [...threads.values()].filter((thread) => (thread.agent_id ?? "") === agent);
      if (method !== "GET" || (agent && !usable(owner, agent) && !own.length && !deps.notes?.has(owner, agent))) return missing();
      const project = url.searchParams.get("project");
      if (project && !linkRef(project).name) return missing();
      for (const thread of own) refreshActions(owner, thread);
      const activity = activityOf(own, url.searchParams, linkRef);
      return activity ? ok(activity) : invalid();
    }
    const view = (agent: ThreadAgent): ThreadAgent => ({
      ...agent,
      ...(pausedFor(owner).has(agent.id) ? { paused: true } : {}),
      threads: [...threads.values()].filter((thread) => thread.agent_id === agent.id).length,
      projects: agent.projects.map((project) => linkRef(project.id))
        .sort((a, b) => Number(!a.name) - Number(!b.name) || (a.name ?? "").localeCompare(b.name ?? "")),
    });
    if (id === "links-notice" && method === "POST") {
      for (const agent of agents.values()) delete agent.links_notice;
      deps.emit("");
      return ok({ dismissed: true });
    }
    const builtin = () => ok({ ...builtinFor(owner), ...(pausedFor(owner).has("") ? { paused: true } : {}), ...(builtinChoiceOf.has(owner) ? { choice: builtinChoiceOf.get(owner) } : {}) });
    if (!id && method === "GET") {
      const lost = deps.notes?.lost(
        owner, (agent) => notesAgent(owner, agent).off, (agent) => [...threads.values()].find((thread) => thread.agent_id === agent)?.agent_name,
      );
      return ok({ agents: agentsOfPerson(owner).map(view), builtin: builtin().body, limit_defaults: LIMIT_DEFAULTS, lost_notes: lost ?? [] });
    }
    if (sub === "choices") {
      const agentId = id === "builtin" ? "" : id;
      const asked = url.searchParams.get("thread");
      const thread = asked ? threads.get(asked) : undefined;
      if (method !== "GET" || !deps.models || (agentId && !usable(owner, agentId)) || (asked && !thread)) return missing();
      if (thread && (thread.agent_id ?? "") !== agentId) return invalid();
      return ok(deps.models.choices(agentId, startOf(owner, agentId), thread && outcomeOf(owner, thread)));
    }
    const fields = sub === "level" ? ["autonomy", "limits", "instructions_version"] : id === "builtin" ? ["autonomy", "limits", "close_tasks", "close_issues", "push_branches", "pull_branches", "choice"]
      : ["name", "instructions", "project_ids", "autonomy", "limits", "close_tasks", "close_issues", "push_branches", "pull_branches", "shared", "choice"];
    const asked = input.project_ids;
    if (method !== "DELETE" && (Object.keys(input).some((key) => !fields.includes(key)) || (asked != null && !Array.isArray(asked)) || (input.shared != null && typeof input.shared !== "boolean") || [input.close_tasks, input.close_issues, input.push_branches, input.pull_branches].some((on) => on != null && typeof on !== "boolean"))) {
      return deps.fail(400, "invalid_json", `Only ${fields.join(", ")} are accepted.`);
    }
    if (input.autonomy !== undefined && !LEVELS.includes(input.autonomy)) return invalid();
    const autonomy = input.autonomy as AgentAutonomy | undefined;
    const closes = input.close_tasks as boolean | null | undefined;
    const closesIssues = input.close_issues as boolean | null | undefined;
    const pushes = input.push_branches as boolean | null | undefined;
    const pulls = input.pull_branches as boolean | null | undefined;
    const limits = readLimits(input.limits);
    if (limits === null) return invalid();
    if (sub === "level") {
      const agent = usable(owner, id);
      if (method !== "PUT" || !agent) return missing();
      if (!agent.owner) return invalid();
      if (input.instructions_version !== agent.instructions_version) {
        return deps.fail(409, "illegal_transition", "the instructions of this agent have changed: read them and choose again");
      }
      const before = choicesFor(owner).get(agent.id);
      choicesFor(owner).set(agent.id, {
        autonomy: autonomy ?? (agent.autopilot_ended ? "manage" : before?.autonomy),
        limits: limits ?? before?.limits, version: agent.instructions_version,
      });
      rulesChanged(owner);
      deps.emit("");
      return ok(view(usable(owner, id) ?? agent));
    }
    if (id === "builtin") {
      if (method !== "PATCH") return missing();
      if (!autonomy && !limits && closes == null && closesIssues == null && pushes == null && pulls == null && input.choice == null) return invalid();
      const { choice, refused } = askedChoice(input);
      if (refused) return refused;
      const before = builtinFor(owner);
      builtinOf.set(owner, { autonomy: autonomy ?? before.autonomy, limits: limits ?? before.limits, ...(closes ?? before.close_tasks ? { close_tasks: true } : {}), ...(closesIssues ?? before.close_issues ? { close_issues: true } : {}), ...(pushes ?? before.push_branches ? { push_branches: true } : {}), ...(pulls ?? before.pull_branches ? { pull_branches: true } : {}) });
      if (choice) builtinChoiceOf.set(owner, choice);
      else if (input.choice) builtinChoiceOf.delete(owner);
      rulesChanged(owner);
      deps.emit("");
      return builtin();
    }
    const name = typeof input.name === "string" ? input.name.trim().replace(/\s+/g, " ") : undefined;
    const instructions = typeof input.instructions === "string" ? input.instructions.trim() : undefined;
    const links = asked == null ? undefined : [...new Set((asked as unknown[]).map((project) => String(project).trim()))];
    const bad = (name !== undefined && (!name || [...name].length > 80)) || bytes(instructions ?? "") > 16384 ||
      Boolean(links && (links.length > 100 || links.includes("")));
    /** A project that was not linked yet must be open to the person now. */
    const refuseLinks = (current: readonly { id: string }[]): MockResponse | null => {
      for (const project of links ?? []) {
        if (current.some((linked) => linked.id === project)) continue;
        const ref = linkRef(project);
        if (ref.access === "no_access") return deps.fail(403, "project_forbidden", "You are not a member of this project.");
        if (ref.access === "missing") return missing();
        if (ref.access === "archived") return deps.fail(409, "project_archived", `project is archived: restore ${ref.name} in Work before linking it`);
      }
      return null;
    };
    const refuseSharing = (linked: number) =>
      input.shared && (!deps.people?.().length || !linked) ? deps.fail(400, "invalid_input", "Sharing needs user accounts and a linked project.") : null;
    const refs = (projects: string[]) => projects.map((project) => ({ id: project, access: "ok" as const }));
    if (!id && method === "POST") {
      if (!name || bad) return invalid();
      const { choice, refused: unusable } = askedChoice(input);
      const refused = refuseLinks([]) ?? refuseSharing(links?.length ?? 0) ?? unusable;
      if (refused) return refused;
      if (agents.size >= 50) return conflict();
      const agent: ThreadAgent = {
        id: newId, name, instructions: instructions ?? "", instructions_version: 1, autonomy: autonomy ?? "manage", limits: limits ?? {}, projects: refs(links ?? []),
        ...(input.shared ? { shared: true } : {}), ...(closes ? { close_tasks: true } : {}), ...(closesIssues ? { close_issues: true } : {}), ...(pushes ? { push_branches: true } : {}), ...(pulls ? { pull_branches: true } : {}), ...(choice ? { choice } : {}), threads: 0, created_at: now, updated_at: now,
      };
      agents.set(agent.id, agent);
      deps.emit("");
      return ok(view(agent), 201);
    }
    const agent = agents.get(id ?? "");
    if (!agent) return missing();
    if (method === "PATCH") {
      if (bad || (name === undefined && instructions === undefined && !links && !autonomy && !limits && closes == null && closesIssues == null && pushes == null && pulls == null && input.shared == null && input.choice == null)) return invalid();
      const { choice, refused: unusable } = askedChoice(input, agent.id);
      const refused = refuseLinks(agent.projects) ?? refuseSharing((links ?? agent.projects).length) ?? unusable;
      if (refused) return refused;
      if (instructions !== undefined && instructions !== agent.instructions) agent.instructions_version++;
      Object.assign(agent, { name: name ?? agent.name, instructions: instructions ?? agent.instructions, autonomy: autonomy ?? agent.autonomy, limits: limits ?? agent.limits, updated_at: now });
      rulesChanged(owner);
      if (input.choice != null) agent.choice = choice;
      if (links) agent.projects = refs(links);
      if (links?.length) delete agent.links_notice;
      if (input.shared != null) agent.shared = Boolean(input.shared);
      if (closes != null) agent.close_tasks = closes;
      if (!agent.close_tasks) delete agent.close_tasks;
      if (closesIssues != null) agent.close_issues = closesIssues;
      if (!agent.close_issues) delete agent.close_issues;
      if (pushes != null) agent.push_branches = pushes;
      if (!agent.push_branches) delete agent.push_branches;
      if (pulls != null) agent.pull_branches = pulls;
      if (!agent.pull_branches) delete agent.pull_branches;
      if (!agent.shared || !agent.projects.length) delete agent.shared;
      deps.emit("");
      return ok(view(agent));
    }
    if (method !== "DELETE") return missing();
    for (const thread of [...threads.values()]) if (thread.agent_id === agent.id) drop(owner, thread.id);
    agents.delete(agent.id);
    for (const paused of pausedOf.values()) paused.delete(agent.id);
    deps.notes?.dropAgent(agent.id);
    for (const group of groupsFor(owner)) group.agent_ids = group.agent_ids.filter((member) => member !== agent.id);
    deps.emit("");
    return ok({ id: agent.id, deleted: true });
  }

  /** /api/thread-agent-groups: the person's own groups of those. One that is
   *  out of reach stays in its group, unseen. */
  function routeAgentGroups(owner: string, method: MockMethod, url: URL, input: Record<string, unknown>): MockResponse {
    const groups = groupsFor(owner);
    const order = agentsOfPerson(owner).map((agent) => agent.id);
    // An agent stands in one group at most, the first that has it.
    const placed = new Set<string>();
    for (const group of groups) {
      group.agent_ids = group.agent_ids.filter((agent) => !placed.has(agent));
      for (const agent of group.agent_ids) placed.add(agent);
    }
    const shown = (group: ThreadAgentGroup) => ({ ...group, agent_ids: order.filter((agent) => group.agent_ids.includes(agent)) });
    /** Takes the members of one group out of the others. */
    const moveTo = (owning: ThreadAgentGroup) => {
      for (const group of groups) if (group !== owning) group.agent_ids = group.agent_ids.filter((agent) => !owning.agent_ids.includes(agent));
    };
    const id = url.pathname.split("/")[3];
    const now = deps.nowIso();
    if (!id && method === "GET") return ok({ groups: groups.map(shown) });
    const at = groups.findIndex((group) => group.id === id);
    if (id && at < 0) return missing();
    if (id && method === "DELETE") {
      groups.splice(at, 1);
      deps.emit("");
      return ok({ id, deleted: true });
    }
    const fields = ["name", "agent_ids", ...(id ? ["position"] : [])];
    if (Object.keys(input).some((key) => !fields.includes(key))) return deps.fail(400, "invalid_json", `Only ${fields.join(", ")} are accepted.`);
    const name = typeof input.name === "string" ? input.name.trim().replace(/\s+/g, " ") : undefined;
    const members = Array.isArray(input.agent_ids) ? input.agent_ids.map(String) : undefined;
    const position = typeof input.position === "number" ? input.position : undefined;
    if ((name !== undefined && (!name || [...name].length > 80)) || (position ?? 0) < 0) return invalid();
    if (members?.some((member) => !order.includes(member))) return missing();
    if (name && groups.some((group) => group.id !== id && group.name.toLowerCase() === name.toLowerCase())) {
      return deps.fail(409, "duplicate_name", `you already have a group named ${name}`);
    }
    const agentIds = members && order.filter((member) => members.includes(member));
    if (!id && method === "POST") {
      if (!name) return invalid();
      if (groups.length >= 50) return conflict();
      const group: ThreadAgentGroup = { id: deps.makeId("tgr"), name, agent_ids: agentIds ?? [], created_at: now, updated_at: now };
      groups.push(group);
      moveTo(group);
      deps.emit("");
      return ok(group, 201);
    }
    if (method !== "PATCH") return missing();
    if (name === undefined && !agentIds && position === undefined) return invalid();
    const group = groups[at];
    const hidden = group.agent_ids.filter((agent) => !order.includes(agent));
    Object.assign(group, { name: name ?? group.name, agent_ids: agentIds ? [...agentIds, ...hidden] : group.agent_ids, updated_at: now });
    moveTo(group);
    if (position !== undefined) groups.splice(position, 0, ...groups.splice(at, 1));
    deps.emit("");
    return ok(shown(group));
  }

  function drop(owner: string, id: string, withNotes = false) {
    for (const { actions = [] } of owners.get(owner)?.get(id)?.messages ?? []) {
      for (const action of actions) if (action.clone_job) deps.projectActions?.stop(action);
    }
    plans.drop(owners.get(owner)?.get(id));
    followUps.drop(owners.get(owner)?.get(id));
    owners.get(owner)?.delete(id);
    deps.notes?.dropThread(owner, id, withNotes);
    filed.delete(id);
    deps.files?.drop(owner, id);
    deps.reports?.drop(owner, id);
    deps.schedules?.drop(id);
    deps.emit(id);
  }

  function route(owner: string, method: MockMethod, url: URL, input: Record<string, unknown>): MockResponse {
    if (url.pathname.split("/")[2] === "thread-agents") return routeAgents(owner, method, url, input);
    if (url.pathname.split("/")[2] === "thread-agent-groups") return routeAgentGroups(owner, method, url, input);
    const threads = threadsFor(owner);
    const [, , , id, action, turn, extra] = url.pathname.split("/");
    const now = deps.nowIso();
    const title = typeof input.title === "string" ? input.title.trim() : "";
    if (!id && method === "GET") {
      const archived = url.searchParams.get("archived");
      if (archived && archived !== "true" && archived !== "false") return invalid();
      const q = fold(url.searchParams.get("q")?.trim() ?? "");
      const matches = [...threads.values()]
        .filter((t) => t.archived === (archived === "true"))
        .filter((t) => fold(t.title).includes(q) || t.messages.some((m) => fold(m.content).includes(q)));
      const active = [...threads.values()].filter((t) => !t.archived);
      const list = states.list(matches.map((t) => stated(owner, t)), active.map((t) => stated(owner, t)), url.searchParams);
      return "status" in list ? list : ok(list);
    }
    if (!id && method === "POST") {
      if (!title || bytes(title) > 512) return invalid();
      const agentId = typeof input.agent_id === "string" ? input.agent_id : "";
      const agent = usable(owner, agentId);
      if (agentId && !agent) return missing();
      // The first chat counts as having seen the instructions.
      if (agent?.owner && !choicesFor(owner).has(agent.id)) choicesFor(owner).set(agent.id, { version: agent.instructions_version });
      // It starts with the agent's projects attached: an only one as it is,
      // of several those the person can open, none when a thread holds fewer.
      const links = agent?.projects ?? [];
      const open = links.length === 1 ? links : links.filter((project) => linkRef(project.id).access === "ok");
      const thread: AgentThreadView = {
        id: deps.makeId("thr"), title, archived: false, research: false, last_activity_at: now,
        ...(agent ? { agent_id: agent.id } : {}), ...(agent?.owner ? { agent_name: agent.name } : {}), created_at: now, updated_at: now, messages: [],
        ...(open.length && open.length <= (deps.sources?.max ?? 0) ? {
          sources: { projects: open.map(({ id }) => ({ id, access: "ok" })), range: { preset: "last_7_days", timezone: deps.zone?.() ?? "UTC" } },
        } : {}),
      };
      threads.set(thread.id, thread);
      deps.emit(thread.id);
      return ok(stated(owner, thread), 201);
    }
    const withAgent = threads.get(id)?.agent_id;
    if (withAgent && !usable(owner, withAgent) && !readOnlyAllows(method, action, extra, input)) {
      return deps.fail(403, "agent_unavailable", "This thread is read-only: its agent is not available to you.");
    }
    if (action === "actions" && method === "POST" && turn && extra === "undo") return undo(owner, threads.get(id), turn);
    if (action === "actions" && method === "POST" && turn && !extra) return decide(owner, threads.get(id), turn, input);
    if (action === "proposals" && method === "POST" && !turn) return fileProposals(owner, threads, id, input);
    if (action === "proposals" && method === "GET" && !turn) return listProposals(owner, threads, id);
    const thread = threads.get(id);
    if (thread && action === "files" && deps.files) {
      const { response, changed } = deps.files.route(owner, id, thread.archived, method, url, input);
      if (changed) {
        thread.updated_at = now;
        deps.emit(id);
      }
      return response;
    }
    if (thread && action === "reports" && deps.reports) {
      const outcome = outcomeOf(owner, thread);
      // Writing or refining one asks the model, as a turn does.
      const refused = method === "POST" && (!turn || extra === "job") ? refuseChoice(outcome) : null;
      return refused ?? deps.reports.route(owner, thread, method, turn || undefined, extra || undefined, url, input, outcome.run);
    }
    if (id === "schedules" && !action && method === "GET" && deps.schedules) return deps.schedules.all(threads.values());
    if (thread && action === "schedules" && deps.schedules) {
      return deps.schedules.route(threads, thread, method, turn || undefined, extra || undefined, input, (schedule) =>
        runSchedule(owner, thread, schedule));
    }
    if (thread && action === "plans" && turn) return plans.route(owner, thread, method, turn, extra || undefined, input);
    if (!thread || extra) return missing();
    const changed = (message?: AgentMessage) => {
      thread.updated_at = now;
      deps.emit(id);
      return ok(message ?? stated(owner, thread));
    };
    if (action === "sources" && !turn && deps.sources) {
      if (method !== "PUT") return missing();
      const picked = deps.sources.select(input);
      if ("error" in picked) return picked.error;
      if (picked.stored?.projects.some((project) => !allows(owner, thread, project.id))) return refuseBound();
      if (thread.archived) return conflict();
      if (JSON.stringify(picked.stored) !== JSON.stringify(thread.sources)) {
        thread.sources = picked.stored;
        thread.updated_at = now;
        deps.emit(id);
      }
      return ok(deps.sources.describe(thread, (project) => allows(owner, thread, project)).sources ?? { projects: [], range: { preset: "", timezone: "" } });
    }
    if (!action) {
      if (method === "GET") {
        refreshActions(owner, thread);
        const made = deps.notes?.made(owner, id);
        const view = { ...marked(owner, thread), ...stated(owner, thread), messages: readable(owner, thread), ...(made ? { notes_made: made } : {}) };
        return ok(deps.sources ? deps.sources.describe(view, (project) => allows(owner, thread, project)) : view);
      }
      if (method === "DELETE") {
        drop(owner, id, url.searchParams.get("notes") === "true");
        return ok({ id, deleted: true });
      }
      if (method !== "PATCH") return missing();
      const { archived, research } = input;
      if (input.title == null && archived == null && research == null && input.choice == null) return invalid();
      if (input.title != null && (!title || bytes(title) > 512)) return invalid();
      if (archived != null && typeof archived !== "boolean") return invalid();
      if (research != null && typeof research !== "boolean") return invalid();
      const { choice, refused } = askedChoice(input, thread.agent_id);
      if (refused) return refused;
      const patch = {
        choice: input.choice == null ? thread.choice : choice,
        title: title || thread.title, archived: archived ?? thread.archived,
        research: research ?? thread.research,
      };
      if (thread.title === patch.title && thread.archived === patch.archived &&
          thread.research === patch.research && sameChoice(thread.choice, patch.choice)) return ok(stated(owner, thread));
      Object.assign(thread, patch);
      return changed();
    }

    if (action === "handled" && method === "POST" && !turn) {
      const refused = states.handle(thread, Boolean(marked(owner, thread).agent_off), input.handle);
      if (refused) return refused;
      deps.emit(id);
      return ok(stated(owner, thread));
    }

    if ((action === "read" || action === "unread") && method === "POST" && !turn) {
      const result = action === "read" ? states.read(thread, input.seq, input.opened) : states.markUnread(thread);
      if (typeof result !== "boolean") return result;
      if (result) deps.emit(id);
      return ok(stated(owner, thread));
    }

    const { client_id, content, state, continue_turn: from } = input;
    const messages = thread.messages;
    if (method === "POST" && action === "messages" && !turn) {
      if (typeof client_id !== "string" || !client_id.trim() || bytes(client_id) > 128 ||
          typeof content !== "string" || !content.trim() || bytes(content) > 32768 ||
          (from != null && (!Number.isInteger(from) || Number(from) < 0))) return invalid();
      const prior = messages.find((m) => m.client_id === client_id);
      if (prior) return prior.content === content ? ok(prior) : conflict();
      if (thread.archived || messages.at(-1)?.state === "pending") return conflict();
      const stopped = from ? messages.find((m) => m.stopped && m.turn === from) : undefined;
      if (from && !stopped) return conflict();
      const { run, ...outcome } = outcomeOf(owner, thread);
      const refused = deps.refuse?.() ?? refuseChoice(outcome);
      if (refused) return refused;
      const resumed = stopped && messages[stopped.turn - 1];
      if (resumed) resumed.continued = true;
      const seq = messages.length + 1;
      const message: AgentMessage = { seq, turn: seq, role: "user", client_id, content, state: "pending", created_at: now, ...(run ? { run } : {}) };
      // Work sources are read at send time; the demo agent answers from them.
      const used = deps.sources?.assemble(thread.sources, (project) => allows(owner, thread, project));
      if (used) message.sources = used;
      sendNotes(owner, thread, message);
      const rest = resumed && unsaid.get(resumed);
      const git = deps.readGit?.(content, actingProject(owner, thread)?.id);
      const plan: MockReplyPlan | undefined = rest ? { text: rest }
        : git ? { text: git }
        : used && deps.sources ? { text: deps.sources.reply(used) }
          : deps.compose?.(content, messages.slice(), id, thread.research, run);
      messages.push(message);
      states.wrote(thread);
      followUps.asked(thread);
      if (plan) {
        play(owner, thread, message, planOn(run, plan));
        return changed(message);
      }
      const live = () => owners.get(owner)?.get(id) === thread && message.state === "pending";
      setTimeout(() => {
        if (!live()) return;
        message.draft = "You said";
        deps.emit(id);
        setTimeout(() => {
          if (!live()) return;
          delete message.draft;
          message.state = "completed";
          thread.updated_at = deps.nowIso();
          messages.push({ seq: seq + 1, turn: seq, content: "You said “" + content + "”", role: "assistant", created_at: thread.updated_at });
          deps.emit(id);
        }, 150);
      }, 50);
      return changed(message);
    }
    if (method !== "PUT" || action !== "turns") return missing();
    if (!/^\d+$/.test(turn) || Number(turn) < 1) return invalid();
    if (state !== "cancelled" || (content != null && content !== "")) return invalid();
    const opener = messages[Number(turn) - 1];
    if (opener?.role !== "user") return missing();
    if (opener.state === state) return ok(opener);
    if (opener.state !== "pending") return conflict();
    const draft = opener.draft ?? "";
    delete opener.draft;
    if (opener.research) {
      const { phase: _phase, pages, ...kept } = opener.research;
      opener.research = { ...kept, pages: pages?.filter((page) => page.state !== "reading") };
    }
    opener.state = state;
    if (draft.trim()) {
      messages.push({ seq: opener.seq + 1, turn: opener.seq, role: "assistant", content: draft, stopped: true, created_at: now });
      unsaid.set(opener, (unsaid.get(opener) ?? "").slice(draft.length));
    }
    return changed(opener);
  }

  /** Streams a reply into a pending turn, then settles it. settle may turn the text into the answer to keep. */
  function play(
    owner: string,
    thread: AgentThreadView,
    message: AgentMessage,
    plan: MockReplyPlan,
    settle: (text: string) => { reply: string } | { failure: string } = (text) => ({ reply: text }),
    ended?: () => void,
  ) {
    const id = thread.id;
    const planned = plan.actions?.find(isPlanAction);
    const cannot = planned && plans.refusal(thread, planned);
    if (cannot) plan = { ...plan, actions: undefined, text: cannot };
    const checked = plan.actions?.find(isCheckAction);
    const refusedCheck = checked && deps.checkActions?.refusal(checked);
    if (refusedCheck) plan = { ...plan, actions: undefined, text: `I could not do that: ${refusedCheck}.` };
    // A new project needs no linked one, and a note none at all.
    const needsProject = ({ name, input }: { name: string; input: object }) => name !== "create_project" && name !== "save_note" && !SETTINGS_ACTION.test(name) && !isSensitiveAction({ name }) && !isAccessAction({ name }) && !("new_project" in input);
    if (plan.actions?.some(needsProject) && !actingProject(owner, thread)) {
      plan = { ...plan, actions: undefined, text: "I am not linked to a project that is open to you, so I cannot change anything there. Link one in my settings." };
    }
    const moved = plan.actions?.find(isCheckoutAction);
    const nothing = moved && deps.checkoutActions?.facts(moved, actingProject(owner, thread)?.id ?? "").nothing;
    if (nothing) plan = { ...plan, actions: undefined, text: nothing };
    const automated = plan.actions?.find(isAutomationAction);
    const kept = automated && deps.automationActions?.facts(automated, actingProject(owner, thread)?.id ?? "");
    if (kept?.nothing || kept?.refused) plan = { ...plan, actions: undefined, text: kept.nothing ?? `I could not do that: ${kept.refused}.` };
    const isPaused = () => rulesFor(owner, thread.agent_id).paused;
    if (plan.actions?.length && isPaused()) {
      plan = { ...plan, actions: undefined, text: "You paused me, so I changed nothing in Work. Resume me when you want me to do this, or ask me about it and I answer." };
    }
    const live = () => owners.get(owner)?.get(id) === thread && message.state === "pending";
    const end = (failure?: string) => {
      delete message.draft;
      message.state = failure ? "failed" : "completed";
      if (failure) message.failure = failure;
      states.touch(thread, failure ? message : undefined);
      if (message.run && !failure) message.run = { ...message.run, model: message.run.model ?? DEFAULT_MODEL };
      if (message.run && failure === "usage_exhausted") {
        message.run = { ...message.run, resets_at: deps.models?.accountOf(message.run)?.room(message.run.model).resets_at ?? new Date(Date.parse(deps.nowIso()) + 82 * 60_000).toISOString() };
      }
      if (message.run && failure === "platform_budget_reached") {
        message.run = { ...message.run, resets_at: new Date(new Date(deps.nowIso()).setUTCHours(24, 0, 0, 0)).toISOString() };
      }
      thread.updated_at = deps.nowIso();
    };
    unsaid.set(message, plan.text);
    const parts = chunks(plan.text);
    let shown = 0;
    const step = () => {
      if (!live()) return;
      if (plan.failure && shown >= (plan.failAfter ?? 0)) {
        end(plan.failure);
        deps.emit(id);
        ended?.();
        return;
      }
      if (shown < parts.length) {
        message.draft = parts.slice(0, ++shown).join("");
        deps.emit(id);
        setTimeout(step, plan.chunkMs ?? 90);
        return;
      }
      // A pause also holds for a turn that runs already.
      if (plan.actions?.length && isPaused()) {
        plan = { ...plan, actions: undefined, text: `${plan.text}\n\nYou paused me before I was done, so nothing in Work changed.` };
      }
      const kept = settle(plan.text);
      if ("failure" in kept) {
        end(kept.failure);
      } else {
        end();
        const words = plan.text.split(/\s+/).length;
        message.usage = {
          model: message.run?.model ?? "claude-demo", input_tokens: 900 + message.content.length, output_tokens: Math.round(words * 1.4),
          reasoning_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0,
        };
        thread.messages.push({ seq: message.seq + 1, turn: message.seq, content: kept.reply, role: "assistant", created_at: thread.updated_at });
        if (plan.readsTask) readTasks.add(thread);
        for (const action of plan.actions ?? []) {
          if (isPlanAction(action)) plans.act(thread, message, action, actingProject(owner, thread), restsOn(thread, message));
          else if (action.name === "create_project") actProject(owner, thread, message, action.input);
          else if (isTaskAction(action)) actTask(owner, thread, message, action);
          else if (isCheckAction(action)) actCheck(owner, thread, message, action);
          else if (isBakeOffAction(action)) actBakeOff(owner, thread, message, action);
          else if (isSensitiveAction(action)) {
            const card = deps.sensitive?.propose(action, deps.makeId("act"), message.seq, restsOn(thread, message));
            if (card) (message.actions ??= []).push(card);
          } else if (isAccessAction(action)) {
            const card = accessFor(owner)?.propose(action, thread.agent_id ?? "builtin", deps.makeId("act"), message.seq, restsOn(thread, message));
            if (card) (message.actions ??= []).push(card);
          } else if (SETTINGS_ACTION.test(action.name)) actSettings(message, action as MockSettingsAction);
          else if (isCheckoutAction(action)) actCheckout(owner, thread, message, action);
          else if (isAutomationAction(action)) actAutomation(owner, thread, message, action);
          else if (action.name === "save_note") actNote(owner, thread, message, action as MockNoteAction);
          else if (LIBRARY_ACTION.test(action.name)) actLibrary(owner, thread, message, action as MockLibraryAction);
          else act(owner, thread, message, action as MockAction);
        }
      }
      deps.emit(id);
      ended?.();
    };
    const found = plan.research;
    if (!found) {
      setTimeout(step, plan.delayMs ?? 500);
      return;
    }
    const phase = (next: TurnResearch, then: () => void) => {
      if (!live()) return;
      message.research = next;
      deps.emit(id);
      setTimeout(then, plan.delayMs ?? 1200);
    };
    const reading = (found.pages ?? []).map(({ url }) => ({ url, state: "reading" as const }));
    message.research = { phase: "searching" };
    setTimeout(() =>
      phase({ phase: "searching", queries: found.queries }, () =>
        phase({ phase: "reading", queries: found.queries, pages: reading }, () =>
          phase(found, step))), 100);
  }

  /** Where the thread's agent acts: its first linked project that is open, the
   *  demo's own for the built-in Agent, nowhere without a link. */
  function actingProject(owner: string, thread: AgentThreadView) {
    const own = thread.agent_id ? usable(owner, thread.agent_id)?.projects ?? [] : [{ id: deps.actsIn?.() ?? "" }];
    return own.map(({ id }) => deps.proposals.project(id)).find((project) => project && !project.archived && deps.proposals.readable(project.id));
  }

  const byAgent = (owner: string, thread: AgentThreadView): AgentBy =>
    ({ agent: usable(owner, thread.agent_id)?.name ?? "General agent", actor: deps.actor?.() });

  /** Threads in which a reply read what a task's agent wrote. */
  const readTasks = new WeakSet<AgentThreadView>();

  /** What a reply rests on that makes every change wait, whatever the level. */
  const restsOn = (thread: AgentThreadView, message: AgentMessage) =>
    message.research ? "untrusted" : readTasks.has(thread) ? "task_output" : undefined;

  /** Does one action of a reply, or leaves it waiting as what the reply rests on, the agent's level or a tracker asks. */
  function act(owner: string, thread: AgentThreadView, message: AgentMessage, { name, input: asked }: MockAction) {
    const agent = usable(owner, thread.agent_id);
    const project = actingProject(owner, thread);
    if (!project || !deps.issueActions) return;
    const now = deps.nowIso();
    const input = { project_id: project.id, ...asked };
    const { tracker, now: values, refs, ...about } = deps.issueActions.describe({ name, input }, project.id);
    const { level, closesIssues } = rulesFor(owner, agent?.id);
    const closing = name === "close_issue";
    // Giving up accepted work and opening closed work again wait at every level.
    const always = name === "cancel_issue" ? "cancelling" : name === "reopen_issue" ? "reopening" : undefined;
    const refused = closing ? deps.issueActions.blocked(input, project.id) : null;
    const rests = restsOn(thread, message);
    // Text of tasks is no reason to wait for one that may close: judging is what it reads them for.
    const approval = closing
      ? rests === "untrusted" ? rests : closesIssues && deps.issueActions.delivered(input, project.id) ? undefined : "closing"
      : rests === "untrusted" ? rests : always ?? rests ?? (level === "ask" ? "ask_first" : level === "manage" && tracker ? "external" : undefined);
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name, input, ...about,
      ...(approval ? { approval, tracker, now: values, refs } : {}), state: "waiting", created_at: now, updated_at: now,
      project: { id: project.id, name: project.name, access: project.archived ? "archived" : "ok" },
    };
    (message.actions ??= []).push(action);
    if (refused) delete action.approval;
    else if (approval) return;
    const failed = refused ?? carryOut(owner, thread, action);
    if (failed) Object.assign(action, { state: "failed", error: (failed.body as { error?: { message?: string } }).error?.message });
  }

  /** Makes the action's change; the refusal when it cannot. */
  function carryOut(owner: string, thread: AgentThreadView, action: AgentAction): MockResponse | null {
    const project = action.project?.id ?? "";
    const refused = deps.proposals.access(project) ?? deps.proposals.target(project);
    if (refused || !deps.issueActions) return refused;
    const answer = deps.issueActions.carryOut(byAgent(owner, thread), action, project);
    if (answer.status >= 300) return answer;
    const issue = answer.body as IssueRef;
    if (action.name === "create_issue") {
      const { title, description } = action.input as { title: string; description?: string };
      const keys = filed.get(thread.id) ?? new Map();
      filed.set(thread.id, keys);
      keys.set(`action:${action.id}`, {
        digest: "", textHash: deps.proposals.textHash?.(title, description ?? ""), projectId: project, issueId: issue.id, at: deps.nowIso(),
      });
    }
    conclude(action, { state: "done", issue });
    return null;
  }

  /** Starts or steers a task as a reply asks, or leaves it waiting as what the reply rests on, the level or a limit asks. */
  function actTask(owner: string, thread: AgentThreadView, message: AgentMessage, asked: MockTaskAction) {
    const project = actingProject(owner, thread);
    const does = deps.taskActions;
    if (!project || !does) return;
    const { level, limits, closes, pushes } = rulesFor(owner, thread.agent_id);
    const refused = does.refuse(asked, project.id);
    const rests = restsOn(thread, message);
    const closing = asked.name === "close_task", pushing = asked.name === "push_task";
    const asks = closing && does.mayClose(asked.input.task_id, closes, rests, actionsOf(owner, thread.agent_id)) ? {}
      : pushing && does.mayPush(asked.input.task_id, pushes, actionsOf(owner, thread.agent_id)) ? (level === "ask" ? { approval: "ask_first" } : {})
      : does.approval(asked, project.id, level, limits, does.count(actionsOf(owner, thread.agent_id), asked.input.task_id));
    // An answer has read its question: that alone is no reason to wait. Nor is it for closing and pushing, which have their own.
    const answers = (asked.name === "answer_task" || closing || (pushing && asks.approval !== "ask_first")) && rests === "task_output";
    const approval = (answers ? undefined : rests) ?? asks.approval;
    const now = deps.nowIso();
    const about = does.describe(asked, project);
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name: asked.name, input: { project_id: project.id, ...asked.input }, ...about,
      ...asks, ...(approval ? { approval } : {}), state: "waiting", created_at: now, updated_at: now,
      project: { id: project.id, name: project.name, access: "ok" },
    };
    // As on the server, a refusal is for the agent to read: it leaves no card.
    // Only that a task was not marked done, or its branch not pushed, is on record.
    if (refused && (closing || pushing)) {
      delete action.approval;
      (message.actions ??= []).push(Object.assign(action, { state: "failed", error: (refused.body as { error?: { message?: string } }).error?.message }));
    }
    if (refused) return;
    if (asked.name === "finish_task" && !does.mayFinish(asked.input.task_id, level, rests, actionsOf(owner, thread.agent_id))) return;
    (message.actions ??= []).push(action);
    if (!approval) startTask(owner, thread, action);
  }

  /** What an agent did for a person, over all their threads with it. */
  const actionsOf = (owner: string, agent: string | undefined): AgentAction[] =>
    [...threadsFor(owner).values()].filter((thread) => thread.agent_id === agent).flatMap(({ messages }) => messages.flatMap(({ actions }) => actions ?? []));

  function startTask(owner: string, thread: AgentThreadView, action: AgentAction): MockResponse | null {
    // Accepting a card about what is kept free takes that off, this once.
    const keep = action.limit === "kept_free" ? 0 : rulesFor(owner, thread.agent_id).limits.kept_free_percent;
    return deps.taskActions?.carryOut(byAgent(owner, thread), action, action.project?.id ?? "", keep, () => {
      if (action.name === "finish_task" && action.state === "done") closePlanIssue(owner, thread, action);
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
    }) ?? null;
  }

  /** Closes the issue of a task that the agent just finished, when that is a step of an approved plan. */
  function closePlanIssue(owner: string, thread: AgentThreadView, { project, tasks }: AgentAction) {
    const { level, paused } = rulesFor(owner, thread.agent_id);
    const task = tasks?.[0]?.id;
    const issue = task && deps.taskActions?.issueOf(task);
    if (!issue || !project || level !== "autopilot" || paused || !plans.isStep(owner, thread.agent_id, project.id, issue)) return;
    deps.issueActions?.closeStep(byAgent(owner, thread), issue, project.id, task);
  }

  /** Runs checks, or saves a check or rubric, as a reply asks; a check always waits for the person. */
  function actCheck(owner: string, thread: AgentThreadView, message: AgentMessage, asked: MockCheckAction) {
    const project = actingProject(owner, thread);
    if (!project || !deps.checkActions || deps.checkActions.refuse(asked)) return;
    const approval = deps.checkActions.approval(asked, rulesFor(owner, thread.agent_id).level, restsOn(thread, message));
    const now = deps.nowIso();
    const { input, ...about } = deps.checkActions.describe(asked);
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name: asked.name, input: { project_id: project.id, ...input }, ...about,
      ...(approval ? { approval } : {}), state: "waiting", created_at: now, updated_at: now,
      project: { id: project.id, name: project.name, access: "ok" },
    };
    (message.actions ??= []).push(action);
    if (approval) return;
    const refused = doCheck(owner, thread, action);
    if (refused) Object.assign(action, { state: "failed", error: (refused.body as { error?: { message?: string } }).error?.message });
  }

  const doCheck = (owner: string, thread: AgentThreadView, action: AgentAction) =>
    deps.checkActions?.carryOut(action, action.project?.id ?? "", () => followUps.checksEnded(owner, thread, String(action.input.task_id))) ?? null;

  /** Creates a bake-off, or recommends what to keep, as a reply asks. */
  function actBakeOff(owner: string, thread: AgentThreadView, message: AgentMessage, asked: MockBakeOffAction) {
    const project = actingProject(owner, thread);
    if (!project || !deps.bakeOffActions) return;
    const approval = deps.bakeOffActions.approval(asked, rulesFor(owner, thread.agent_id).level, restsOn(thread, message));
    const now = deps.nowIso();
    const { input, ...about } = deps.bakeOffActions.describe(asked);
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name: asked.name, input: { project_id: project.id, ...input }, ...about,
      ...(approval ? { approval } : {}), state: "waiting", created_at: now, updated_at: now,
      project: { id: project.id, name: project.name, access: "ok" },
    };
    (message.actions ??= []).push(action);
    if (approval) return;
    const refused = doBakeOff(thread, action);
    if (refused) Object.assign(action, { state: "failed", error: (refused.body as { error?: { message?: string } }).error?.message });
  }

  const doBakeOff = (thread: AgentThreadView, action: AgentAction) =>
    deps.bakeOffActions?.carryOut(action, action.project?.id ?? "", deps.nowIso, () => deps.emit(thread.id)) ?? null;

  /** Pulls, switches or cleans up as a reply asks. A refusal is on record, as on the server. */
  function actCheckout(owner: string, thread: AgentThreadView, message: AgentMessage, asked: MockCheckoutAction) {
    const project = actingProject(owner, thread);
    const does = deps.checkoutActions;
    if (!project || !does) return;
    const { refused } = does.facts(asked, project.id);
    const approval = refused ? undefined : does.approval(asked, rulesFor(owner, thread.agent_id).pulls, restsOn(thread, message));
    const now = deps.nowIso();
    const { input, title } = does.describe(asked, project.id);
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name: asked.name, input: { project_id: project.id, ...input }, title,
      ...(approval ? { approval } : {}), ...(refused ? { state: "failed", error: refused } : { state: "waiting" }), created_at: now, updated_at: now,
      project: { id: project.id, name: project.name, access: "ok" },
    };
    (message.actions ??= []).push(action);
    if (!approval && !refused) does.carryOut(action, project.id);
  }

  /** Creates, changes, runs, pauses or resumes a schedule or trigger, or leaves it waiting. */
  function actAutomation(owner: string, thread: AgentThreadView, message: AgentMessage, asked: MockAutomationAction) {
    const project = actingProject(owner, thread);
    const does = deps.automationActions;
    if (!project || !does) return;
    const { level, limits } = rulesFor(owner, thread.agent_id);
    const runs = asked.name === "run_automation";
    const limit = runs && deps.taskActions ? limitReached(limits, deps.taskActions.count(actionsOf(owner, thread.agent_id)), true) : undefined;
    const approval = does.approval(asked, level, restsOn(thread, message), limit);
    const now = deps.nowIso();
    const about = does.describe(asked, project.id);
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name: asked.name, ...about, input: { project_id: project.id, ...about.input },
      ...(approval ? { approval } : {}), ...(limit ? { limit } : {}), state: "waiting", created_at: now, updated_at: now,
      project: { id: project.id, name: project.name, access: "ok" },
    };
    (message.actions ??= []).push(action);
    if (approval) return;
    const refused = does.carryOut(action, project.id);
    if (refused) Object.assign(action, { state: "failed", error: (refused.body as { error?: { message?: string } }).error?.message });
  }

  /** Who started a task, for the person whose thread it was. */
  function startedBy(owner: string, task: string): TaskStarter | undefined {
    for (const thread of threadsFor(owner).values()) {
      const starts = thread.messages.flatMap(({ actions }) => actions ?? []).filter(({ name, state }) => /^(start_|ask_code$|run_automation$)/.test(name) && state === "done");
      if (!starts.some(({ tasks }) => tasks?.[0]?.id === task)) continue;
      const agent = usable(owner, thread.agent_id)?.name ?? thread.agent_name;
      return { ...(agent ? { agent } : {}), thread_id: thread.id };
    }
    return undefined;
  }

  /** Creates the project a reply came with, or leaves it waiting: below Autopilot a new one always does. */
  function actProject(owner: string, thread: AgentThreadView, message: AgentMessage, input: MockProjectInput) {
    const agent = usable(owner, thread.agent_id);
    const level = agent?.autonomy ?? builtinFor(owner).autonomy;
    const approval = restsOn(thread, message) ?? deps.projectActions?.approval(level);
    const now = deps.nowIso();
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name: "create_project", title: input.name, input: { ...input, ...(agent?.owner ? { unlinked: true } : {}) },
      ...(approval ? { approval } : {}), state: "waiting", created_at: now, updated_at: now,
    };
    (message.actions ??= []).push(action);
    if (approval) return;
    const refused = startProject(owner, thread, action);
    if (refused) Object.assign(action, { state: "failed", error: (refused.body as { error?: { message?: string } }).error?.message });
  }

  function startProject(owner: string, thread: AgentThreadView, action: AgentAction, ended?: () => void): MockResponse | null {
    if (!deps.projectActions) return missing();
    return deps.projectActions.carryOut(action, (id) => {
      const agent = agentsFor(owner).get(thread.agent_id ?? ""); // only the person's own
      if (agent) {
        agent.projects.push(linkRef(id));
        deps.emit(""); // the list of agents changed
      }
      return linkRef(id);
    }, ended ?? (() => {
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
    }));
  }

  /** Leaves a library change waiting: no level of the agent makes one. */
  function actLibrary(owner: string, thread: AgentThreadView, message: AgentMessage, asked: MockLibraryAction) {
    const project = actingProject(owner, thread);
    if (!deps.library || !project) return;
    const { title, input, now } = deps.library.asked(asked);
    const at = deps.nowIso();
    (message.actions ??= []).push({
      id: deps.makeId("act"), turn: message.seq, name: asked.name, title, input: { project_id: project.id, ...input }, ...(now ? { now } : {}),
      project: linkRef(project.id), approval: restsOn(thread, message) === "untrusted" ? "untrusted" : "library", state: "waiting", created_at: at, updated_at: at,
    });
  }

  /** A settings change waits at every level, with each value as it is now. */
  function actSettings(message: AgentMessage, { name, input }: MockSettingsAction) {
    if (!deps.settings) return;
    const project = input.project_id ?? "";
    const now = deps.nowIso();
    const title = project ? deps.settings.name(project) : "";
    (message.actions ??= []).push({
      id: deps.makeId("act"), turn: message.seq, name, title, approval: "setting", state: "waiting", created_at: now, updated_at: now,
      input: { ...input, changes: input.changes.map(({ field, to }) => ({ field, from: deps.settings!.read(project, field), to })) },
      ...(project ? { project: { id: project, name: title, access: "ok" as const } } : {}),
    });
  }

  /** Accepting it: a value that moved since keeps the card waiting with the values of now. */
  function changeSettings(action: AgentAction): MockResponse | null {
    if (!deps.settings) return missing();
    const project = typeof action.input.project_id === "string" ? action.input.project_id : "";
    const changes = action.input.changes as { field: string; from: unknown; to: unknown }[];
    const current = changes.map((change) => ({ ...change, from: deps.settings!.read(project, change.field) }));
    if (current.some(({ from, to }, i) => from !== changes[i].from && from !== to)) {
      const error = "a value changed after this was proposed; check the values of now and accept again";
      Object.assign(action, { input: { ...action.input, changes: current }, error, updated_at: deps.nowIso() });
      return null;
    }
    for (const { field, to } of changes) deps.settings.write(project, field, to);
    conclude(action, { state: "done" });
    delete action.error;
    return null;
  }

  /** Saves the note a reply came with, or leaves it waiting as the server does. */
  function actNote(owner: string, thread: AgentThreadView, message: AgentMessage, { input: { text }, about }: MockNoteAction) {
    if (!deps.notes) return;
    const level = usable(owner, thread.agent_id)?.autonomy ?? builtinFor(owner).autonomy;
    const approval = restsOn(thread, message) ?? (level === "ask" ? "ask_first" : undefined);
    const project = about && actingProject(owner, thread);
    const now = deps.nowIso();
    const action: AgentAction = {
      id: deps.makeId("act"), turn: message.seq, name: "save_note", title: "Note", input: { text, ...(project ? { project_id: project.id } : {}) },
      ...(project ? { project: linkRef(project.id) } : {}), ...(approval ? { approval } : {}), state: "waiting", created_at: now, updated_at: now,
    };
    (message.actions ??= []).push(action);
    if (approval) return;
    const refused = saveNote(owner, thread, action);
    if (refused) Object.assign(action, { state: "failed", error: (refused.body as { error?: { message?: string } }).error?.message });
  }

  function saveNote(owner: string, thread: AgentThreadView, action: AgentAction): MockResponse | null {
    if (!deps.notes) return missing();
    const refused = deps.notes.save(owner, thread.agent_id ?? "", thread.id, action);
    // The text lives in the note alone, so deleting that leaves none here.
    if (!refused) conclude(action, { state: "done", input: {} });
    return refused;
  }

  function sendNotes(owner: string, thread: AgentThreadView, message: AgentMessage) {
    const notes = deps.notes?.used(owner, notesAgent(owner, thread.agent_id ?? ""));
    if (notes) message.notes = notes;
  }

  /** An action shows its issue, its tasks or its note as they are now. */
  function refreshActions(owner: string, thread: AgentThreadView) {
    for (const action of thread.messages.flatMap((message) => message.actions ?? [])) {
      if (action.issue) action.issue = deps.proposals.ref(action.issue.id);
      deps.taskActions?.nameOptions(action);
      const runs = deps.automationActions?.nextRuns(action, action.project?.id ?? "");
      if (runs) action.next_runs = runs;
      else delete action.next_runs;
      delete action.can_undo;
      if (action.issue && linkRef(action.project?.id ?? "").access === "ok" && deps.issueActions?.canUndo(action)) action.can_undo = true;
      if (action.tasks) action.tasks = action.tasks.map(({ id }) => deps.taskActions?.ref(id)).filter((task) => task !== undefined);
      if (action.name !== "save_note" || action.state !== "done") continue;
      action.note = deps.notes?.saved(owner, action.id);
      if (!action.note) delete action.note;
    }
  }

  /** The messages as their reader may see them: nothing about a task whose project they lost. */
  function readable(owner: string, thread: AgentThreadView): AgentMessage[] {
    const { messages } = thread;
    const shown = new Set<string>();
    const reach = (action: AgentAction): AgentAction => {
      const project = action.project && (isTaskAction(action) || isCheckAction(action) || isCheckoutAction(action) || isAutomationAction(action) || isBakeOffAction(action)) ? linkRef(action.project.id) : action.project;
      if (project && !project.name && (isCheckAction(action) || isCheckoutAction(action) || isAutomationAction(action)) && !action.tasks?.length) return { ...action, project, title: "", input: {}, error: undefined, next_runs: undefined };
      if (!project || project.name || !action.tasks?.length) {
        for (const { id } of action.tasks ?? []) shown.add(id);
        return project ? { ...action, project } : action;
      }
      const { tasks: _tasks, issue: _issue, error: _error, ...kept } = action;
      return { ...kept, project, title: "", input: {} };
    };
    const views = plans.describeAll(owner, thread, messages.map((message) => (message.actions ? { ...message, actions: message.actions.map(reach) } : message)));
    return describeAdvice(views, (task) => deps.openRequest?.(task)).map((message) => (message.follow_up ? { ...message, follow_up: followUps.describe(message.follow_up, shown) } : message));
  }

  /** What a card said about the moment it waited goes with the wait. */
  function conclude(action: AgentAction, became: Partial<AgentAction>) {
    for (const key of ["tracker", "now", "refs", "next_runs", "confirm", "typed"] as const) delete action[key];
    Object.assign(action, became, { updated_at: deps.nowIso() }, action.approval ? { decided_at: deps.nowIso() } : {});
  }

  /** POST /api/threads/{id}/actions/{action}: the person's answer to a waiting one. */
  function decide(owner: string, thread: AgentThreadView | undefined, id: string, input: Record<string, unknown>): MockResponse {
    const action = thread?.messages.flatMap((message) => message.actions ?? []).find((candidate) => candidate.id === id);
    if (!thread || !action) return missing();
    const want = input.decision === "accept" ? "done" : input.decision === "reject" ? "rejected" : "";
    if (!want) return invalid();
    if (action.state === "running" && action.clone_job) {
      // Accepted already, or stopped by rejecting it now.
      if (want === "done") return ok(action);
      deps.projectActions?.stop(action);
      deps.emit(thread.id);
    }
    if (action.state === "waiting" && want === "done" && rulesFor(owner, thread.agent_id).paused) {
      return deps.fail(409, "agent_paused", "this agent is paused: it changes nothing in Work until it is resumed in its settings");
    }
    if (action.state === "waiting" && action.name === "create_project" && want === "done") {
      const refused = deps.refuse?.() ?? startProject(owner, thread, action);
      if (refused) return refused;
      deps.emit(thread.id);
      return ok(action);
    }
    if (action.state === "waiting" && LIBRARY_ACTION.test(action.name) && want === "done") {
      const project = action.project?.id ?? "";
      const refused = allows(owner, thread, project) ? deps.refuse?.() : refuseBound();
      if (refused) return refused;
      deps.library?.save(action, project, deps.nowIso());
      conclude(action, { state: "done" });
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
      return ok(action);
    }
    if (action.state === "waiting" && isSensitiveAction(action) && deps.sensitive) {
      const refused = want === "done" ? deps.refuse?.() ?? deps.sensitive.accept(action, input.confirm, input.typed, input.leave_out) : null;
      if (refused) return refused;
      if (want === "rejected") deps.sensitive.rejected(action);
      conclude(action, { state: want });
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
      return ok(action);
    }
    const access = action.state === "waiting" && isAccessAction(action) ? accessFor(owner) : undefined;
    if (access) {
      const refused = want === "done" ? deps.refuse?.() ?? access.accept(action) : null;
      if (refused) return refused;
      if (want === "rejected") access.rejected(action);
      conclude(action, { state: want });
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
      return ok(action);
    }
    if (action.state === "waiting" && SETTINGS_ACTION.test(action.name) && want === "done") {
      const refused = deps.refuse?.() ?? changeSettings(action);
      if (refused) return refused;
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
      return ok(action);
    }
    if (action.state === "waiting" && action.name === "save_note" && want === "done") {
      const refused = action.project && !allows(owner, thread, action.project.id) ? refuseBound() : deps.refuse?.() ?? saveNote(owner, thread, action);
      if (refused) return refused;
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
      refreshActions(owner, thread);
      return ok(action);
    }
    if (action.state === "waiting" && isBakeOffAction(action) && want === "done") {
      const refused = !allows(owner, thread, action.project?.id ?? "") ? refuseBound() : deps.refuse?.() ?? doBakeOff(thread, action);
      if (refused) return refused;
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
      return ok(action);
    }
    /** The options of a start as the person changed them; any other action refuses them. */
    const choose = () => (input.options == null ? null : deps.taskActions?.choose(action, input.options) ?? null);
    if (action.state === "waiting" && (isCheckAction(action) || isCheckoutAction(action) || isAutomationAction(action)) && want === "done") {
      const refused = !allows(owner, thread, action.project?.id ?? "") ? refuseBound() : deps.proposals.access(action.project?.id ?? "") ?? deps.refuse?.() ?? choose() ??
        (isCheckAction(action) ? doCheck(owner, thread, action)
          : (isAutomationAction(action) ? deps.automationActions : deps.checkoutActions)?.carryOut(action, action.project?.id ?? "") ?? null);
      if (refused) return refused;
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
      return ok(action); // it waits again when what it shows is another by now
    }
    if (action.state === "waiting") {
      const refused = want === "done"
        ? (allows(owner, thread, action.project?.id ?? "")
          ? deps.refuse?.() ?? choose() ?? (isTaskAction(action) ? startTask(owner, thread, action) : carryOut(owner, thread, action))
          : refuseBound())
        : null;
      if (refused) return refused;
      if (want === "rejected") conclude(action, { state: want });
      thread.updated_at = deps.nowIso();
      deps.emit(thread.id);
    }
    return action.state === want || (want === "done" && action.state === "running") ? ok(action) : conflict();
  }

  /** POST /api/threads/{id}/actions/{action}/undo: the person puts back what an action changed. */
  function undo(owner: string, thread: AgentThreadView | undefined, id: string): MockResponse {
    const action = thread?.messages.flatMap((message) => message.actions ?? []).find((candidate) => candidate.id === id);
    if (!thread || !action || !deps.issueActions) return missing();
    if (!action.undone_at) {
      const project = action.project?.id ?? "";
      const refused = deps.proposals.access(project) ?? deps.proposals.target(project);
      const answer = refused ?? deps.issueActions.undo(action, project);
      if (answer.status >= 300) return answer;
      action.undone_at = deps.nowIso();
      deps.emit(thread.id);
    }
    refreshActions(owner, thread);
    return ok(action);
  }

  /** Run now of a schedule: a turn of its thread, refused as the server refuses it. */
  function runSchedule(owner: string, thread: AgentThreadView, schedule: AgentSchedule): MockResponse | null {
    const messages = thread.messages;
    if (thread.archived || messages.at(-1)?.state === "pending") return conflict();
    const { run, ...outcome } = outcomeOf(owner, thread);
    const refused = deps.refuse?.() ?? refuseChoice(outcome);
    if (refused) return refused;
    const seq = messages.length + 1;
    const mark = { schedule_id: schedule.id };
    const message: AgentMessage = {
      seq, turn: seq, role: "user", client_id: `schedule:${seq}`, content: schedule.question, state: "pending",
      created_at: deps.nowIso(), schedule: mark, ...(run ? { run } : {}),
    };
    const used = deps.sources?.assemble(thread.sources, (project) => allows(owner, thread, project));
    if (used) message.sources = used;
    sendNotes(owner, thread, message);
    const plan = used && deps.sources
      ? { text: deps.sources.reply(used) }
      : deps.compose?.(schedule.question, messages.slice(), thread.id, thread.research) ?? { text: `You asked “${schedule.question}”` };
    messages.push(message);
    play(owner, thread, message, planOn(run, plan), (text) => {
      if (schedule.output !== "report" || !deps.reports || !deps.scheduledReport) return { reply: text };
      const draft = deps.scheduledReport(schedule.question, used, text);
      const saved = deps.reports.saveScheduled(owner, thread, schedule.report_id, draft, run && { ...run, model: run.model ?? DEFAULT_MODEL });
      if (!saved) return { failure: "reports_full" };
      message.schedule = { ...mark, report_id: saved.id, revision: saved.revision };
      deps.schedules?.reported(thread.id, schedule.id, saved.id);
      return { reply: draft.sections.find((section) => section.key === "summary")?.body || draft.title };
    }, () => {
      if (schedule.notify) deps.scheduledEnded?.(thread.id, seq);
    });
    thread.updated_at = message.created_at;
    deps.emit(thread.id);
    return null;
  }

  /** POST /api/threads/{id}/proposals, in the server's order of checks. */
  function fileProposals(owner: string, threads: Map<string, AgentThreadView>, id: string, input: Record<string, unknown>): MockResponse {
    const strict = () => deps.fail(400, "invalid_json", "Only project_id and the proposals' key, title, description, priority and labels are accepted.");
    const { project_id: projectId, proposals } = input;
    if (Object.keys(input).some((k) => k !== "project_id" && k !== "proposals")) return strict();
    if (proposals != null && !Array.isArray(proposals)) return strict();
    const list = (proposals ?? []) as Record<string, unknown>[];
    if (list.some((p) => !p || typeof p !== "object" || Object.keys(p).some((k) => !PROPOSAL_FIELDS.has(k)))) return strict();
    const project = typeof projectId === "string" ? projectId : "";
    const refused = deps.proposals.access(project);
    if (refused) return refused;
    if (!threads.has(id)) return missing();
    if (list.length < 1 || list.length > 10) return deps.fail(400, "invalid_input", "Send 1 to 10 proposals.");
    if (!allows(owner, threads.get(id), project)) return refuseBound();
    const bad = deps.proposals.target(project);
    if (bad) return bad;
    const keys = filed.get(id) ?? new Map();
    filed.set(id, keys);
    const seen = new Set<string>();
    let created = false;
    const results = list.map((p): ThreadProposalResult => {
      const key = typeof p.key === "string" ? p.key : "";
      const failed = (code: string, message: string): ThreadProposalResult => ({ key, outcome: "failed", error: { code, message } });
      if (!key.trim() || bytes(key) > 128) return failed("invalid_input", "key must be 1 to 128 bytes");
      if (seen.has(key)) return failed("invalid_input", `key "${key}" appears more than once in this batch`);
      seen.add(key);
      const fields = {
        title: typeof p.title === "string" ? p.title : "",
        description: typeof p.description === "string" ? p.description : "",
        priority: typeof p.priority === "number" ? p.priority : 0,
        labels: Array.isArray(p.labels) ? (p.labels as string[]) : [],
      } as Omit<ThreadProposalInput, "key">;
      if (THREAD_LINK.test(fields.title) || THREAD_LINK.test(fields.description ?? "") ||
          fields.title.includes(id) || (fields.description ?? "").includes(id)) {
        return failed("invalid_input", "remove the link to the private Agent thread or report; project readers cannot open it");
      }
      const digest = JSON.stringify([project, fields.title, fields.description, fields.priority, fields.labels]);
      const prior = keys.get(key);
      if (prior) {
        if (prior.digest !== digest || prior.projectId !== project) {
          return failed("proposal_changed", "this proposal key was already filed with other content or into another project");
        }
        const issue = deps.proposals.ref(prior.issueId);
        return issue ? { key, outcome: "replayed", issue } : failed("issue_deleted", "the issue filed for this proposal was deleted");
      }
      const res = deps.proposals.file(project, fields);
      if (res.status !== 201) {
        const body = res.body as { error?: { code?: string; message?: string }; code?: string };
        return failed(body.error?.code ?? body.code ?? "invalid_input", body.error?.message ?? "invalid proposal");
      }
      const issue = res.body as IssueRef;
      keys.set(key, { digest, textHash: deps.proposals.textHash?.(fields.title, fields.description ?? ""), projectId: project, issueId: issue.id, at: deps.nowIso() });
      created = true;
      return { key, outcome: "created", issue };
    });
    if (created) deps.emit(id);
    return ok({ project_id: project, results });
  }

  /**
   * GET /api/threads/{id}/proposals: oldest first, each issue as it is now.
   * A project the caller no longer reads leaves only key, filed_at and
   * whether the report the key names was deleted.
   */
  function listProposals(owner: string, threads: Map<string, AgentThreadView>, id: string): MockResponse {
    const thread = threads.get(id);
    if (!thread) return missing();
    const rows = [...(filed.get(id)?.entries() ?? [])]
      .sort(([ka, a], [kb, b]) => a.at.localeCompare(b.at) || ka.localeCompare(kb));
    const proposals = rows.map(([key, row]): ThreadProposalStatus => {
      const base = { key, filed_at: row.at, ...(deps.reports?.gone(owner, thread, key) ? { report_deleted: true } : {}) };
      if (!deps.proposals.readable(row.projectId)) return { ...base, readable: false };
      const project = deps.proposals.project(row.projectId);
      if (!project) return { ...base, readable: false };
      const issue = deps.proposals.ref(row.issueId);
      if (!issue) return { ...base, readable: true, project, issue_deleted: true };
      const dismissed = issue.status === "cancelled" && deps.proposals.dismissed(row.issueId);
      return { ...base, readable: true, project, issue, ...(row.textHash ? { text_hash: row.textHash } : {}), ...(dismissed ? { dismissed } : {}) };
    });
    return ok({ proposals });
  }

  return {
    route,
    startedBy,
    /** Something about a task changed: the thread that started it may go on. */
    taskChanged(id: string) {
      const shows = states.taskChanged(id);
      followUps.taskChanged(id);
      if (!shows) return;
      for (const threads of owners.values()) {
        for (const thread of threads.values()) {
          if (thread.messages.some(({ actions = [] }) => actions.some(({ tasks }) => tasks?.some((task) => task.id === id)))) deps.emit(thread.id);
        }
      }
    },
    /** Something in Work changed that the work of a plan may wait for. */
    workChanged: plans.kick,
    /** What proposing agents for a project needs (mockAgentSetups.ts). */
    agents: {
      of: agentsOfPerson,
      create: (owner: string, input: Record<string, unknown>, id: string) =>
        routeAgents(owner, "POST", new URL("/api/thread-agents", "http://mock"), input, id),
      start: (owner: string) => startOf(owner),
      check: (choice: ChatChoice): ChatOutcome => deps.models?.check(choice, "") ?? {},
    },
    deleteOwner: (id: string) => {
      for (const thread of owners.get(id)?.keys() ?? []) {
        filed.delete(thread);
        deps.schedules?.drop(thread);
      }
      deps.files?.dropOwner(id);
      deps.reports?.dropOwner(id);
      agentsOf.delete(id);
      groupsOf.delete(id);
      builtinOf.delete(id);
      builtinChoiceOf.delete(id);
      choicesOf.delete(id);
      pausedOf.delete(id);
      deps.notes?.dropOwner(id);
      return owners.delete(id);
    },
  };
}
