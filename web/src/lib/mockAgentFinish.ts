import type { AgentFinish, CheckRun, Task } from "./api";
import type { MockResponse } from "./mock";
import type { AgentBy } from "./mockIssueActions";

/*
 * A demo agent on Autopilot that finishes a task by itself, following the
 * server (internal/orchestrator/thread_finish_action.go): the same conditions
 * in the same order, and a refusal that stays on the task while it is in
 * review. And one that marks a task done because it judges it done, which
 * merges nothing (internal/orchestrator/thread_close_action.go).
 */

/** What the conditions are judged on. */
export interface FinishFacts {
  task: Task;
  /** The task's own branch and the one it goes into; absent without a worktree. */
  branch?: string;
  base?: string;
  protectedBranches: readonly string[];
  /** Work that runs on, or a request that waits. */
  busy: boolean;
  openSubtasks: boolean;
  /** The project's checks that are on, and the last result of each. */
  checks: readonly { id: string; name: string; command: string }[];
  results: readonly CheckRun[];
  /** How many criteria a person confirmed. */
  confirmed: number;
  /** Something in the task's folder is not committed. */
  uncommitted: boolean;
  /** The base branch has commits the task's branch does not hold. */
  baseMoved: boolean;
  /** Its work is in the base branch. */
  merged?: boolean;
  /** It changed files. */
  changed?: boolean;
  /** A person keeps it open after its merge. */
  keptOpen?: boolean;
}

/** model.BranchProtected: * stands for any text, and case does not count. */
export function branchProtected(names: readonly string[], branch: string): boolean {
  return names.some((name) => {
    const pattern = name.split("*").map((part) => part.replace(/[.+?^${}()|[\]\\]/g, "\\$&")).join(".*");
    return new RegExp(`^${pattern}$`, "i").test(branch);
  });
}

type Refusal = Pick<AgentFinish, "reason" | "what" | "base">;

/** The first condition that is not met; the commit to merge when all are. */
export function judgeFinish({ task, branch, base, protectedBranches, busy, openSubtasks, checks, results, confirmed, uncommitted, baseMoved }: FinishFacts): Refusal | { commit: string } {
  if (task.status !== "review" || busy) return { reason: "working" };
  if (task.bake_off_id) return { reason: "compared" };
  if (openSubtasks) return { reason: "subtasks" };
  if (!branch || !base) return { reason: "no_worktree" };
  if (branchProtected(protectedBranches, base)) return { reason: "protected", what: base, base };
  if (!checks.length) return { reason: "no_checks" };
  const last = checks.map((check) => ({ ...check, run: results.find(({ check_id }) => check_id === check.id) }));
  const named = (which: typeof last) => which.map(({ name }) => name).join(", ");
  const missing = last.filter(({ run, command }) => !run || run.command !== command || run.status === "queued" || run.status === "running");
  const failed = last.filter((check) => !missing.includes(check) && check.run?.status !== "passed");
  if (failed.length) return { reason: "check_failed", what: named(failed), base };
  if (missing.length) return { reason: "check_missing", what: named(missing), base };
  const commit = last[0].run?.commit ?? "";
  const unproven = last.filter(({ run }) => run?.tree !== "clean" || !run.commit || run.commit !== commit);
  if (unproven.length) return { reason: "check_unproven", what: named(unproven), base };
  const criteria = task.rubric?.length ?? 0;
  if (confirmed < criteria) return { reason: "rubric", what: `${confirmed}/${criteria}`, base };
  if (uncommitted) return { reason: "uncommitted", base };
  if (baseMoved) return { reason: "base_moved", what: base, base };
  return { commit };
}

/** What the agent reads, as finishRefusal.Error words it. */
function told({ reason, what }: Refusal): string {
  switch (reason) {
    case "working": return "its turn has to be over, with nothing left running in the background and no open question or request";
    case "compared": return "it is one of several attempts at the same work, and a person chooses between those";
    case "subtasks": return "one of its subtasks has not ended";
    case "no_worktree": return "it did not work in a folder and branch of its own with a known base branch";
    case "protected": return `no agent merges into ${what} in this project: that branch is protected`;
    case "no_checks": return "the project has no checks, so nothing shows that the work is right. A person can add checks in the project's settings";
    case "check_failed": return `this check did not pass: ${what}`;
    case "check_missing": return `this check has no result yet for the work as it is now: ${what}`;
    case "check_unproven": return `it is not certain that this check ran on exactly the commit to merge, with nothing uncommitted: ${what}. A person can run the checks again on the task's page`;
    case "uncommitted": return "its folder holds changes that are not committed on its branch";
    case "base_moved": return `${what} has commits that the checked work does not hold`;
    default: return `a person has not confirmed every point of its definition of done since its last turn (${what} confirmed)`;
  }
}

