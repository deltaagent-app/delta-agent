import type { ThreadAgent, ThreadAgentGroup } from "./api";

/* How Agent mode's list arranges a person's agents. Only the person's own
   groups are stored (internal/store/thread_agent_group.go). Every agent has
   exactly one row: in the first of those groups that has it, else with the
   agents in none. No React and no i18n, so node --test can import it. */

export const MAX_AGENT_GROUP_NAME = 80;

export type AgentGroup = {
  /** Stable, and free of names: it is what the browser remembers. */
  key: string;
  /** Oldest first, as in the whole list. */
  agents: ThreadAgent[];
} & (
  | { kind: "custom"; group: ThreadAgentGroup }
  /** The agents in none of the groups. */
  | { kind: "other" }
);

/** The person's groups in their order, each with or without agents, then the
 * agents in none of them, when there are any. */
export function groupAgents(agents: readonly ThreadAgent[], groups: readonly ThreadAgentGroup[]): AgentGroup[] {
  const placed = new Set<string>();
  const shown: AgentGroup[] = groups.map((group) => {
    const own = agents.filter((agent) => !placed.has(agent.id) && group.agent_ids.includes(agent.id));
    for (const agent of own) placed.add(agent.id);
    return { key: `group:${group.id}`, kind: "custom", group, agents: own };
  });
  const rest = agents.filter((agent) => !placed.has(agent.id));
  return rest.length ? [...shown, { key: "other", kind: "other", agents: rest }] : shown;
}

/** The groups after `saved` was made or changed: its agents leave the others. */
export function groupsWith(groups: readonly ThreadAgentGroup[], saved: ThreadAgentGroup): ThreadAgentGroup[] {
  const next = groups.map((group) =>
    group.id === saved.id ? saved : { ...group, agent_ids: group.agent_ids.filter((id) => !saved.agent_ids.includes(id)) });
  return groups.some((group) => group.id === saved.id) ? next : [...next, saved];
}

/** The names of the agent's linked projects that the person can open. */
export function projectNames(agent: ThreadAgent): string[] {
  return agent.projects.filter((project) => project.access === "ok").map((project) => project.name ?? project.id);
}

/** An agent's key in the thread list's filter and counts: "" is the built-in one. */
export const threadAgentKey = (id: string): string => id || "builtin";

/** How many threads of these agents need the person. Each thread has one
 * agent, so none counts twice. */
export function needsOf(agentIds: readonly string[], counts: Readonly<Record<string, number>> | undefined): number {
  return [...new Set(agentIds)].reduce((total, id) => total + (counts?.[threadAgentKey(id)] ?? 0), 0);
}
