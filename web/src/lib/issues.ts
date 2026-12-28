import type {
  Issue,
  IssueGroupBy,
  IssuePriority,
  IssueRef,
  IssueStatus,
  IssueTaskSummary,
  IssueViewFilters,
  ListIssuesParams,
  PersonRef,
  TaskStatus,
} from "./api";
import { t } from "../i18n";

/** The workflow in board order. */
export const ISSUE_STATUSES: IssueStatus[] = [
  "triage",
  "deferred",
  "backlog",
  "todo",
  "in_progress",
  "in_review",
  "done",
  "cancelled",
];

/** Board columns; triage and deferred have their own tabs, cancelled only with closed shown. */
export const BOARD_STATUSES: IssueStatus[] = [
  "backlog",
  "todo",
  "in_progress",
  "in_review",
  "done",
  "cancelled",
];

/** Statuses a human sets from a menu, in key order (1–8). */
export const STATUS_CHOICES: IssueStatus[] = [
  "backlog",
  "todo",
  "in_progress",
  "in_review",
  "done",
  "cancelled",
  "triage",
  "deferred",
];

export function issueStatusLabel(status: IssueStatus | string): string {
  switch (status) {
    case "triage":
      return t("issues.status.triage");
    case "deferred":
      return t("issues.status.deferred");
    case "backlog":
      return t("issues.status.backlog");
    case "todo":
      return t("issues.status.todo");
    case "in_progress":
      return t("issues.status.inProgress");
    case "in_review":
      return t("issues.status.inReview");
    case "done":
      return t("issues.status.done");
    case "cancelled":
      return t("issues.status.cancelled");
  }
  return status.replace(/_/g, " ");
}

/** Waits outside the workflow until a person accepts or dismisses it. */
export function isParkedStatus(status: IssueStatus): boolean {
  return status === "triage" || status === "deferred";
}

export function isClosedStatus(status: IssueStatus): boolean {
  return status === "done" || status === "cancelled";
}

/** Priorities in menu order: urgent first, none last (keys 1–5). */
export const PRIORITY_CHOICES: IssuePriority[] = [1, 2, 3, 4, 0];

/** A priority as the keyword a message selects on: urgent, high, medium, low or none. */
export function priorityKeyword(priority: IssuePriority | number): string {
  return ["none", "urgent", "high", "medium", "low"][priority] ?? "none";
}

/** The priority a keyword names; none for any other text. */
export function parsePriority(keyword: string): IssuePriority {
  return PRIORITY_CHOICES.find((priority) => priorityKeyword(priority) === keyword) ?? 0;
}

export function priorityLabel(priority: IssuePriority | number): string {
  switch (priority) {
    case 1:
      return t("issues.priority.urgent");
    case 2:
      return t("issues.priority.high");
    case 3:
      return t("issues.priority.medium");
    case 4:
      return t("issues.priority.low");
  }
  return t("issues.priority.none");
}

/** Sort rank for grouping by priority: urgent, high, medium, low, none. */
export function priorityRank(priority: IssuePriority | number): number {
  return priority >= 1 && priority <= 4 ? priority : 5;
}

/** Task statuses that keep an issue in progress. */
const ACTIVE_TASK: TaskStatus[] = ["queued", "starting", "running", "needs_input", "waiting"];

export function isActiveTask(status: TaskStatus): boolean {
  return ACTIVE_TASK.includes(status);
}

/** A linked task that is still open: active, or settled and waiting for review. */
export function isOpenTask(task: Pick<IssueTaskSummary, "status">): boolean {
  return isActiveTask(task.status) || task.status === "review";
}

/** A user account's id: an issue assigned to a person by name. */
export function isUserAssignee(assignee: string): boolean {
  return assignee.startsWith("usr_");
}

/**
 * True when an assignee names the person reading. Signed in, that is their
 * own account id (the server stores "me" as it); without an account it is
 * "me", the single human of an instance without accounts.
 */
export function isMyAssignee(assignee: string, viewerId?: string | null): boolean {
  return viewerId ? assignee === viewerId : assignee === "me";
}

/**
 * "", "me" or a user id, as the reader reads it. A literal
 * "me" read by a signed-in person was assigned before accounts, or by the
 * operator token: it names the operator, not them.
 */
export function assigneeLabel(
  assignee: string,
  person?: PersonRef,
  viewerId?: string | null,
): string {
  if (!assignee) return t("issues.assignee.unassigned");
  if (isMyAssignee(assignee, viewerId)) return t("issues.assignee.you");
  if (assignee === "me") return t("issues.assignee.operator");
  return person?.name ?? t("issues.assignee.person");
}

/** Keeps the shape the list endpoint wants from a saved view's filters. */
export function filtersToParams(filters: IssueViewFilters): ListIssuesParams {
  return {
    status: filters.status?.length ? filters.status : undefined,
    priority: filters.priority?.length ? filters.priority : undefined,
    label: filters.labels?.length ? filters.labels : undefined,
    assignee: filters.assignee?.length ? filters.assignee : undefined,
    q: filters.q?.trim() || undefined,
  };
}

/** Whether a view's filters narrow anything at all. */
export function hasFilters(filters: IssueViewFilters): boolean {
  return Boolean(
    filters.status?.length ||
      filters.priority?.length ||
      filters.labels?.length ||
      filters.assignee?.length ||
      filters.q?.trim(),
  );
}

