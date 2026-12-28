import type { AgentAction } from "./api";
import type { MockResponse } from "./mock";

/*
 * What a demo agent does with the main checkout of a project, following the
 * server (internal/orchestrator/thread_checkout_actions.go): a pull is a card
 * unless the person lets the agent do it, switching and cleaning up always
 * are, and a card whose facts are others by now asks again.
 */

const NAMES = ["pull_branch", "switch_branch", "clean_up_branches"] as const;

/** An action on the main checkout that a demo reply asks for. */
export interface MockCheckoutAction {
  name: (typeof NAMES)[number];
  input: { branch?: string; branches?: string[] };
}

export const isCheckoutAction = (action: { name: string }): action is MockCheckoutAction => (NAMES as readonly string[]).includes(action.name);

export interface MockCheckout {
  repo: string;
  branch: string;
  commit: string;
  base: string;
  /** What keeps it from being moved: changes, a task that works in it. */
  held?: string;
  branches: { name: string; commit: string; checkedOutAt?: string }[];
  /** What the branch follows, and the commits it does not have yet, newest first. */
  upstream?: { name: string; to: string; count: number; commits: { commit: string; subject: string }[] };
}

export interface MockMergedBranch {
  branch: string;
  commit: string;
  worktree?: string;
  tasks: string[];
  /** Why it stays; "" when it can go. */
  block: string;
}

/** What these actions need from the rest of the mock. */
export interface AgentCheckouts {
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  /** The project's main checkout; undefined when its folder is no Git checkout. */
  checkout(projectId: string): MockCheckout | undefined;
  /** Its other branches. */
  others(projectId: string): MockMergedBranch[];
  /** Each does it: the refusal when it cannot. */
  pull(projectId: string): MockResponse | null;
  switchTo(projectId: string, branch: string): MockResponse | null;
  remove(projectId: string, item: MockMergedBranch): string;
}

