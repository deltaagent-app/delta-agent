import type {
  ChatChoice, ChatOutcome, ThreadAgent, ThreadAgentSetup, ThreadAgentSetupAnswers, ThreadAgentSetupResult, ProposedAgent,
} from "./api";
import { sameChoice } from "./chatChoice";
import type { MockMethod, MockResponse } from "./mock";
import { readLimits } from "./mockAgentLimits";

/* Agents proposed for a project in the demo: the server's rules from
 * internal/orchestrator/thread_agent_setup.go, with a proposal that follows
 * the answers and the change that is asked for. Type one of the words below
 * into the goal or a change to see a step fail:
 *
 *   fail       the provider fails
 *   limit      the usage limit is reached
 *   unreadable an answer without agents
 *   nothing    only agents that are there already
 *   refuse     one of the agents cannot be created
 */

const WORK = ["software", "research", "content", "operations", "mixed"];
const STAGES = ["idea", "building", "live"];
const STYLES = ["options", "steps", "thorough"];
const FILES = [{ path: "README.md" }, { path: "AGENTS.md", truncated: true }, { path: "package.json" }];

const bytes = (value: string) => new TextEncoder().encode(value).length;
const nameKey = (name: string) => name.trim().toLowerCase().replace(/\s+/g, " ");
const oneLine = (value: unknown) => String(value ?? "").trim().replace(/\s+/g, " ");

interface Row {
  setup: Omit<ThreadAgentSetup, "scan_offered">;
  clientId?: string;
  timer?: ReturnType<typeof setTimeout>;
}

type Draft = Pick<ProposedAgent, "name" | "purpose" | "instructions" | "reason"> & { ask?: boolean; model?: string };

function drafts({ work, stage, goal }: ThreadAgentSetupAnswers): Draft[] {
  const aim = goal ? ` The goal is: ${oneLine(goal)}` : "";
  const planner: Draft = {
    name: "Planner",
    purpose: "Turns the goal into small issues in the right order.",
    instructions: `You plan the work of this project.${aim}\nSplit what is asked into issues that one agent can finish. Say what each one depends on and when it is done.`,
    reason: goal ? "You described a goal that needs to become separate pieces of work." : "Every project needs someone who decides what comes first.",
    model: "claude-opus,newest",
  };
  const reviewer: Draft = {
    name: "Reviewer",
    purpose: "Checks results against what was asked.",
    instructions: "You check finished work.\nRead the issue first, then the result. Name what is missing, with the place where you saw it.",
    reason: stage === "live" ? "The project is in use, so a mistake reaches people." : "A second look catches what the first one missed.",
    ask: true,
  };
  switch (work) {
    case "research":
      return [planner, { name: "Researcher", purpose: "Finds and compares sources.", instructions: "You answer questions with sources.\nSay what is known, what is uncertain and where you read it.", reason: "You chose research as the kind of work." }, reviewer];
    case "content":
      return [planner, { name: "Writer", purpose: "Drafts texts in one voice.", instructions: "You write and edit texts.\nKeep sentences short and ask who the reader is when that is not clear.", reason: "You chose writing as the kind of work." }, reviewer];
    default:
      return [planner, { name: "Triager", purpose: "Keeps the list of issues clean.", instructions: "You triage new issues.\nMerge doubles, add what is missing and set a priority with a reason.", reason: "New issues pile up quickly once work starts.", model: "claude-haiku,newest" }, reviewer];
  }
}

/** The proposal after a change: what was asked shows in it. */
function changed(before: readonly ProposedAgent[], request: string): Draft[] {
  const kept: Draft[] = before.filter((agent) => agent.state === "proposed").map((agent) => ({
    name: agent.name, purpose: agent.purpose, instructions: agent.instructions, reason: agent.reason, ask: agent.autonomy === "ask", model: agent.choice?.model,
  }));
  const text = request.toLowerCase();
  const dropped = kept.filter((agent) => !(/without|remove|drop|no /.test(text) && text.includes(agent.name.toLowerCase())));
  if (dropped.length !== kept.length) return dropped;
  if (/fewer|only two|less/.test(text)) return kept.slice(0, 2);
  if (/ask first|careful/.test(text)) return kept.map((agent) => ({ ...agent, ask: true, reason: `You asked for this: ${oneLine(request)}` }));
  return [...kept, {
    name: "Specialist", purpose: oneLine(request).slice(0, 200), instructions: `You do what was asked for this project:\n${request.trim()}`, reason: "You asked for this in your change.",
  }];
}