/** Stable comparison for "has this view changed since it was saved". */
export function sameFilters(a: IssueViewFilters, b: IssueViewFilters): boolean {
  const norm = (filters: IssueViewFilters) =>
    JSON.stringify({
      status: [...(filters.status ?? [])].sort(),
      priority: [...(filters.priority ?? [])].sort(),
      labels: [...(filters.labels ?? [])].map((label) => label.toLowerCase()).sort(),
      assignee: [...(filters.assignee ?? [])].sort(),
      q: filters.q?.trim() ?? "",
      show_closed: Boolean(filters.show_closed),
    });
  return norm(a) === norm(b);
}

/** Manual rank, then creation: the order the server lists in. */
export function byRank(a: Issue, b: Issue): number {
  if (a.sort_order !== b.sort_order) return a.sort_order - b.sort_order;
  return a.created_at.localeCompare(b.created_at);
}

export interface IssueGroup {
  key: string;
  title: string;
  /** Set when the group is a workflow status (drives its lamp and new-issue default). */
  status?: IssueStatus;
  priority?: IssuePriority;
  issues: Issue[];
}

/**
 * Groups issues for the list. Status groups follow the workflow, priority
 * groups go urgent → none, assignee groups put you first, and an issue with
 * several labels appears under each of them.
 */
export function groupIssues(
  issues: Issue[],
  groupBy: IssueGroupBy,
  statuses: IssueStatus[],
  /** The signed-in person's account id: their issues group as "You". */
  viewerId?: string | null,
): IssueGroup[] {
  const sorted = [...issues].sort(byRank);
  if (groupBy === "none") {
    return [{ key: "all", title: t("issues.group.all"), issues: sorted }];
  }
  if (groupBy === "status") {
    return statuses.map((status) => ({
      key: status,
      title: issueStatusLabel(status),
      status,
      issues: sorted.filter((issue) => issue.status === status),
    }));
  }
  if (groupBy === "priority") {
    return PRIORITY_CHOICES.map((priority) => ({
      key: `p${priority}`,
      title: priorityLabel(priority),
      priority,
      issues: sorted.filter((issue) => issue.priority === priority),
    })).filter((group) => group.issues.length > 0);
  }
  if (groupBy === "assignee") {
    const groups = new Map<string, IssueGroup>();
    const order = (key: string) => (key === "me" ? 0 : key === "" ? 2 : 1);
    for (const issue of sorted) {
      // The reader's own issues group under "me", which a new issue from
      // the group's + prefills and the server stores as their account.
      const key = viewerId && issue.assignee === viewerId ? "me" : issue.assignee;
      let group = groups.get(key);
      if (!group) {
        group = {
          key: `a:${key}`,
          title:
            key === "me" && viewerId
              ? t("issues.assignee.you")
              : assigneeLabel(key, issue.assignee_user, viewerId),
          issues: [],
        };
        groups.set(key, group);
      }
      group.issues.push(issue);
    }
    return [...groups.entries()]
      .sort(
        ([a, groupA], [b, groupB]) =>
          order(a) - order(b) || groupA.title.localeCompare(groupB.title),
      )
      .map(([, group]) => group);
  }
  // label
  const groups = new Map<string, IssueGroup>();
  const none: IssueGroup = { key: "l:", title: t("issues.group.noLabel"), issues: [] };
  for (const issue of sorted) {
    if (!issue.labels.length) {
      none.issues.push(issue);
      continue;
    }
    for (const label of issue.labels) {
      const key = label.toLowerCase();
      let group = groups.get(key);
      if (!group) {
        group = { key: `l:${key}`, title: label, issues: [] };
        groups.set(key, group);
      }
      group.issues.push(issue);
    }
  }
  const named = [...groups.values()].sort((a, b) => a.title.localeCompare(b.title));
  return none.issues.length ? [...named, none] : named;
}

/** A field of an issue as a sentence names it (“Changed the title”). Unknown ones keep their name. */
export function issueFieldLabel(field: string): string {
  switch (field) {
    case "title":
      return t("issueDetail.field.title");
    case "description":
      return t("issueDetail.field.description");
    case "priority":
      return t("issueDetail.field.priority");
    case "labels":
      return t("issueDetail.field.labels");
    case "assignee":
      return t("issueDetail.field.assignee");
    case "parent_id":
      return t("issueDetail.field.parent");
    case "blocked_by":
      return t("issueDetail.field.blockers");
    case "status":
      return t("issueDetail.field.status");
    case "rank":
      return t("issueDetail.field.rank");
  }
  return field;
}

export function issueHref(issue: Pick<IssueRef, "identifier" | "id">): string {
  return `/issues/${encodeURIComponent(issue.identifier || issue.id)}`;
}

/** Splits a free-text label entry on commas; trims, drops empties and duplicates. */
export function parseLabels(input: string, existing: string[] = []): string[] {
  const out = [...existing];
  for (const raw of input.split(",")) {
    const label = raw.trim().slice(0, 40);
    if (!label) continue;
    if (out.some((item) => item.toLowerCase() === label.toLowerCase())) continue;
    out.push(label);
  }
  return out.slice(0, 12);
}

/* ── New-issue defaults ─────────────────────────────────────────────────────
 * The shell owns the New issue dialog and the global `c`. A page that knows
 * better (the Issues page, with a focused group) registers a provider so `c`
 * opens prefilled with that group's status.
 */

export interface NewIssueDefaults {
  status?: IssueStatus;
  priority?: IssuePriority;
  assignee?: string;
  labels?: string[];
  parent_id?: string;
}

let defaultsProvider: (() => NewIssueDefaults | undefined) | null = null;

export function provideNewIssueDefaults(
  provider: () => NewIssueDefaults | undefined,
): () => void {
  defaultsProvider = provider;
  return () => {
    if (defaultsProvider === provider) defaultsProvider = null;
  };
}

export function currentNewIssueDefaults(): NewIssueDefaults | undefined {
  return defaultsProvider?.();
}
