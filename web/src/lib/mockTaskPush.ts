import type { ActionRequest } from "./api";

/*
 * What a demo push sends out and what holds it back, following the server
 * (internal/orchestrator/publish.go). Nothing leaves the page.
 */

export interface PushFacts {
  status: string;
  /** What a task in needs_input waits for. */
  asks?: "permission" | "question";
  /** A message, background work or a request that is still open. */
  busy: boolean;
  branch?: string;
  base?: string;
  protectedBranch: boolean;
  uncommitted: boolean;
  conflicts: boolean;
  /** The host with the repository's path on it. */
  host: string;
  provider: string;
  commits: { commit: string; subject: string }[];
  /** How many of those the host does not have yet. */
  unpushed: number;
  /** The open request of the branch. */
  request?: string;
}

/** Why the branch cannot be pushed now, as the server says it; undefined when it can. */
export function pushRefusal(facts: PushFacts, draft: boolean): string | undefined {
  const { status } = facts;
  const holds = [
    status === "queued" ? "it has not started yet"
      : status === "starting" || status === "running" ? "it is still working"
      : status === "waiting" ? "it has background work or a subtask that is not finished"
      : facts.asks === "permission" ? "it has an open permission request"
      : facts.asks === "question" ? "it has an open question"
      : status === "needs_input" ? "it waits for an answer from the person"
      : facts.busy ? "its last turn is not over: a message, background work or a question is still open" : "",
    !facts.branch && "it has no branch of its own",
    facts.protectedBranch && `${facts.branch} is a protected branch of this project`,
    facts.uncommitted && "its folder has changes that are not committed",
    facts.conflicts && !draft && !facts.request && `it conflicts with ${facts.base}, so its request can only be a draft for now`,
  ].filter((words): words is string => Boolean(words));
  if (holds.length) return `it was not pushed: ${holds.join("; ")}`;
  return facts.request && !facts.unpushed ? `there is nothing to push: every commit is on the Git host, in the open request ${facts.request}` : undefined;
}

/** What the card shows of it. */
export const pushShown = ({ branch, base, host, provider, commits, unpushed, request, conflicts }: PushFacts, draft: boolean) => ({
  branch, target: base, host, provider, commit: commits[0]?.commit, count: unpushed, commits: commits.slice(0, unpushed),
  ...(request ? { request } : draft ? { draft } : {}), ...(conflicts ? { conflicts } : {}),
});

/** What the push made of it, at the address of its request. */
export const pushedTo = ({ branch, base, provider, unpushed, request, conflicts }: PushFacts, url: string, draft: boolean): ActionRequest => ({
  url, provider, branch, target_branch: base, commits: unpushed,
  ...(request ? { existing: true } : draft ? { draft } : {}), ...(conflicts ? { conflicts } : {}),
});