export function createAgentSetupsMock(deps: {
  makeId(prefix: string): string;
  nowIso(): string;
  emit(): void;
  fail(status: number, code: string, message: string): MockResponse;
  /** The pause of the project or of everything, or null. */
  refuse(projectId: string): MockResponse | null;
  /** 403 or 404 for a project the caller cannot open now. */
  reach(projectId: string): MockResponse | null;
  project(projectId: string): { id: string; name: string; archived: boolean; repository: boolean } | undefined;
  agents: {
    /** The person's own agents and the ones shared with them. */
    of(owner: string): ThreadAgent[];
    create(owner: string, input: Record<string, unknown>, id: string): MockResponse;
    /** What a new chat with the built-in Agent runs on. */
    start(owner: string): ChatOutcome;
    check(choice: ChatChoice): ChatOutcome;
  };
  /** How long writing a proposal takes. */
  delayMs?: number;
}) {
  const rows = new Map<string, Row>();
  const invalid = (message = "Invalid agent setup request.") => deps.fail(400, "invalid_input", message);
  const busy = () => deps.fail(409, "setup_busy", "agents are being proposed: wait for it or stop it");
  const stale = () => deps.fail(409, "setup_stale", "this proposal is replaced by a newer one: reload it");
  const ok = (body: unknown, status = 200): MockResponse => ({ status, body: structuredClone(body) });

  const empty = (project: string): Row => ({
    setup: { project_id: project, answers: {}, scan: false, files: [], listed: 0, revision: 0, agents: [], made: [] },
  });

  function view(owner: string, row: Row): ThreadAgentSetup {
    const there = new Set(deps.agents.of(owner).map((agent) => agent.id));
    const made = row.setup.made.map(({ id, name }) => ({ id, name, ...(there.has(id) ? {} : { deleted: true }) }));
    const stateOf = (id: string) => {
      const agent = made.find((entry) => entry.id === id);
      return !agent ? "proposed" : agent.deleted ? "deleted" : "created";
    };
    return {
      ...row.setup, made, scan_offered: Boolean(deps.project(row.setup.project_id)?.repository),
      agents: row.setup.agents.map((agent) => ({ ...agent, state: stateOf(agent.id) })),
    };
  }

  function propose(owner: string, row: Row): void {
    const { setup } = row;
    const request = setup.job?.request ?? "";
    const asked = `${request || setup.answers.goal || ""}`.toLowerCase();
    const outcome = deps.agents.start(owner);
    const failed = (failure: string) => {
      setup.job = { state: "failed", failure, ...(request ? { request } : {}), ...(outcome.run ? { run: outcome.run } : {}) };
    };
    if (/\bfail/.test(asked)) return failed("provider_failed");
    if (asked.includes("limit")) return failed("usage_exhausted");
    if (asked.includes("unreadable")) return failed("unreadable");
    const linked = deps.agents.of(owner).filter((agent) => agent.projects.some((project) => project.id === setup.project_id));
    const known = new Set([...linked, ...setup.made].map((agent) => nameKey(agent.name)));
    const next = (request ? changed(view(owner, row).agents, request) : drafts(setup.answers)).filter((agent) => !known.has(nameKey(agent.name)));
    if (!next.length || /\bnothing\b/.test(asked)) return failed("nothing_new");
    setup.agents = next.map(({ ask, model, ...agent }) => {
      const proposed: ProposedAgent = {
        ...agent, id: deps.makeId("tag"), limits: {}, state: "proposed",
        autonomy: ask || setup.answers.autonomy === "ask" ? "ask" : "manage",
      };
      const account = outcome.run?.account ?? "default";
      if (!model) return proposed;
      const label = model.replace(/^claude-|,newest$/g, "").replace(/^./, (first) => first.toUpperCase());
      if (outcome.per_turn) return { ...proposed, dropped_model: label, dropped_reason: "per_turn" };
      const choice: ChatChoice = { kind: "claude", account, model };
      const { problem } = deps.agents.check(choice);
      return problem
        ? { ...proposed, dropped_model: label, dropped_reason: problem.code.endsWith("_blocked") ? "blocked" : "unavailable" }
        : { ...proposed, choice };
    });
    setup.revision++;
    setup.summary = request
      ? `Changed as you asked: ${oneLine(request)}`
      : "A small team: one agent decides what comes first, one does the daily work and one checks it.";
    delete setup.request;
    if (request) setup.request = request;
    delete setup.job;
    const reads = setup.scan && deps.project(setup.project_id)?.repository;
    setup.files = reads ? FILES : [];
    setup.listed = reads ? 14 : 0;
  }

  function edit(row: Row, owner: string, input: Record<string, unknown>): MockResponse | null {
    const change = input.agent as Partial<ProposedAgent>;
    const current = view(owner, row).agents.find((agent) => agent.id === change.id);
    if (!current || input.revision !== row.setup.revision) return stale();
    if (current.state === "created") return deps.fail(409, "setup_agent_created", "this agent is already created: change it in its own settings");
    if (current.state === "deleted") return deps.fail(409, "setup_agent_deleted", "this agent was created and deleted since; it is not created again");
    const [name, purpose, instructions] = [oneLine(change.name), oneLine(change.purpose), String(change.instructions ?? "").trim()];
    const limits = change.limits === undefined ? current.limits : readLimits(change.limits);
    if (!name || [...name].length > 80 || [...purpose].length > 500 || bytes(`${purpose}\n\n${instructions}`) > 16384 ||
        !["ask", "manage", "autopilot"].includes(String(change.autonomy)) || !limits) return invalid();
    const choice = change.choice?.kind ? change.choice : undefined;
    const { choice: before, dropped_model, dropped_reason, state: _, ...rest } = current;
    const same = sameChoice(before, choice);
    const problem = choice && !same ? deps.agents.check(choice).problem : undefined;
    if (problem) return deps.fail(409, problem.code.endsWith("_blocked") ? "blocked_by_preferences" : problem.code, problem.message);
    const next: ProposedAgent = {
      ...rest, name, purpose, instructions, autonomy: change.autonomy!, limits, state: "proposed",
      ...(choice ? { choice } : {}), ...(same && dropped_model ? { dropped_model, dropped_reason } : {}),
    };
    row.setup.agents = row.setup.agents.map((agent) => (agent.id === next.id ? next : agent));
    return null;
  }

  function approve(owner: string, row: Row, ids: string[]): ThreadAgentSetupResult[] {
    return [...new Set(ids)].map((id): ThreadAgentSetupResult => {
      const failed = (response: MockResponse) => ({ id, outcome: "failed" as const, error: (response.body as { error: { code: string; message: string } }).error });
      const { agents, made } = view(owner, row);
      const earlier = made.find((agent) => agent.id === id);
      if (earlier?.deleted) return failed(deps.fail(409, "setup_agent_deleted", "this agent was created and deleted since; it is not created again"));
      if (earlier) return { id, outcome: "existing", agent: deps.agents.of(owner).find((agent) => agent.id === id) };
      const agent = agents.find((candidate) => candidate.id === id);
      if (!agent) return failed(stale());
      if (/refuse/i.test(`${row.setup.answers.goal} ${row.setup.request}`) && agents.at(-1)?.id === id) {
        return failed(deps.fail(409, "conflict", "you have 50 agents, the most there can be: delete one first"));
      }
      const created = deps.agents.create(owner, {
        name: agent.name, instructions: `${agent.purpose}\n\n${agent.instructions}`.trim(), project_ids: [row.setup.project_id],
        autonomy: agent.autonomy, limits: agent.limits, ...(agent.choice ? { choice: agent.choice } : {}),
      }, id);
      if (created.status !== 201) return failed(created);
      row.setup.made.push({ id, name: agent.name });
      return { id, outcome: "created", agent: created.body as ThreadAgent };
    });
  }

  /** /api/thread-agent-setups/{project}: one person's own, for a project they can open now. */
  function route(owner: string, method: MockMethod, url: URL, input: Record<string, unknown>): MockResponse {
    const [, , , project, action, extra] = url.pathname.split("/");
    const found = project ? deps.project(project) : undefined;
    const refused = project && !extra ? deps.reach(project) : deps.fail(404, "not_found", "Project not found.");
    if (refused) return refused;
    if (!found) return deps.fail(404, "not_found", "Project not found.");
    const key = `${owner}\0${project}`;
    const row = rows.get(key) ?? empty(project);
    const writes = method === "PATCH" || method === "POST";
    if (writes && found.archived) return deps.fail(409, "project_archived", `project is archived: restore ${found.name} in Work before linking it`);
    const touch = () => {
      row.setup.updated_at = deps.nowIso();
      rows.set(key, row);
    };
    const pending = row.setup.job?.state === "pending";
    if (!action && method === "GET") return ok(view(owner, row));
    if (!action && method === "DELETE") {
      clearTimeout(row.timer);
      rows.delete(key);
      deps.emit();
      return ok({ project_id: project, deleted: true });
    }
    if (!action && method === "PATCH") {
      const { answers, scan } = input as { answers?: ThreadAgentSetupAnswers; scan?: boolean };
      if ((answers === undefined && scan === undefined) === (input.agent === undefined)) return invalid("specify answers and scan, or agent");
      if (answers) {
        const odd = (value: string | undefined, allowed: string[]) => Boolean(value) && !allowed.includes(String(value));
        if (odd(answers.work, WORK) || odd(answers.stage, STAGES) || odd(answers.style, STYLES) || odd(answers.autonomy, ["ask", "manage"]) ||
            bytes(answers.goal?.trim() ?? "") > 4096) return invalid();
      }
      if (pending) return busy();
      if (input.agent) {
        const problem = edit(row, owner, input);
        if (problem) return problem;
      }
      if (answers) row.setup.answers = Object.fromEntries(Object.entries({ ...answers, goal: answers.goal?.trim() }).filter(([, value]) => value));
      if (scan !== undefined) row.setup.scan = scan;
      touch();
      if (input.agent) deps.emit();
      return ok(view(owner, row));
    }
    if (action === "job" && method === "POST") {
      const { client_id: client, revision } = input;
      const request = typeof input.request === "string" ? input.request.trim() : "";
      if (typeof client !== "string" || !client.trim() || bytes(client) > 128 || bytes(request) > 4096 ||
          !Number.isInteger(revision) || Number(revision) < 0 || (request && !revision)) return invalid();
      if (row.clientId === client) return ok(view(owner, row));
      if (pending) return busy();
      const { problem } = deps.agents.start(owner);
      const held = deps.refuse(project) ??
        (problem ? deps.fail(409, problem.code.endsWith("_blocked") ? "blocked_by_preferences" : problem.code, problem.message) : null);
      if (held) return held;
      if (revision !== row.setup.revision) return stale();
      row.clientId = client;
      row.setup.job = { state: "pending", ...(request ? { request } : {}) };
      touch();
      row.timer = setTimeout(() => {
        propose(owner, row);
        touch();
        deps.emit();
      }, deps.delayMs ?? 2600);
      deps.emit();
      return ok(view(owner, row), 201);
    }
    if (action === "job" && method === "PUT") {
      if (input.state !== "cancelled") return invalid("only cancellation is allowed");
      clearTimeout(row.timer);
      if (pending) row.setup.job = { state: "cancelled", ...(row.setup.job?.request ? { request: row.setup.job.request } : {}) };
      else delete row.setup.job;
      if (rows.has(key)) deps.emit();
      return ok(view(owner, row));
    }
    if (action === "approve" && method === "POST") {
      const ids = input.agents;
      if (!Array.isArray(ids) || !ids.length || ids.length > 6) return invalid("approve 1 to 6 agents");
      if (!rows.has(key)) return stale();
      return ok({ results: approve(owner, row, ids.map(String)) });
    }
    return deps.fail(404, "not_found", "Not found.");
  }

  /** Forgets the setups of a person, of a project, or all of both. */
  function drop(part: { owner?: string; project?: string }): void {
    for (const [key, row] of rows) {
      const [owner, project] = key.split("\0");
      if (owner !== part.owner && project !== part.project) continue;
      clearTimeout(row.timer);
      rows.delete(key);
    }
  }

  return { route, drop };
}
