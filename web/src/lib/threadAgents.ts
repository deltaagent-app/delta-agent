import type { AgentAutonomy, AgentLimits, AgentThread, SourceRange, ThreadAgent } from "./api";
import { MAX_SOURCE_PROJECTS } from "./workSources";

/* The agents a person uses in Agent mode: their own and ones shared with
   them. "" stands for the built-in general Agent everywhere an agent ID is
   expected. The server enforces the links and who may use an agent
   (internal/orchestrator/thread_agents.go, thread_agent_access.go); this only
   shows them. */

export const MAX_AGENT_NAME = 80;
export const MAX_AGENT_INSTRUCTION_BYTES = 16 << 10;
export const MAX_AGENT_PROJECTS = 100;

/** The projects a thread's agent works with: "all" only for the built-in Agent. */
export type LinkedProjects = "all" | readonly string[];

/** What the agent with this ID is linked to. One that is not known (yet)
 * reaches nothing: never everything by mistake. */
export function linkedProjects(agentId: string | undefined, agents: readonly ThreadAgent[]): LinkedProjects {
  if (agentId === "") return "all";
  return agents.find((agent) => agent.id === agentId)?.projects.map((project) => project.id) ?? [];
}

/** What an agent may do in Work on its own, from least to most. */
export const AUTONOMY_LEVELS: readonly AgentAutonomy[] = ["ask", "manage", "autopilot"];
export const DEFAULT_AUTONOMY: AgentAutonomy = "manage";

/** The limits that are a number; turns_unlimited is a choice beside one. */
export type NumberLimit = Exclude<keyof AgentLimits, "turns_unlimited">;

/** The highest number each limit takes (internal/model/agent_limit.go). What a
 * limit that is not set means comes with the list (`limit_defaults`). */
export const LIMIT_MAX: Readonly<Record<NumberLimit, number>> = {
  tasks_before_asking: 50,
  tasks_per_day: 500,
  spend_per_day_cents: Number.MAX_SAFE_INTEGER,
  turns_per_day: 500,
  kept_free_percent: 90,
};

/** The limits with one changed. One that is the default of the level is left
 * out, so it goes along when the level changes. */
export function withLimit(limits: AgentLimits, defaults: AgentLimits, key: NumberLimit, value: number): AgentLimits {
  const { [key]: _, ...rest } = limits;
  return value === defaults[key] ? rest : { ...rest, [key]: value };
}

/** The limits with the one on automatic turns lifted or back. Its number stays
 * for when it is back. */
export function withTurnsUnlimited({ turns_unlimited: _, ...rest }: AgentLimits, on: boolean): AgentLimits {
  return on ? { ...rest, turns_unlimited: true } : rest;
}

/** The agent to show as chosen: a chosen one that is gone falls back to the
 * built-in Agent, but only once the list says so. */
export function chosenAgentId(chosen: string, agents: readonly ThreadAgent[] | null): string {
  return !chosen || !agents || agents.some((agent) => agent.id === chosen) ? chosen : "";
}

/** The agent's linked projects this person can open now. */
export function openProjects(agent: ThreadAgent | undefined): ThreadAgent["projects"] {
  return agent?.projects.filter((project) => project.access === "ok") ?? [];
}

/** The Work data a new chat with this agent starts with: its projects, as
 * startProjects on the server attaches them. More than a thread holds
 * attaches none: the person picks. */
export function startingSources(agent: ThreadAgent | undefined, timezone: string): { projects: string[]; range: SourceRange } | null {
  const open = openProjects(agent);
  if (!open.length || open.length > MAX_SOURCE_PROJECTS) return null;
  return { projects: open.map((project) => project.id), range: { preset: "last_7_days", timezone } };
}

type ThreadWithAgent = Pick<AgentThread, "agent_id" | "agent_name" | "agent_off">;

/** The threads the sidebar lists: a search looks through every agent's. */
export function threadsOf<T extends ThreadWithAgent>(threads: readonly T[], agentId: string, searching: boolean): T[] {
  return searching ? [...threads] : threads.filter((thread) => (thread.agent_id ?? "") === agentId && !thread.agent_off);
}

/** The threads whose agent the person cannot use now: read-only, and in no agent's own list. */
export function readOnlyThreads<T extends ThreadWithAgent>(threads: readonly T[]): T[] {
  return threads.filter((thread) => thread.agent_off);
}

/** What a thread's agent is called: "" for the built-in Agent, undefined for
 * one that is not known, which must never pass for the built-in one. */
export function threadAgentName(thread: ThreadWithAgent, agents: readonly ThreadAgent[]): string | undefined {
  if (!thread.agent_id) return "";
  return agents.find((agent) => agent.id === thread.agent_id)?.name ?? thread.agent_name;
}

/** The list with a new agent in the server's order: the person's own, then those of others. */
export function withNewAgent(agents: readonly ThreadAgent[], added: ThreadAgent): ThreadAgent[] {
  return [...agents.filter((agent) => !agent.owner), added, ...agents.filter((agent) => agent.owner)];
}

/** Of these projects, the ones a thread's agent may work with. */
export function agentProjects<T extends { id: string }>(projects: readonly T[], linked: LinkedProjects): readonly T[] {
  return linked === "all" ? projects : projects.filter((project) => linked.includes(project.id));
}
