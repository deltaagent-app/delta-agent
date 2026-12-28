import type { AgentMessage, MergeFollow, PullRequestStatus, PullRequestTarget, RequestProvider, Task, TaskBranch, TaskMerge } from "./api";
import type { taskMerge } from "./taskDone";

/* What a finished task's card in an Agent chat leads with: its pull or merge
   request, and after the merge what the agent makes of it
   (pages/agent/TaskRequest.tsx). No React and no i18n, so node --test can
   import it (scripts/taskRequest.test.mjs). */

/** Where the work of a finished task goes next. */
export type RequestStep =
  /** Nothing to request, or no Git connection that can: merge here and mark done, as without a Git host. */
  | { kind: "plain" }
  /** Not known yet: the card offers neither, so that nothing jumps under a click. */
  | { kind: "loading" }
  /** A request takes commits only, and something is not committed. */
  | { kind: "commit" }
  /** No request yet, or only one that is over: closed without a merge, or merged before the last commit. */
  | { kind: "open"; earlier: "closed" | "merged" | null }
  /** The person reviews and merges on the Git host. */
  | { kind: "review"; approved: boolean; update: "now" | "maybe" | null }
  /** Merged there. `differs`: the branch ends at another commit than the request did, and it is not known to be a later one. */
  | { kind: "merged"; differs: boolean };

/** The provider a request can be opened on: the first of `wanted` that the machine is set up for. */
export function openableOn(
  target: Pick<PullRequestTarget, "providers"> | null,
  hasDestination: boolean,
  wanted: readonly (RequestProvider | undefined)[],
): RequestProvider | undefined {
  if (!target || !hasDestination) return undefined;
  return wanted.find((provider) => target.providers.some((item) => item.provider === provider && item.installed));
}

/** The request of a task's branch: the one recorded, else one Delta Agent found merged on the host. */
export const requestURL = ({ run, merge_follow }: Pick<Task, "run" | "merge_follow">): string | undefined =>
  run?.pr_url || merge_follow?.merge?.url;

export function requestStep({ task, merge, branch, branchKnown, targetKnown, provider, status }: {
  task: Pick<Task, "status" | "question" | "run" | "merge_follow">;
  merge: Pick<ReturnType<typeof taskMerge>, "uncommitted">;
  branch: TaskBranch["branch"] | undefined;
  branchKnown: boolean;
  /** Whether it is known what a request would use. */
  targetKnown: boolean;
  /** Where one can be opened (openableOn). */
  provider: RequestProvider | undefined;
  /** What the Git host says of the recorded request, once it was read. */
  status: Pick<PullRequestStatus, "url" | "state" | "draft" | "review" | "head_commit" | "merged_at" | "error"> | undefined;
}): RequestStep {
  if (task.question || (task.status !== "review" && task.status !== "done")) return { kind: "plain" };
  const url = requestURL(task);
  const noticed: TaskMerge | undefined = task.merge_follow?.merge;
  const host = status && status.url === url && !status.error ? status : undefined;
  const beyond = (commit: string | undefined) => Boolean(branch && !branch.merged && commit && branch.head !== commit);
  const seen = noticed?.url === url ? noticed : undefined;
  const merged = Boolean(url) && (seen !== undefined || host?.state === "merged");
  if (merged) {
    const at = seen?.merged_at ?? host?.merged_at;
    const differs = beyond(seen ? seen.commit : host?.head_commit);
    // A commit made after the merge is new work, which wants a request of its
    // own. Without that the branch can also be behind what the host merged.
    const since = differs && at && branch?.committed_at && Date.parse(branch.committed_at) > Date.parse(at);
    if (!since) return { kind: "merged", differs };
  }
  if (!branchKnown) return { kind: "loading" };
  const closed = Boolean(url) && host?.state === "closed";
  // Work that is on the base already leaves nothing to request. A request the
  // host still calls open keeps its link all the same, and so does one that
  // nothing is known of: it can be open.
  const onBase = Boolean(branch?.merged);
  if (url && !closed && !merged && (host?.state === "open" || !onBase)) {
    return {
      kind: "review",
      approved: host?.review === "approved" && !host.draft,
      update: !branch || onBase ? null : host?.head_commit ? (beyond(host.head_commit) ? "now" : null) : "maybe",
    };
  }
  if (!branch || (onBase && !merge.uncommitted)) return { kind: "plain" };
  if (!targetKnown) return { kind: "loading" };
  if (!provider) return { kind: "plain" };
  if (merge.uncommitted) return { kind: "commit" };
  return { kind: "open", earlier: closed ? "closed" : merged ? "merged" : null };
}

/** What the thread's agent made of a task after its request was merged; `turn` is where it says so. */
export interface MergeCheck {
  state: "checking" | "proposed" | "left" | "failed";
  turn: number;
}

/**
 * The last word of the agent on each task whose merge it was told: from the
 * automatic turn about it, or from a later close_task on that task. A task
 * that is not in it was not told of yet.
 */
export function mergeChecks(messages: readonly Pick<AgentMessage, "seq" | "role" | "state" | "follow_up" | "actions">[]): Record<string, MergeCheck> {
  const checks: Record<string, MergeCheck> = {};
  for (const { seq, role, state, follow_up, actions = [] } of messages) {
    if (role !== "user") continue;
    for (const { id, event } of follow_up?.tasks ?? []) {
      if (event !== "merged") continue;
      checks[id] = { turn: seq, state: state === "pending" ? "checking" : state === "completed" ? "left" : "failed" };
    }
    for (const action of actions) {
      const id = action.name === "close_task" ? action.tasks?.[0]?.id : undefined;
      if (!id || !checks[id]) continue;
      checks[id] = { turn: seq, state: action.state === "waiting" ? "proposed" : action.state === "running" ? "checking" : "left" };
    }
  }
  return checks;
}

/** How long after a merge the agent is still expected to hear of it by itself. */
const HEARD_WITHIN_MS = 10 * 60_000;

/** What the card says after the merge: "kept" by a person, "checking", "proposed", "left" open, "failed" to check, "held" back, or "unasked". */
export type AfterMerge = "kept" | "held" | "unasked" | MergeCheck["state"];

export function afterMerge({ follow, mergedAt, check, held, now }: {
  follow: Pick<MergeFollow, "keep_open"> | undefined;
  mergedAt: string | undefined;
  check: MergeCheck | undefined;
  /** The thread's agent goes on by nothing now: a limit, a pause, an archived thread. */
  held: boolean;
  now: number;
}): AfterMerge {
  if (follow?.keep_open) return "kept";
  if (check) return check.state;
  if (held) return "held";
  return mergedAt && now - Date.parse(mergedAt) < HEARD_WITHIN_MS ? "checking" : "unasked";
}
