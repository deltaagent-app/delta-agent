/*
 * Mock of the branches view (GET /api/branches, POST /api/branches/merge|pr|
 * cleanup|cleanup-merged, GET /api/branches/pr) and of a task's branch (GET
 * /api/tasks/{id}/branch). Worktree tasks' branches are derived from the task
 * fixtures and follow their worktree state; the rest are seeded here: a
 * shared-checkout branch a task worked on, branches a human made, a merged
 * branch whose worktree is still around, a squash-merged branch whose commits
 * never reached the base, a missing worktree and a detached one. Merges, requests and cleanups change this state in place.
 */
import type {
  BranchCheckout,
  BranchCleanupItem,
  BranchCleanupMergedResult,
  BranchCleanupOutcome,
  BranchCleanupResult,
  BranchReport,
  BranchTask,
  GitBranch,
  MergeResult,
  PullRequestResult,
  PullRequestTarget,
  RepoBranches,
  RequestProvider,
  Run,
  ServerEventType,
  Task,
  TaskBranch,
} from "./api";
import { bulkCleanupBlock } from "./branches";
import type { MockResponse } from "./mock";
import { providerOfRequestURL } from "./requestProvider";

interface BranchRecord {
  task: Task;
  run: Run | null;
}

interface WorktreeState {
  dirty: boolean;
  removed?: boolean;
  merged?: boolean;
  conflict?: boolean;
}

export interface BranchesMockDeps {
  /** The project every fixture belongs to. */
  projectId: string;
  records: Map<string, BranchRecord>;
  worktreeFixture(taskId: string): WorktreeState | undefined;
  /** The project's own folder first, then the repositories its tasks used. */
  repos: string[];
  /** The fixture branches' worktree root. */
  worktreeRoot: string;
  minutesAgo(minutes: number): string;
  nowIso(): string;
  emit(type: ServerEventType, taskId?: string): void;
  /** A status line on the task's conversation, as the server's timeline row. */
  note(taskId: string, text: string): void;
  requestTarget(repo: string): PullRequestTarget;
  resolveRequest(repo: string, input: Record<string, unknown>): { provider: RequestProvider; remoteURL: string } | MockResponse;
  requestURL(remoteURL: string, provider: RequestProvider): string;
  /** Remote runners' names by id: a task run there lists its repository on that runner. */
  runners?: Record<string, string>;
}

export interface BranchesMock {
  route(
    method: string,
    pathname: string,
    search: URLSearchParams,
    body: unknown,
  ): MockResponse | null;
  /** GET /api/tasks/{id}/branch. */
  taskBranch(record: BranchRecord): MockResponse;
  /** POST /api/tasks/{id}/merge for a task that worked in the shared checkout. */
  mergeTaskBranch(record: BranchRecord): MockResponse;
}

interface MockGitBranch {
  repo: string;
  /** "" for a worktree on a detached HEAD. */
  name: string;
  head: string;
  subject: string;
  committed_at: string;
  ahead: number;
  behind: number;
  upstream?: string;
  checkout?: BranchCheckout;
  pr_url?: string;
  /** A worktree task whose fixture owns this checkout's state. */
  taskId?: string;
  /** Merging hits a conflict. */
  conflict?: boolean;
  /** Squash- or rebase-merged: the commits are ahead, their changes on the base. */
  patchMerged?: boolean;
}

interface RepoState {
  /** The repository's identity: its path, prefixed by its runner for one on a runner. */
  key: string;
  path: string;
  runner_id?: string;
  runner?: string;
  /** Branch checked out in the main checkout. */
  current: string;
  default_base: string;
  /** The main checkout has uncommitted changes. */
  dirty?: boolean;
  /** Local branches that are not listed rows (the bases). */
  bases: string[];
  /** Linked worktrees that have one of the bases checked out, by branch. */
  baseWorktrees?: Record<string, BranchCheckout>;
  error?: string;
}

const DEFAULT_BASE = "main";

