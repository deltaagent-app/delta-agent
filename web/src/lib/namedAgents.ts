import type { AgentProfile, KeptSettings } from "./api";

/**
 * Named agents (profiles in the API) were reusable Work configurations: a
 * role, standing instructions and defaults. They are archived: agents belong
 * to Agent mode now. What a schedule, trigger or queued task took from one is
 * its kept settings; the agents themselves can still be read, never used.
 */

/** Where the archived agents can be read. */
export const ARCHIVED_AGENTS_HREF = "/settings/archived-agents";

/** One archived agent on that page. */
export function archivedAgentHref(id: string): string {
  return `${ARCHIVED_AGENTS_HREF}#${encodeURIComponent(id)}`;
}

/** The query that tells Agent mode an old link led to it; its value is the agent's id. */
const FROM_NAMED_AGENTS = "named-agents";

/** The guided setup that proposes agents for a project, in Agent mode. */
export function agentSetupHref(projectId: string): string {
  return `/agent?setup=${encodeURIComponent(projectId)}`;
}

/** The project the guided setup was asked for, or null. */
export function agentSetupProject(search: string): string | null {
  return new URLSearchParams(search).get("setup") || null;
}

/** The agent an old link named: "" for the list of them, null for no old link. */
export function fromNamedAgents(search: string): string | null {
  return new URLSearchParams(search).get(FROM_NAMED_AGENTS);
}

/**
 * The address a retired page moved to, or null when the path did not move.
 * Every address the named agents had leads to Agent mode, which says what
 * became of them: /agents, Settings › Named agents, and that section's anchor.
 */
export function movedPath(pathname: string, hash = ""): string | null {
  const normalized = pathname.replace(/\/+$/, "");
  if (normalized === "/settings" && hash === "#named-agents") return `/agent?${FROM_NAMED_AGENTS}=`;
  const match = normalized.match(/^(?:\/agents|\/settings\/named-agents)(?:\/([^/]+))?$/);
  if (!match) return null;
  let id = match[1] ?? "";
  try {
    id = decodeURIComponent(id);
  } catch {
    // Keep the raw segment if it is not valid percent-encoding.
  }
  return `/agent?${FROM_NAMED_AGENTS}=${encodeURIComponent(id)}`;
}

/** What an archived agent gave, as a schedule or trigger that used it keeps it. */
export function keptFromAgent(agent: AgentProfile): KeptSettings {
  return {
    agent_id: agent.id,
    name: agent.name,
    role: agent.role,
    instructions: agent.instructions,
    agent_kind: agent.agent_kind,
    agent_model: agent.agent_model,
    agent_effort: agent.agent_effort,
    agent_account: agent.agent_account,
    repo_path: agent.repo_path,
    worktree: agent.worktree,
    platform_core: Boolean(agent.platform_core),
    autocompact_tokens: agent.autocompact_tokens,
    permission_mode: agent.permission_mode || undefined,
    rubric_id: agent.rubric_id,
    skill_ids: agent.skill_ids,
    memory_ids: agent.memory_ids,
  };
}
