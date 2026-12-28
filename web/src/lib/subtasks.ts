import { t } from "../i18n";
import type { SubtaskSummary, TaskStatus } from "./api";

/**
 * The states in which a subtask's work is still queued or under way. A
 * subtask in one of them holds its delegating task in waiting; the server
 * keeps the same list (model.OpenSubtaskStatuses).
 */
const OPEN_SUBTASK: ReadonlySet<TaskStatus> = new Set<TaskStatus>([
  "queued",
  "starting",
  "running",
  "needs_input",
  "waiting",
]);

export function isOpenSubtask(status: TaskStatus): boolean {
  return OPEN_SUBTASK.has(status);
}

export function openSubtaskCount(subtasks: SubtaskSummary[] | undefined): number {
  return (subtasks ?? []).filter((sub) => isOpenSubtask(sub.status)).length;
}

/** A subtask lamp is lit while it occupies the line, as the line draws it. */
export function subtaskLampLit(status: TaskStatus): boolean {
  return status !== "queued" && status !== "done" && status !== "stopped";
}

/** The most lamps a family shows at a glance; the tally counts the rest. */
const FAMILY_LAMPS = 8;

/**
 * The subtasks a family's lamps stand for, in delegation order. A family too
 * large for the row shows its open subtasks first, so what is under way is
 * never hidden behind what has ended.
 */
export function familyLamps(subtasks: SubtaskSummary[]): SubtaskSummary[] {
  if (subtasks.length <= FAMILY_LAMPS) return subtasks;
  const shown = new Set(
    [
      ...subtasks.filter((sub) => isOpenSubtask(sub.status)),
      ...subtasks.filter((sub) => !isOpenSubtask(sub.status)),
    ].slice(0, FAMILY_LAMPS),
  );
  return subtasks.filter((sub) => shown.has(sub));
}

/**
 * The most outcomes one handback message carries (the server's
 * maxHandbackSubtasks). A larger family goes back in several messages.
 */
export const MAX_HANDBACK_SUBTASKS = 8;

/** The line's order, so a breakdown reads left to right like the track. */
const LINE_ORDER: TaskStatus[] = [
  "needs_input",
  "running",
  "starting",
  "waiting",
  "queued",
  "review",
  "done",
  "failed",
  "stopped",
];

function stateClause(status: TaskStatus, count: number): string {
  switch (status) {
    case "needs_input":
      return t("subtasks.breakdown.needsInput", { count });
    case "running":
      return t("subtasks.breakdown.running", { count });
    case "starting":
      return t("subtasks.breakdown.starting", { count });
    case "waiting":
      return t("subtasks.breakdown.waiting", { count });
    case "queued":
      return t("subtasks.breakdown.queued", { count });
    case "review":
      return t("subtasks.breakdown.review", { count });
    case "done":
      return t("subtasks.breakdown.done", { count });
    case "failed":
      return t("subtasks.breakdown.failed", { count });
    case "stopped":
      return t("subtasks.breakdown.stopped", { count });
    default:
      return `${count} ${status}`;
  }
}

/** "1 needs input · 2 running · 1 in review": the subtasks per state. */
export function subtaskBreakdown(subtasks: Pick<SubtaskSummary, "status">[]): string {
  const tally = new Map<TaskStatus, number>();
  for (const sub of subtasks) tally.set(sub.status, (tally.get(sub.status) ?? 0) + 1);
  return LINE_ORDER.filter((status) => tally.has(status))
    .map((status) => stateClause(status, tally.get(status) ?? 0))
    .join(" · ");
}

/** "2 subtasks" / "1 subtask". */
export function subtaskNoun(count: number): string {
  return t("subtasks.noun", { count });
}

export type Nested<T> = { item: T; children: Nested<T>[] };

/**
 * A list with each subtask moved under its parent when the parent is in the
 * same list, keeping the list's order otherwise. A subtask whose parent is
 * elsewhere stays a top-level item. Subtasks nest two deep at most; a parent
 * cycle in bad data is cut instead of dropping its members.
 */
export function nestUnderParents<T>(
  items: T[],
  idOf: (item: T) => string,
  parentOf: (item: T) => string | undefined,
): Nested<T>[] {
  const present = new Set(items.map(idOf));
  const nestedParent = (item: T): string | undefined => {
    const parent = parentOf(item);
    return parent && parent !== idOf(item) && present.has(parent) ? parent : undefined;
  };
  const children = new Map<string, T[]>();
  for (const item of items) {
    const parent = nestedParent(item);
    if (parent) children.set(parent, [...(children.get(parent) ?? []), item]);
  }
  const placed = new Set<string>();
  const build = (item: T): Nested<T> => {
    placed.add(idOf(item));
    return {
      item,
      children: (children.get(idOf(item)) ?? [])
        .filter((child) => !placed.has(idOf(child)))
        .map(build),
    };
  };
  const roots = items.filter((item) => !nestedParent(item)).map(build);
  // Members of a parent cycle have no root above them: list them flat.
  for (const item of items) {
    if (!placed.has(idOf(item))) roots.push(build(item));
  }
  return roots;
}

/**
 * The tree drawn left of a nested row: per ancestor level a line that passes
 * on to a later sibling ("pass") or has ended ("none"), then this row's own
 * branch: a tee when a sibling follows, an elbow when it is the last.
 */
export type TreeGuide = "pass" | "none" | "tee" | "elbow";

/** One row of a list drawn as a tree. `stem` is set on a row with children. */
export type TreeRow<T> = { item: T; guides: TreeGuide[]; stem: boolean };

/**
 * nestUnderParents flattened back into rows in visual order: each parent,
 * then its subtasks, each row with the lines that tie it to its parent.
 */
export function treeRows<T>(
  items: T[],
  idOf: (item: T) => string,
  parentOf: (item: T) => string | undefined,
): TreeRow<T>[] {
  const rows: TreeRow<T>[] = [];
  const walk = (node: Nested<T>, guides: TreeGuide[]) => {
    rows.push({ item: node.item, guides, stem: node.children.length > 0 });
    const carry = guides.map((guide): TreeGuide =>
      guide === "tee" || guide === "pass" ? "pass" : "none",
    );
    node.children.forEach((child, index) =>
      walk(child, [...carry, index === node.children.length - 1 ? "elbow" : "tee"]),
    );
  };
  for (const root of nestUnderParents(items, idOf, parentOf)) walk(root, []);
  return rows;
}