/** A repository's identity, as the server keys it: a runner's path never meets this server's. */
function repoKey(runnerId: string | undefined, path: string): string {
  return runnerId ? `${runnerId}\u0000${path}` : path;
}

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function bodyObject(body: unknown): Record<string, unknown> {
  return body && typeof body === "object" ? (body as Record<string, unknown>) : {};
}

function text(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

/** A stable fake commit id for a label. */
function fakeSha(label: string): string {
  let hash = 2166136261;
  let out = "";
  for (let round = 0; out.length < 40; round += 1) {
    for (const char of `${label}:${round}`) {
      hash ^= char.charCodeAt(0);
      hash = Math.imul(hash, 16777619) >>> 0;
    }
    out += hash.toString(16).padStart(8, "0");
  }
  return out.slice(0, 40);
}

function seedNumber(label: string, mod: number): number {
  return parseInt(fakeSha(label).slice(0, 6), 16) % mod;
}

export function createBranchesMock(deps: BranchesMockDeps): BranchesMock {
  const [atlas, pulse, orbit] = deps.repos;
  const repoStates = new Map<string, RepoState>();
  for (const path of deps.repos) {
    repoStates.set(path, { key: path, path, current: DEFAULT_BASE, default_base: DEFAULT_BASE, bases: [DEFAULT_BASE] });
  }
  // A task run on a remote runner lists its repository there, as its own row.
  for (const record of deps.records.values()) {
    const runnerId = record.run?.runner_id;
    if (!runnerId || !record.run?.worktree_path) continue;
    const key = repoKey(runnerId, record.task.repo_path);
    if (repoStates.has(key)) continue;
    repoStates.set(key, {
      key,
      path: record.task.repo_path,
      runner_id: runnerId,
      runner: deps.runners?.[runnerId] ?? runnerId,
      current: DEFAULT_BASE,
      default_base: DEFAULT_BASE,
      bases: [DEFAULT_BASE],
    });
  }
  // pulse-web's main checkout is on the Redis task's branch (with uncommitted
  // changes), so merges into main there are written without a checkout;
  // develop is checked out in a linked worktree that is dirty, so merges into
  // it are refused. atlas-api and orbit-cli sit on main.
  const pulseState = pulse ? repoStates.get(pulse) : undefined;
  if (pulseState) {
    pulseState.current = "jules/redis-sessions";
    pulseState.dirty = true;
    pulseState.bases.push("develop");
    pulseState.baseWorktrees = { develop: { path: `${pulse}-develop`, dirty: true } };
  }

  let seeded: MockGitBranch[] | null = null;

  const branches = (): MockGitBranch[] => {
    if (seeded) return seeded;
    const list: MockGitBranch[] = [];
    // Every worktree task's branch, following its fixture.
    for (const record of deps.records.values()) {
      const run = record.run;
      if (!run?.branch || !run.worktree_path) continue;
      const repo = repoKey(run.runner_id, record.task.repo_path);
      const label = `${repo}:${run.branch}`;
      list.push({
        repo,
        name: run.branch,
        head: fakeSha(label),
        subject: record.task.title,
        committed_at: run.last_activity_at ?? run.started_at ?? deps.nowIso(),
        // What answers a question commits nothing.
        ahead: record.task.question ? 0 : 1 + seedNumber(label, 5),
        behind: seedNumber(`${label}:behind`, 4),
        upstream: run.pr_url ? `origin/${run.branch}` : undefined,
        checkout: { path: run.worktree_path, platform: true },
        taskId: record.task.id,
      });
    }
    if (atlas) {
      list.push(
        {
          repo: atlas,
          name: "docs/oauth-callback-errors",
          head: fakeSha("atlas:docs"),
          subject: "docs: table of typed OAuth callback error codes",
          committed_at: deps.minutesAgo(11),
          ahead: 2,
          behind: 0,
        },
        {
          repo: atlas,
          name: "sam/try-otel-exporter",
          head: fakeSha("atlas:otel"),
          subject: "wip: OTLP exporter behind a flag",
          committed_at: deps.minutesAgo(60 * 26),
          ahead: 3,
          behind: 14,
          upstream: "origin/sam/try-otel-exporter",
          conflict: true,
        },
        {
          repo: atlas,
          name: "rate-limit-headers-01JCK2QD",
          head: fakeSha("atlas:ratelimit"),
          subject: "Send RateLimit-* headers on 429 responses",
          committed_at: deps.minutesAgo(60 * 50),
          ahead: 0,
          behind: 6,
          checkout: { path: `${deps.worktreeRoot}/tsk_01JCK2QDWX4N8R6T0V2Y5B7E9G`, platform: true },
          pr_url: "https://git.acme.internal/api/atlas-api/-/merge_requests/212",
        },
        {
          repo: atlas,
          name: "sam/retry-full-jitter",
          head: fakeSha("atlas:jitter"),
          subject: "retry: full jitter on the backoff",
          committed_at: deps.minutesAgo(60 * 30),
          ahead: 3,
          behind: 9,
          upstream: "origin/sam/retry-full-jitter",
          patchMerged: true,
        },
        {
          repo: atlas,
          name: "release/2026.11",
          head: fakeSha("atlas:release"),
          subject: "Release 2026.11",
          committed_at: deps.minutesAgo(60 * 24 * 6),
          ahead: 0,
          behind: 21,
          upstream: "origin/release/2026.11",
        },
        {
          repo: atlas,
          name: "",
          head: fakeSha("atlas:bisect"),
          subject: "Revert \"retry: add full jitter\"",
          committed_at: deps.minutesAgo(60 * 3),
          ahead: 1,
          behind: 2,
          checkout: { path: "/home/dev/Documents/dev/atlas-api-bisect", dirty: true },
        },
      );
    }
    if (pulse) {
      list.push(
        {
          repo: pulse,
          name: "jules/redis-sessions",
          head: fakeSha("pulse:redis"),
          subject: "sessions: Redis store behind SessionStore",
          committed_at: deps.minutesAgo(8),
          ahead: 4,
          behind: 1,
          upstream: "origin/jules/redis-sessions",
          checkout: { path: pulse, main: true, dirty: true },
        },
        {
          repo: pulse,
          name: "old-spike-01JC9F2A",
          head: fakeSha("pulse:spike"),
          subject: "spike: server components for the billing page",
          committed_at: deps.minutesAgo(60 * 24 * 12),
          ahead: 3,
          behind: 40,
          checkout: { path: `${deps.worktreeRoot}/tsk_01JC9F2AQ7M3K5N8P0R2T4V6X8`, platform: true, missing: true },
        },
      );
    }
    if (orbit) {
      list.push({
        repo: orbit,
        name: "kai/completion-scripts",
        head: fakeSha("orbit:completion"),
        subject: "Generate bash, zsh and fish completion scripts",
        committed_at: deps.minutesAgo(60 * 5),
        ahead: 4,
        behind: 0,
        checkout: { path: "/home/dev/Documents/dev/orbit-cli-completions" },
      });
    }
    seeded = list;
    return list;
  };

  /** The checkout as it is now: a worktree task's fixture decides it. */
  const checkoutOf = (entry: MockGitBranch): BranchCheckout | undefined => {
    if (!entry.taskId) return entry.checkout;
    const fixture = deps.worktreeFixture(entry.taskId);
    if (!entry.checkout || !fixture || fixture.removed) return undefined;
    return { ...entry.checkout, dirty: fixture.dirty || undefined };
  };

  /**
   * The checkout a merge into base runs in, as the server picks it: the one
   * that has base checked out and still exists (the main checkout first).
   * Undefined when base is checked out nowhere: a merge moves only the ref.
   */
  const baseCheckoutOf = (state: RepoState, base: string): BranchCheckout | undefined => {
    const row = branches().find((entry) => entry.repo === state.key && entry.name === base);
    const checkout =
      state.current === base
        ? { path: state.path, main: true, dirty: state.dirty || undefined }
        : ((row ? checkoutOf(row) : undefined) ?? state.baseWorktrees?.[base]);
    return checkout && !checkout.missing ? checkout : undefined;
  };

  const aheadOf = (entry: MockGitBranch): number => {
    if (entry.taskId && deps.worktreeFixture(entry.taskId)?.merged) return 0;
    return entry.ahead;
  };

  const ownersOf = (entry: MockGitBranch): BranchRecord[] => {
    const owners: BranchRecord[] = [];
    for (const record of deps.records.values()) {
      const run = record.run;
      if (!run || repoKey(run.runner_id, record.task.repo_path) !== entry.repo) continue;
      const matches = entry.name
        ? run.branch === entry.name || (!run.worktree_path && run.checkout_branch === entry.name)
        : Boolean(run.worktree_path) && run.worktree_path === entry.checkout?.path;
      if (matches) owners.push(record);
    }
    return owners.sort((a, b) => (b.run?.started_at ?? "").localeCompare(a.run?.started_at ?? ""));
  };

  const view = (entry: MockGitBranch): GitBranch => {
    const owners = ownersOf(entry);
    const tasks: BranchTask[] = owners.map((record) => ({
      id: record.task.id,
      title: record.task.title,
      status: record.task.status,
      run_id: record.run?.id ?? "",
      isolated: Boolean(record.run?.worktree_path),
      issue_id: record.task.issue_id,
    }));
    const ahead = aheadOf(entry);
    const checkout = checkoutOf(entry);
    const mergedBy = ahead === 0 ? "ancestry" : entry.patchMerged ? "patch" : undefined;
    return {
      name: entry.name,
      head: entry.head,
      subject: entry.subject,
      committed_at: entry.committed_at,
      merged: Boolean(mergedBy),
      merged_by: mergedBy,
      ahead,
      behind: entry.behind,
      upstream: entry.upstream,
      push_state: entry.upstream ? "pushed" : "unknown",
      push_ref: entry.upstream,
      checkout,
      pr_url: owners.find((record) => record.run?.pr_url)?.run?.pr_url ?? entry.pr_url,
      tasks,
    };
  };

  const repoView = (state: RepoState, base: string): RepoBranches => {
    const rows = branches().filter((entry) => entry.repo === state.key);
    const names = rows.map((entry) => entry.name).filter(Boolean);
    const local = Array.from(new Set([...state.bases, ...names])).sort((a, b) => a.localeCompare(b));
    const target = base && local.includes(base) ? base : state.default_base;
    return {
      path: state.path,
      runner_id: state.runner_id,
      runner: state.runner,
      base: target,
      default_base: state.default_base,
      base_head: fakeSha(`${state.path}:${target}`),
      current: state.current,
      base_checkout: state.error ? undefined : baseCheckoutOf(state, target),
      local_branches: local,
      branches: rows.filter((entry) => entry.name !== target).map(view),
      error: state.error,
    };
  };

  const findEntry = (repo: string, branch: string, worktree = ""): MockGitBranch | undefined =>
    branches().find((entry) =>
      branch ? entry.repo === repo && entry.name === branch : entry.repo === repo && entry.checkout?.path === worktree,
    );

  const activeOwner = (entry: MockGitBranch): BranchRecord | undefined =>
    ownersOf(entry).find((record) =>
      ["queued", "starting", "running", "needs_input"].includes(record.task.status),
    );

  const liveOwner = (entry: MockGitBranch): BranchRecord | undefined =>
    ownersOf(entry).find(
      (record) =>
        record.task.status === "queued" ||
        ["starting", "running", "needs_input"].includes(record.task.status) ||
        (record.run !== null && record.run.status !== "ended"),
    );

  /**
   * Removes entry's worktree and/or deletes it once every refusal passed; the
   * shared body of the single and the bulk cleanup.
   */
  const removeEntry = (
    entry: MockGitBranch,
    removeWorktree: boolean,
    deleteBranch: boolean,
  ): BranchCleanupResult => {
    const result: BranchCleanupResult = {
      worktree_removed: false,
      branch_deleted: false,
      branch: entry.name || undefined,
    };
    const checkout = checkoutOf(entry);
    const owners = ownersOf(entry);
    if (removeWorktree && checkout) {
      if (entry.taskId) {
        const fixture = deps.worktreeFixture(entry.taskId);
        if (fixture) fixture.removed = true;
      }
      entry.checkout = undefined;
      result.worktree_removed = true;
      result.worktree_path = checkout.path;
      for (const owner of owners) deps.note(owner.task.id, `Removed the worktree at ${checkout.path}.`);
    }
    if (deleteBranch) {
      const list = branches();
      list.splice(list.indexOf(entry), 1);
      result.branch_deleted = true;
      result.deleted_head = entry.head;
      for (const owner of owners) {
        deps.note(owner.task.id, `Deleted branch ${entry.name} (was ${entry.head.slice(0, 8)}).`);
      }
    } else if (!entry.name && result.worktree_removed) {
      // A detached worktree is only its checkout: gone with it.
      const list = branches();
      list.splice(list.indexOf(entry), 1);
    }
    for (const owner of owners) deps.emit("task.updated", owner.task.id);
    return result;
  };

  /** Merges entry into base; the shared body of the task and branch merges. */
  const merge = (state: RepoState, entry: MockGitBranch, base: string): MockResponse => {
    const busy = activeOwner(entry);
    if (busy) {
      return fail(
        409,
        "illegal_transition",
        `task ${busy.task.id} (${busy.task.title}) is still working on this branch; stop it or let its turn settle before merging`,
      );
    }
    if (aheadOf(entry) === 0) {
      const none: MergeResult = {
        merged: true,
        branch: entry.name,
        base_branch: base,
        commit: fakeSha(`${state.path}:${base}`),
        method: "none",
        already_merged: true,
      };
      return { status: 200, body: none };
    }
    const checkout = baseCheckoutOf(state, base);
    // A dirty base checkout keeps its changes: the mock's branches never touch
    // the dirty files, so the merge goes ahead (the server refuses one that does).
    const fixture = entry.taskId ? deps.worktreeFixture(entry.taskId) : undefined;
    if (entry.conflict || fixture?.conflict) {
      return fail(
        409,
        "merge_conflict",
        `merge conflict merging ${entry.name} into ${base} (internal/telemetry/exporter.go); nothing was changed`,
      );
    }
    entry.ahead = 0;
    if (fixture) fixture.merged = true;
    const commit = fakeSha(`${state.path}:${base}:${deps.nowIso()}`);
    for (const owner of ownersOf(entry)) {
      deps.note(owner.task.id, `Merged ${entry.name} into ${base}.`);
      deps.emit("task.updated", owner.task.id);
    }
    const result: MergeResult = {
      merged: true,
      branch: entry.name,
      base_branch: base,
      commit,
      method: checkout ? "checkout" : "ref",
      checkout: checkout?.path,
    };
    return { status: 200, body: result };
  };

  const resolve = (
    runnerId: string,
    repo: string,
    branch: string,
    worktree = "",
  ): { state: RepoState; entry: MockGitBranch } | MockResponse => {
    const state = repoStates.get(repoKey(runnerId, repo));
    if (!state) {
      return fail(
        400,
        "invalid_input",
        `${repo || "repo"} is not a repository of this project${runnerId ? ` on runner ${runnerId}` : ""}`,
      );
    }
    if (!branch && !worktree) return fail(400, "invalid_input", "branch is required");
    const entry = findEntry(state.key, branch, worktree);
    if (!entry) return fail(404, "not_found", `branch ${branch || worktree} was not found in ${repo}`);
    return { state, entry };
  };

  const taskEntry = (record: BranchRecord): { state: RepoState; entry: MockGitBranch; base: string; isolated: boolean } | MockResponse => {
    const run = record.run;
    const state = repoStates.get(repoKey(run?.runner_id, record.task.repo_path));
    if (!run || !state) {
      return fail(409, "no_branch", `no branch: task ${record.task.id} has not run in a repository`);
    }
    if (run.branch && run.worktree_path) {
      const entry = findEntry(state.key, run.branch);
      if (!entry) return fail(404, "not_found", `branch ${run.branch} no longer exists`);
      return { state, entry, base: run.base_branch || state.default_base, isolated: true };
    }
    const name = run.checkout_branch ?? "";
    if (!name || name === state.default_base) {
      return fail(
        409,
        "no_branch",
        `no branch: task ${record.task.id} ran in the shared checkout on ${name || "a detached HEAD"}, so there is no branch to merge`,
      );
    }
    const entry = findEntry(state.key, name);
    if (!entry) return fail(404, "not_found", `branch ${name} no longer exists`);
    return { state, entry, base: state.default_base, isolated: false };
  };

  return {
    route(method, pathname, search, body) {
      if (method === "GET" && pathname === "/api/branches") {
        const base = (search.get("base") ?? "").trim();
        const report: BranchReport = {
          project_id: deps.projectId,
          repos: Array.from(repoStates.values()).map((state) => repoView(state, base)),
        };
        return { status: 200, body: report };
      }

      if (method === "POST" && pathname === "/api/branches/merge") {
        const input = bodyObject(body);
        const found = resolve(text(input.runner_id), text(input.repo), text(input.branch));
        if ("status" in found) return found;
        const base = text(input.base) || found.state.default_base;
        if (found.entry.name === base) return fail(400, "invalid_input", "a branch cannot be merged into itself");
        return merge(found.state, found.entry, base);
      }

      if (method === "GET" && pathname === "/api/branches/pr") {
        const found = resolve(search.get("runner_id") ?? "", search.get("repo") ?? "", search.get("branch") ?? "");
        if ("status" in found) return found;
        return { status: 200, body: deps.requestTarget(found.state.path) };
      }

      if (method === "POST" && pathname === "/api/branches/pr") {
        const input = bodyObject(body);
        const found = resolve(text(input.runner_id), text(input.repo), text(input.branch));
        if ("status" in found) return found;
        const { state, entry } = found;
        const busy = activeOwner(entry);
        if (busy) {
          return fail(
            409,
            "illegal_transition",
            `task ${busy.task.id} (${busy.task.title}) is still working on this branch; stop it or let its turn settle before opening a request`,
          );
        }
        if (checkoutOf(entry)?.dirty) {
          return fail(
            409,
            "worktree_dirty",
            `worktree: checkout has uncommitted changes: commit or discard the changes in ${checkoutOf(entry)?.path} before opening a request`,
          );
        }
        const resolved = deps.resolveRequest(state.path, input);
        if ("status" in resolved) return resolved;
        const { remoteURL, provider } = resolved;
        const owners = ownersOf(entry);
        const previous = owners.find((record) => record.run?.pr_url)?.run?.pr_url ?? entry.pr_url;
        const previousProvider = providerOfRequestURL(previous);
        const existing = Boolean(previous) && previousProvider === provider;
        const url = existing && previous ? previous : deps.requestURL(remoteURL, provider);
        entry.pr_url = url;
        entry.upstream = entry.upstream ?? `origin/${entry.name}`;
        for (const owner of owners) {
          if (!owner.run) continue;
          owner.run.pr_url = url;
          owner.task.updated_at = deps.nowIso();
          deps.emit("task.updated", owner.task.id);
        }
        const result: PullRequestResult = {
          url,
          provider,
          remote: "origin",
          branch: entry.name,
          base_branch: text(input.base) || undefined,
          existing: existing || undefined,
        };
        return { status: 200, body: result };
      }

      if (method === "POST" && pathname === "/api/branches/cleanup") {
        const input = bodyObject(body);
        const removeWorktree = input.remove_worktree === true;
        const deleteBranch = input.delete_branch === true;
        const force = input.force === true;
        if (!removeWorktree && !deleteBranch) {
          return fail(400, "invalid_input", "choose remove_worktree, delete_branch or both");
        }
        const branch = text(input.branch);
        if (!branch && deleteBranch) return fail(400, "invalid_input", "branch is required");
        const found = resolve(text(input.runner_id), text(input.repo), branch, text(input.worktree));
        if ("status" in found) return found;
        const { state, entry } = found;
        const base = text(input.base) || state.default_base;
        const live = liveOwner(entry);
        if (live) {
          return fail(
            409,
            "illegal_transition",
            `task ${live.task.id} (${live.task.title}) still has a live run on this branch; stop it before cleaning up`,
          );
        }
        if (deleteBranch && entry.name === base) {
          return fail(409, "illegal_transition", `${base} is the base branch, which cleanup never deletes`);
        }
        const checkout = checkoutOf(entry);
        if (removeWorktree) {
          if (!checkout) return fail(404, "not_found", `${branch || text(input.worktree)} is not checked out in a worktree`);
          if (checkout.main) {
            return fail(409, "illegal_transition", `${checkout.path} is the repository's main checkout, which cleanup never removes`);
          }
          if (checkout.dirty && !force) {
            return fail(409, "worktree_dirty", `worktree ${checkout.path} has uncommitted changes; pass force:true to remove it`);
          }
        }
        if (deleteBranch) {
          if (checkout && !removeWorktree) {
            return fail(
              409,
              "branch_checked_out",
              `branch ${entry.name} is checked out at ${checkout.path}; remove that worktree first`,
            );
          }
          const ahead = aheadOf(entry);
          if (ahead > 0 && !entry.patchMerged && !force) {
            return fail(
              409,
              "branch_unmerged",
              `branch ${entry.name} has ${ahead} commit(s) ${base} lacks; pass force:true to delete it`,
            );
          }
        }
        return { status: 200, body: removeEntry(entry, removeWorktree, deleteBranch) };
      }

      if (method === "POST" && pathname === "/api/branches/cleanup-merged") {
        const input = bodyObject(body);
        const items = Array.isArray(input.items) ? (input.items as BranchCleanupItem[]) : [];
        if (!items.length) return fail(400, "invalid_input", "items is required");
        const base = text(input.base);
        const result: BranchCleanupMergedResult = { cleaned: 0, skipped: 0, items: [] };
        const seen = new Set<string>();
        for (const raw of items) {
          const item = bodyObject(raw);
          const runnerId = text(item.runner_id);
          const repo = text(item.repo);
          const branch = text(item.branch);
          const worktree = text(item.worktree);
          const key = `${repoKey(runnerId, repo)}\n${branch}\n${worktree}`;
          if (seen.has(key)) continue;
          seen.add(key);
          const outcome: BranchCleanupOutcome = {
            runner_id: runnerId || undefined,
            repo,
            branch: branch || undefined,
            worktree: worktree || undefined,
            cleaned: false,
            worktree_removed: false,
            branch_deleted: false,
          };
          const state = repoStates.get(repoKey(runnerId, repo));
          const entry = state && (branch || worktree) ? findEntry(state.key, branch, worktree) : undefined;
          const target = state ? repoView(state, base).base : "";
          if (!state) {
            outcome.reason = "not a repository of this project";
          } else if (state.error) {
            outcome.reason = state.error;
          } else if (!entry || entry.name === target) {
            outcome.reason = "it no longer exists";
          } else {
            const live = liveOwner(entry);
            const block = bulkCleanupBlock(view(entry));
            if (block) {
              outcome.reason = block;
            } else if (live) {
              outcome.reason = `task ${live.task.id} still has a live run on it`;
            } else {
              const done = removeEntry(entry, Boolean(checkoutOf(entry)), Boolean(entry.name));
              outcome.cleaned = true;
              outcome.worktree_removed = done.worktree_removed;
              outcome.worktree_path = done.worktree_path;
              outcome.branch_deleted = done.branch_deleted;
              outcome.deleted_head = done.deleted_head;
            }
          }
          if (outcome.cleaned) result.cleaned += 1;
          else result.skipped += 1;
          result.items.push(outcome);
        }
        return { status: 200, body: result };
      }

      return null;
    },

    taskBranch(record) {
      const found = taskEntry(record);
      if ("status" in found) return found;
      const taskBranch: TaskBranch = {
        repo: found.state.path,
        base: found.base,
        isolated: found.isolated,
        branch: view(found.entry),
        base_checkout: baseCheckoutOf(found.state, found.base),
      };
      return { status: 200, body: taskBranch };
    },

    mergeTaskBranch(record) {
      const found = taskEntry(record);
      if ("status" in found) return found;
      return merge(found.state, found.entry, found.base);
    },
  };
}
