import type { AgentAction } from "./api";
import { deleteConfirm, deleteItems, isDeleteList, type DeleteItem, type DeleteProjectInput } from "./deleteActions";
import type { MockResponse } from "./mock";

/* Deleting tasks, issues and projects from a card, as the server handles it
   (internal/orchestrator/thread_delete_actions.go): the facts are read again on
   acceptance, one item that changed stops all of it, and the person may take
   items off a list. mockSensitiveActions.ts asks here. */

export type MockDeleteAction =
  | { name: "delete_tasks" | "delete_issues"; input: { project_id: string; ids: string[]; reason: string } }
  | { name: "delete_project"; input: { project_id: string; reason: string } };

export interface MockDeletes {
  /** An item as it is now, or why it cannot be deleted. */
  item(kind: string, project: string, id: string): DeleteItem | string;
  /** A project as it is now, or why it cannot be deleted. */
  project(id: string): Omit<DeleteProjectInput, "project_id" | "name" | "reason"> | string;
  remove(kind: string, id: string): void;
}

interface Deps extends MockDeletes {
  fail(status: number, code: string, message: string): MockResponse;
  admin(): boolean;
  /** The role may delete tasks and issues. */
  operator(): boolean;
  name(project: string): string;
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

export function createDeleteActionsMock(deps: Deps) {
  const stale = (what: string) => deps.fail(409, "conflict", `${what}. Nothing was deleted. Reject this card and ask the agent again`);
  return {
    /** What the card holds, or why there is none. */
    propose({ name, input }: MockDeleteAction): Pick<AgentAction, "input" | "title" | "confirm"> | string {
      const { project_id, reason } = input;
      const project = deps.name(project_id);
      if (name === "delete_project") {
        const facts = deps.project(project_id);
        return typeof facts === "string" ? facts : { title: project, confirm: project, input: { project_id, name: project, ...facts, reason } };
      }
      const items: DeleteItem[] = [];
      for (const id of new Set(input.ids)) {
        const item = deps.item(name, project_id, id);
        if (typeof item === "string") return item;
        items.push(item);
      }
      if (!items.length) return "there is nothing to delete";
      const only = items.length === 1 ? items[0].name || items[0].title : "";
      const confirm = only || project;
      return {
        title: only || project, input: { project_id, items, left_out: [], confirm, reason },
        ...(items.some((item) => item.unsafe) ? { confirm } : {}),
      };
    },
    /** What keeps the person from accepting it, null when it was deleted. */
    accept(action: AgentAction, typed: unknown, leaveOut: unknown): MockResponse | null {
      const list = isDeleteList(action);
      if (!(list ? deps.operator() : deps.admin())) {
        return deps.fail(403, "role_forbidden", `not allowed for this account: only an ${list ? "operator or an admin can delete these" : "admin can delete a project"}`);
      }
      const out = Array.isArray(leaveOut) ? leaveOut.map(String) : [];
      const items = deleteItems(action.input);
      const kept = items.filter(({ id }) => !out.includes(id));
      if (out.length && (!list || new Set(out).size !== out.length || kept.length !== items.length - out.length || !kept.length)) {
        return deps.fail(400, "invalid_input", "leave_out names items of the list, and not all of them");
      }
      const wanted = deleteConfirm(action, out);
      if (wanted ? String(typed ?? "").trim() !== wanted : typed) {
        return wanted
          ? deps.fail(400, "confirmation_required", "to accept this, type the text on the card exactly as it is shown")
          : deps.fail(400, "invalid_input", "this action asks for no typed confirmation");
      }
      const project = String(action.input.project_id);
      if (!list) {
        const { project_id: _id, name: _name, reason: _reason, ...shown } = action.input;
        const now = deps.project(project);
        if (typeof now === "string") return stale(now);
        if (!same(shown, now)) return stale(`${action.title} is not as this card shows it`);
        deps.remove(action.name, project);
        return null;
      }
      for (const item of kept) {
        const now = deps.item(action.name, project, item.id);
        if (typeof now === "string") return stale(now);
        if (!same(item, now)) return stale(`${item.name || item.title} is not as this card shows it`);
      }
      for (const item of kept) deps.remove(action.name, item.id);
      const left = items.filter(({ id }) => out.includes(id)).map(({ id, name, title }) => ({ id, ...(name ? { name } : {}), title }));
      action.input = { ...action.input, items: kept, left_out: left };
      return null;
    },
  };
}
