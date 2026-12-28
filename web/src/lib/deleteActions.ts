import type { AgentAction } from "./api";

/* What the cards of delete_tasks, delete_issues and delete_project hold
   (internal/orchestrator/thread_delete_facts.go and thread_delete_actions.go). */

/** A branch that a deleted thing worked on. It stays in Git. */
export interface DeletedBranch {
  /** "" for work on no branch. */
  name: string;
  base?: string;
  state: "merged" | "unmerged" | "gone" | "unknown";
  commit?: string;
  commits?: number;
  /** A folder that stays on disk; dirty with changes that were never committed. */
  worktree?: string;
  dirty?: boolean;
}

export interface DeleteRef {
  id: string;
  name?: string;
  title: string;
  open?: boolean;
}

export interface DeleteItem extends DeleteRef {
  status: string;
  comments?: number;
  sub_issues?: DeleteRef[];
  tasks?: DeleteRef[];
  external?: string;
  branches?: DeletedBranch[];
  unread_tasks?: number;
  /** It has work that is not merged, or may have. */
  unsafe: boolean;
}

export interface DeleteListInput {
  project_id: string;
  items: DeleteItem[];
  left_out: DeleteRef[];
  confirm: string;
  reason: string;
}

export interface DeleteProjectInput {
  project_id: string;
  name: string;
  /** What goes, counted by kind; a kind there is none of is absent. */
  contents: Record<string, number>;
  folder: string;
  runner?: string;
  pool?: boolean;
  branches?: DeletedBranch[];
  more_branches?: number;
  unread?: boolean;
  reason: string;
}

const LISTS = ["delete_tasks", "delete_issues"];

export const isDeleteList = ({ name }: { name: string }) => LISTS.includes(name);
export const isDeleteAction = ({ name }: { name: string }) => name === "delete_project" || isDeleteList({ name });

/** The items of a card, or none when its texts are kept from this person. */
export function deleteItems(input: Record<string, unknown>): DeleteItem[] {
  return Array.isArray(input.items) ? (input.items as DeleteItem[]) : [];
}

/**
 * What the person still has to type once these are left out: a list asks only
 * while an item that stays on it has work that is not merged, or may have.
 */
export function deleteConfirm(action: Pick<AgentAction, "name" | "input" | "confirm">, leftOut: readonly string[]): string | undefined {
  if (!isDeleteList(action)) return action.confirm;
  const asks = deleteItems(action.input).some((item) => item.unsafe && !leftOut.includes(item.id));
  return asks ? action.confirm : undefined;
}
