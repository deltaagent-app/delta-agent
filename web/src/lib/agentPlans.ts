import type { AgentMessage, AgentPlan, PlanEdit, PlanIssue, PlanIssueEdit, PlanItem, PlanItemEdit, ServerEvent } from "./api";

/* The outline of a plan (pages/agent/PlanOutline.tsx), by the rules of the
   server (internal/orchestrator/thread_plans.go), which checks each edit again.
   No React and no i18n, so node --test can import it (scripts/agentPlans.test.mjs). */

/** maxPlanItems on the server. */
export const MAX_PLAN_ITEMS = 30;

type Linked = Pick<PlanItem, "id" | "blocked_by">;

const issueEdit = ({ title, description, priority, labels }: PlanIssue): PlanIssueEdit =>
  ({ title, description: description ?? "", priority, labels: labels ?? [] });

const itemEdit = ({ id, blocked_by, difficulty, reason, ...issue }: PlanItemEdit): PlanItemEdit =>
  ({ id, ...issueEdit(issue), blocked_by: blocked_by ?? [], difficulty, reason: reason ?? "" });

/** The plan as an edit made from its revision, with these parts changed. */
export function planEdit(plan: AgentPlan, change: Partial<Omit<PlanEdit, "revision">> = {}): PlanEdit {
  const project = change.new_project ?? plan.new_project;
  return {
    revision: plan.revision,
    parent: issueEdit(change.parent ?? plan.parent),
    items: (change.items ?? plan.items).map(itemEdit),
    ...(project ? { new_project: project } : {}),
  };
}

/**
 * The items without one. The ones that waited for it wait for what it waited
 * for, so that their order stays, as withoutPlanItem on the server.
 */
export function removeItem<T extends Linked>(items: readonly T[], id: string): T[] {
  const gone = items.find((item) => item.id === id);
  return items.filter((item) => item.id !== id).map((item) => {
    if (!item.blocked_by?.includes(id)) return item;
    const kept = item.blocked_by.filter((other) => other !== id);
    const taken = (gone?.blocked_by ?? []).filter((other) => other !== item.id && !kept.includes(other));
    return { ...item, blocked_by: [...kept, ...taken] };
  });
}

/** The items that wait for this one. */
export const waitingFor = <T extends Linked>(items: readonly T[], id: string): T[] => items.filter((item) => item.blocked_by?.includes(id));

/** The items with one a place up (-1) or down (1). */
export function moveItem<T extends Linked>(items: readonly T[], id: string, by: -1 | 1): T[] {
  const from = items.findIndex((item) => item.id === id);
  const to = from + by;
  const out = [...items];
  if (from < 0 || to < 0 || to >= items.length) return out;
  [out[from], out[to]] = [out[to]!, out[from]!];
  return out;
}

/** The items with one put in its place, or at the end when it is new. */
export const putItem = <T extends Linked>(items: readonly T[], item: T): T[] =>
  items.some(({ id }) => id === item.id) ? items.map((other) => (other.id === item.id ? item : other)) : [...items, item];

/** An id no item has. */
export function newItemId(items: readonly Linked[]): string {
  let n = items.length + 1;
  while (items.some(({ id }) => id === `item-${n}`)) n++;
  return `item-${n}`;
}

/**
 * The ids of items that wait for each other, each for the next and the last
 * for the first; null when none do. model.PlanOrder on the server.
 */
export function planCircle(items: readonly Linked[]): string[] | null {
  const at = new Map(items.map((item, index) => [item.id, index]));
  const left = new Set<string>();
  const path: string[] = [];
  const visit = (id: string): string[] | null => {
    if (left.has(id)) return null;
    if (path.includes(id)) return path.slice(path.indexOf(id));
    path.push(id);
    const before = (items[at.get(id)!]!.blocked_by ?? []).filter((other) => at.has(other)).sort((a, b) => at.get(a)! - at.get(b)!);
    for (const other of before) {
      const circle = visit(other);
      if (circle) return circle;
    }
    path.pop();
    left.add(id);
    return null;
  };
  for (const { id } of items) {
    const circle = visit(id);
    if (circle) return circle;
  }
  return null;
}

/** How far the issues of a created plan are, as they are in Work now. */
export function planProgress({ items }: Pick<AgentPlan, "items">): { done: number; count: number } {
  const there = items.filter(({ issue }) => issue && issue.status !== "cancelled");
  return { done: there.filter(({ issue }) => issue?.status === "done").length, count: there.length };
}

/** The issues the plans of a chat show, whose changes the chat has to follow. */
export function planIssues(messages: readonly AgentMessage[]): Set<string> {
  const ids = new Set<string>();
  for (const { plans } of messages) {
    for (const { parent, items } of plans ?? []) {
      for (const { issue_id } of [parent, ...items]) if (issue_id) ids.add(issue_id);
      for (const { wait } of items) for (const { id } of wait?.issues ?? []) ids.add(id);
    }
  }
  return ids;
}

export const changesPlan = (event: Pick<ServerEvent, "type" | "issue_id">, issues: ReadonlySet<string>): boolean =>
  event.type.startsWith("issue.") && issues.has(event.issue_id ?? "");