interface Move {
  repo: string;
  branch: string;
  into?: string;
  from: string;
  to: string;
  upstream?: string;
  count?: number;
  commits?: { commit: string; subject: string }[];
  default_branch?: string;
}
type Item = Omit<MockMergedBranch, "block"> & { left?: string };
interface Cleanup {
  repo: string;
  base: string;
  items: Item[];
  removed?: Item[];
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const itemOf = ({ block: _, ...item }: MockMergedBranch): Item => item;

export function createCheckoutActionsMock(deps: AgentCheckouts) {
  const conflict = (why: string) => deps.fail(409, "conflict", why);

  /** What the action would change, "nothing" with the words for it, or why not. */
  function facts({ name, input }: Pick<AgentAction, "name"> & { input: MockCheckoutAction["input"] }, projectId: string): { shown?: Move | Cleanup; nothing?: string; refused?: string } {
    const at = deps.checkout(projectId);
    if (!at) return { refused: "the folder of this project is not a Git checkout" };
    if (name === "clean_up_branches") {
      const all = deps.others(projectId);
      const named = input.branches ?? [];
      const picked = named.length ? all.filter(({ branch }) => named.includes(branch)) : all.filter(({ block, tasks }) => !block && tasks.length);
      const held = [
        ...picked.filter(({ block }) => block).map(({ branch, block }) => `${branch}: ${block}`),
        ...named.filter((branch) => !picked.some((item) => item.branch === branch)).map((branch) => `${branch}: there is none of that name`),
      ];
      if (held.length) return { refused: `nothing was removed in ${at.repo}. ${held.join(". ")}` };
      if (!picked.length) return { nothing: `There is nothing to clean up: no branch of a finished task has all its work on ${at.base}.` };
      return { shown: { repo: at.repo, base: at.base, items: picked.map(itemOf) } };
    }
    const move = { repo: at.repo, branch: at.branch, from: at.commit };
    if (name === "switch_branch") {
      if (input.branch === at.branch) return { nothing: `${at.branch} is checked out already.` };
      const into = at.branches.find((branch) => branch.name === input.branch);
      if (!into) return { refused: `there is no local branch of that name: ${input.branch}` };
      if (into.checkedOutAt) return { refused: `${into.name} is checked out at ${into.checkedOutAt}` };
      return at.held ? { refused: at.held } : { shown: { ...move, into: into.name, to: into.commit } };
    }
    if (input.branch && input.branch !== at.branch) return { refused: `${at.branch} is checked out there, not ${input.branch}` };
    if (!at.upstream) return { refused: `${at.branch} follows no branch on the Git host` };
    if (!at.upstream.count) return { nothing: `There is nothing to pull: ${at.branch} is up to date with ${at.upstream.name}.` };
    if (at.held) return { refused: at.held };
    const { name: upstream, to, count, commits } = at.upstream;
    return { shown: { ...move, to, upstream, count, commits, ...(at.base !== at.branch ? { default_branch: at.base } : {}) } };
  }

  /** The action's title and what its card shows. */
  function describe({ name, input }: MockCheckoutAction, projectId: string): Pick<AgentAction, "title" | "input"> {
    const { shown } = facts({ name, input }, projectId);
    return { title: deps.checkout(projectId)?.repo.split("/").at(-1) ?? "", input: { ...input, ...(shown ? { shown } : {}) } };
  }

  /** Why the action waits for the person: only a pull can be allowed. */
  const approval = ({ name }: MockCheckoutAction, pulls: boolean, rests: string | undefined) => {
    if (rests === "untrusted") return rests;
    if (name === "pull_branch") return pulls ? undefined : "pulling";
    return name === "switch_branch" ? "switching" : "cleaning";
  };

  /** Removes what the card shows; what changed since stays, and the card asks again about that. */
  function cleanUp(action: AgentAction, projectId: string, was: Cleanup): MockResponse | null {
    const removed = [...(was.removed ?? [])];
    const items: Item[] = [];
    let changed = false;
    for (const item of was.items) {
      const now = deps.others(projectId).find(({ branch }) => branch === item.branch);
      const left = now && (now.block || (now.commit !== item.commit ? "it has another commit than when you were asked" : deps.remove(projectId, now)));
      if (now && left) items.push({ ...itemOf(now), left });
      else removed.push({ ...item, left: undefined });
      changed ||= !left || now?.commit !== item.commit;
    }
    const reasons = items.map(({ branch, left }) => `${branch}: ${left}`).join(". ");
    if (!items.length) Object.assign(action, { state: "done" });
    else if (!changed) return conflict(`nothing was removed. ${reasons}`);
    else {
      action.error = `${removed.length} of ${removed.length + items.length} removed. Still there: ${reasons}`;
      action.input = { ...action.input, shown: { ...was, items, removed } };
    }
    return null;
  }

  /** Carries out an action that is allowed or accepted; the refusal when it cannot. */
  function carryOut(action: AgentAction, projectId: string): MockResponse | null {
    const { name } = action;
    const input = action.input as MockCheckoutAction["input"] & { shown?: Move | Cleanup };
    const was = input.shown;
    delete action.error;
    const settled = () => {
      action.updated_at = deps.nowIso();
      return null;
    };
    if (name === "clean_up_branches" && was) return cleanUp(action, projectId, was as Cleanup) ?? settled();
    const now = facts({ name, input }, projectId);
    if (now.refused) return conflict(now.refused);
    if (now.shown && !same(now.shown, was)) {
      action.input = { ...input, shown: now.shown };
      action.error = "the checkout or its branch has changed since you were asked: look at it again";
      return settled();
    }
    // Nothing left to do: somebody was first.
    const refused = now.nothing ? null : name === "pull_branch" ? deps.pull(projectId) : deps.switchTo(projectId, input.branch ?? "");
    if (refused) return refused;
    action.state = "done";
    return settled();
  }

  return { facts, describe, approval, carryOut };
}
