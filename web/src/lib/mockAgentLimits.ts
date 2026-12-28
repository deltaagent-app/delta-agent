import type {
  AgentAction, AgentActivity, AgentActivityEntry, AgentLimitDefaults, AgentLimitReason, AgentLimits, AgentThreadView, SourceAccess,
} from "./api";
import { LIMIT_MAX, type NumberLimit } from "./threadAgents";

/*
 * How much a demo agent does by itself, and what it did, following the server
 * (internal/orchestrator/thread_agent_limits.go, thread_agent_activity.go).
 */

/** What a limit that is not set means, by level (internal/model/agent_limit.go). */
export const LIMIT_DEFAULTS: AgentLimitDefaults = {
  ask: { tasks_before_asking: 3, tasks_per_day: 20, spend_per_day_cents: 1000, turns_per_day: 20, turns_unlimited: false, kept_free_percent: 10 },
  manage: { tasks_before_asking: 3, tasks_per_day: 20, spend_per_day_cents: 1000, turns_per_day: 20, turns_unlimited: false, kept_free_percent: 10 },
  autopilot: { tasks_before_asking: 10, tasks_per_day: 50, spend_per_day_cents: 5000, turns_per_day: 50, turns_unlimited: false, kept_free_percent: 10 },
};

/** The limits of a request: undefined when it names none, null when they are not valid. */
export function readLimits(value: unknown): AgentLimits | null | undefined {
  if (value == null) return undefined;
  if (typeof value !== "object" || Array.isArray(value)) return null;
  const limits: AgentLimits = {};
  for (const [key, n] of Object.entries(value)) {
    if (key === "turns_unlimited" && (n == null || typeof n === "boolean")) {
      if (n) limits.turns_unlimited = true;
      continue;
    }
    if (!Object.hasOwn(LIMIT_MAX, key)) return null;
    if (n == null) continue;
    if (!Number.isInteger(n) || n < 0 || n > LIMIT_MAX[key as NumberLimit]) return null;
    limits[key as NumberLimit] = n;
  }
  return limits;
}

/** What an agent did for a person that its limits count. */
export interface AgentDay {
  open: number;
  started: number;
  cents: number;
}

/** The limit that one more task has reached; a task that goes on only costs. */
export function limitReached(limits: Required<AgentLimits>, day: AgentDay, starts: boolean): AgentLimitReason | undefined {
  if (starts && day.open >= limits.tasks_before_asking) return "many_tasks";
  if (starts && day.started >= limits.tasks_per_day) return "tasks_today";
  return day.cents >= limits.spend_per_day_cents ? "spent_today" : undefined;
}

const PAGE = 50;
const clip = (text: string, most: number) => (text.length > most ? `${text.slice(0, most)}…` : text);

/** What an agent did in these threads, newest first; null for a page that is none. */
export function activityOf(
  threads: readonly AgentThreadView[],
  query: URLSearchParams,
  access: (project: string) => { id: string; name?: string; access: SourceAccess },
): AgentActivity | null {
  const limit = Number(query.get("limit") ?? PAGE);
  if (!Number.isInteger(limit) || limit < 1 || limit > 100) return null;
  const all = threads.flatMap((thread) => thread.messages.flatMap((message) => (message.actions ?? []).map((action): AgentActivityEntry => ({
    ...action, thread_id: thread.id, ...(message.schedule ? { scheduled: true } : {}),
    ...(message.follow_up ? { automatic: true } : { why: clip(message.content.replace(/\s+/g, " ").trim(), 200) }),
  }))));
  const key = (entry: AgentAction) => `${Date.parse(entry.created_at)}_${entry.id}`;
  const newest = (a: AgentAction, b: AgentAction) => b.created_at.localeCompare(a.created_at) || b.id.localeCompare(a.id);
  const project = query.get("project");
  const rows = all.filter((entry) => !project || entry.project?.id === project).sort(newest);
  const before = query.get("before");
  const from = before ? rows.findIndex((entry) => key(entry) === before) + 1 : 0;
  if (before && !from) return null;
  const page = rows.slice(from, from + limit);
  const ids = [...new Set(all.map((entry) => entry.project?.id).filter((id) => id !== undefined))];
  return {
    entries: page.map((entry) => {
      const now = entry.project && access(entry.project.id);
      if (!now || now.name) return entry;
      const { id, name, state, approval, limit: reached, undone_at, thread_id, created_at, updated_at } = entry;
      return {
        id, name, state, thread_id, created_at, updated_at, turn: 0, title: "", input: {}, hidden: true, project: { id: "", access: now.access },
        ...(approval ? { approval } : {}), ...(reached ? { limit: reached } : {}), ...(undone_at ? { undone_at } : {}),
      };
    }),
    projects: ids.map(access).filter(({ name }) => name),
    ...(from + limit < rows.length ? { next: key(page[page.length - 1]!) } : {}),
  };
}