/** What keeps an agent from marking a task done on its judgement, as closeHoldWords says it; nothing when it may. */
export function judgeClose({ task, busy, openSubtasks, confirmed, uncommitted, merged, changed, keptOpen }: FinishFacts, reopened = false): string[] {
  const criteria = task.rubric?.length ?? 0;
  const working = task.status === "needs_input" ? "it waits for an answer or a permission"
    : task.status === "waiting" ? "it has background work or a subtask that is not finished"
    : task.status === "failed" || task.status === "stopped" ? `it is ${task.status}, so its last turn did not end by itself`
    : task.status !== "review" ? `it is ${task.status}, so its work is not finished`
    : busy ? "its last turn is not over: a message, background work or a question is still open" : "";
  return [
    working,
    openSubtasks && "one of its subtasks has not ended",
    confirmed < criteria && `a person has not confirmed every point of its definition of done since its last turn (${confirmed}/${criteria} confirmed)`,
    keptOpen && "a person chose to keep it open after its merge",
    task.bake_off_id && "it is one of several attempts at the same work, and a person chooses between those",
    reopened && "it was marked done before and opened again, so a person decides when it is done",
    !working && uncommitted && "its folder has changes that are not committed on its branch",
    !working && changed && !merged && "its commits are not merged, and it has no merged request",
  ].filter((words) => typeof words === "string" && words !== "") as string[];
}

export function createAgentFinishMock(deps: {
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  facts(id: string): FinishFacts | undefined;
  /** Marks the task done; the answer is the task. */
  done(id: string, finish: AgentFinish): MockResponse;
  changed(id: string): void;
  seed?: Record<string, AgentFinish>;
}) {
  const last = new Map(Object.entries(deps.seed ?? {}));
  /** Tasks that were done before: an agent never closes those again. */
  const ended = new Set([...last].filter(([, { state }]) => state !== "refused").map(([id]) => id));
  return {
    /** Merges the work and marks the task done, or says what is missing. */
    finish(by: AgentBy, id: string): MockResponse {
      const facts = deps.facts(id);
      if (!facts) return deps.fail(404, "not_found", `task ${id} not found`);
      const who = { agent: by.agent, ...(by.actor?.name ? { person: by.actor.name } : {}), at: deps.nowIso() };
      const found = judgeFinish(facts);
      if (!("commit" in found)) {
        if (facts.task.status === "review") last.set(id, { state: "refused", ...who, ...found });
        deps.changed(id);
        return deps.fail(409, "conflict", `nothing was merged now and the task stays in review: ${told(found)}`);
      }
      const criteria = facts.task.rubric?.length;
      const finish: AgentFinish = {
        state: "finished", ...who, merged: true, commit: found.commit, base: facts.base,
        checks: facts.checks.map(({ name }) => name), ...(criteria ? { criteria } : {}),
      };
      last.set(id, finish);
      ended.add(id);
      return deps.done(id, finish);
    },
    /** Why an agent cannot mark the task done on its judgement; undefined when it can. */
    closeRefusal(id: string): string | undefined {
      const facts = deps.facts(id);
      const holds = facts ? judgeClose(facts, ended.has(id)) : [];
      return holds.length ? `it stays open: ${holds.join("; ")}` : undefined;
    },
    /** Marks the task done and merges nothing; ask closeRefusal first. accepted: a person agreed. */
    close(by: AgentBy, id: string, judgement: string, accepted: boolean): MockResponse {
      const facts = deps.facts(id);
      if (!facts) return deps.fail(404, "not_found", `task ${id} not found`);
      const commit = facts.results.find((run) => run.commit)?.commit;
      const criteria = facts.task.rubric?.length;
      const not_passed = facts.checks.filter((check) => facts.results.find(({ check_id }) => check_id === check.id)?.status !== "passed").map(({ name }) => name);
      const finish: AgentFinish = {
        state: "closed", agent: by.agent, ...(by.actor?.name ? { person: by.actor.name } : {}), at: deps.nowIso(), judgement,
        ...(facts.changed ? { evidence: "merged", base: facts.base, ...(commit ? { commit } : {}) } : { evidence: "unchanged" }),
        ...(accepted ? { accepted } : {}), ...(criteria ? { criteria } : {}), ...(not_passed.length ? { not_passed } : {}),
      };
      last.set(id, finish);
      ended.add(id);
      return deps.done(id, finish);
    },
    /** What is still true of the last attempt: a refusal ends with the review it is about. */
    of(id: string, status: Task["status"]): AgentFinish | undefined {
      const finish = last.get(id);
      return finish && status === (finish.state === "refused" ? "review" : "done") ? finish : undefined;
    },
    /** The task went back to work: what was said of the earlier review is over. */
    worked(id: string) {
      last.delete(id);
    },
  };
}
