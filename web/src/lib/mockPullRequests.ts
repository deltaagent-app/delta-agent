/*
 * Mock of the pull requests view (GET /api/pull-requests and GET
 * /api/pull-requests/status and /statuses). The list holds every fixture run's pr_url, so a
 * request opened in this session shows up too, plus a few seeded requests on
 * fixture tasks that cover each provider and state: changes requested with a
 * failing pipeline, waiting for review while CI runs, approved and green, a
 * conflicting draft, merged, closed and one the provider could not read.
 * Reading a status takes a moment, as gh, glab and az do.
 */
import type {
  BranchTask,
  PullRequestEntry,
  PullRequestReport,
  PullRequestStatus,
  PullRequestStatusReport,
  Run,
  Task,
} from "./api";
import type { MockResponse } from "./mock";
import { providerOfRequestURL, usesForgeAPI } from "./requestProvider";

interface PullRequestRecord {
  task: Task;
  run: Run | null;
}

export interface PullRequestsMockDeps {
  projectId: string;
  records: Map<string, PullRequestRecord>;
  taskIds: {
    billing: string;
    oauth: string;
    redis: string;
    logs: string;
    toolchain: string;
    flags: string;
    checklist: string;
    webhooks: string;
  };
  minutesAgo: (minutes: number) => string;
  nowIso: () => string;
}

export interface PullRequestsMock {
  openFor(repo: string): Array<{ url: string; number?: number; task_ids: string[]; state: string; ci?: string; review?: string; conflicts?: boolean; blocked?: boolean }>;
  route(method: string, pathname: string, params: URLSearchParams): Promise<MockResponse> | null;
}

/** As the server: an open request's status is reused for two minutes. */
const FRESH_MS = 2 * 60_000;
const FRESH_CLOSED_MS = 30 * 60_000;
const FRESH_MERGED_MS = 24 * 60 * 60_000;
const FRESH_ERROR_MS = 30_000;

type Seed = {
  url: string;
  task: string;
  branch: string;
  base: string;
  recordedMinutesAgo: number;
  /** The provider's answer; checked_at, url, provider and number are filled in. */
  status: Omit<PullRequestStatus, "url" | "provider" | "number" | "checked_at">;
};

export function createPullRequestsMock(deps: PullRequestsMockDeps): PullRequestsMock {
  const ids = deps.taskIds;
  const seeds: Seed[] = [
    {
      url: "https://github.com/acme/pulse-web/pull/318",
      task: ids.billing,
      branch: "fix-flaky-billing-01JCN7RB",
      base: "main",
      recordedMinutesAgo: 298,
      status: {
        title: "Fix flaky billing integration test",
        state: "open",
        author: "sam",
        source_branch: "fix-flaky-billing-01JCN7RB",
        target_branch: "main",
        review: "changes_requested",
        reviewers: [
          { name: "mara", state: "changes_requested" },
          { name: "jon", state: "commented" },
        ],
        comments: 5,
        unresolved: 2,
        ci: "failure",
        ci_url: "https://github.com/acme/pulse-web/actions/runs/11872",
        updated_at: deps.minutesAgo(41),
      },
    },
    {
      url: "https://git.acme.internal/api/atlas-api/-/merge_requests/214",
      task: ids.oauth,
      branch: "harden-oauth-callback-01JCN3K7",
      base: "main",
      recordedMinutesAgo: 95,
      status: {
        title: "Harden OAuth callback error handling",
        state: "open",
        author: "sam",
        source_branch: "harden-oauth-callback-01JCN3K7",
        target_branch: "main",
        review: "review_required",
        blocked: true,
        reviewers: [
          { name: "lena", state: "pending" },
          { name: "omar", state: "pending" },
        ],
        comments: 0,
        unresolved: 0,
        ci: "pending",
        ci_url: "https://git.acme.internal/api/atlas-api/-/pipelines/5531",
        updated_at: deps.minutesAgo(12),
      },
    },
    {
      url: "https://dev.azure.com/acme/Pulse/_git/pulse-web/pullrequest/1042",
      task: ids.redis,
      branch: "feature/redis-sessions",
      base: "main",
      recordedMinutesAgo: 60 * 20,
      status: {
        title: "Move web sessions from memory to Redis",
        state: "open",
        author: "Sam Rivera",
        source_branch: "feature/redis-sessions",
        target_branch: "main",
        review: "approved",
        reviewers: [
          { name: "Mara Jansen", state: "approved", required: true },
          { name: "[Pulse]\\Web Team", state: "approved" },
        ],
        comments: 3,
        unresolved: 0,
        ci: "success",
        ci_url: "https://dev.azure.com/acme/Pulse/_build/results?buildId=20931",
        updated_at: deps.minutesAgo(180),
      },
    },
    {
      url: "https://git.acme.internal/api/atlas-api/-/merge_requests/217",
      task: ids.webhooks,
      branch: "retry-failed-webhooks-a8c0g",
      base: "main",
      recordedMinutesAgo: 65,
      status: {
        title: "Retry failed webhook deliveries",
        state: "open",
        author: "sam",
        source_branch: "retry-failed-webhooks-a8c0g",
        target_branch: "main",
        review: "approved",
        reviewers: [{ name: "lena", state: "approved" }],
        comments: 2,
        unresolved: 0,
        ci: "success",
        ci_url: "https://git.acme.internal/api/atlas-api/-/pipelines/5540",
        updated_at: deps.minutesAgo(18),
      },
    },
    {
      url: "https://git.acme.internal/api/atlas-api/-/merge_requests/209",
      task: ids.logs,
      branch: "json-worker-logs-01JCN5P9",
      base: "main",
      recordedMinutesAgo: 60 * 30,
      status: {
        title: "Draft: Stream worker logs as JSON lines",
        state: "open",
        draft: true,
        author: "sam",
        source_branch: "json-worker-logs-01JCN5P9",
        target_branch: "main",
        review: "none",
        comments: 1,
        unresolved: 1,
        ci: "none",
        conflicts: true,
        updated_at: deps.minutesAgo(60 * 28),
      },
    },
    {
      url: "https://github.com/acme/orbit-cli/pull/77",
      task: ids.toolchain,
      branch: "bump-go-toolchain-01JCN8SC",
      base: "main",
      recordedMinutesAgo: 60 * 48,
      status: {
        title: "Bump Go toolchain and tidy modules",
        state: "merged",
        author: "sam",
        source_branch: "bump-go-toolchain-01JCN8SC",
        target_branch: "main",
        review: "approved",
        reviewers: [{ name: "omar", state: "approved" }],
        comments: 1,
        unresolved: 0,
        ci: "success",
        updated_at: deps.minutesAgo(60 * 40),
      },
    },
    {
      url: "https://github.com/acme/orbit-cli/pull/74",
      task: ids.flags,
      branch: "pflag-01JCN6QA",
      base: "main",
      recordedMinutesAgo: 60 * 72,
      status: {
        title: "Refactor CLI flags onto pflag",
        state: "closed",
        author: "sam",
        source_branch: "pflag-01JCN6QA",
        target_branch: "main",
        review: "none",
        comments: 2,
        unresolved: 0,
        ci: "failure",
        updated_at: deps.minutesAgo(60 * 70),
      },
    },
    {
      url: "https://dev.azure.com/acme/Atlas/_git/atlas-api/pullrequest/880",
      task: ids.checklist,
      branch: "docs/release-1.4",
      base: "main",
      recordedMinutesAgo: 60 * 6,
      status: {
        comments: 0,
        error:
          "reading the request failed: az repos pr show: ERROR: TF401180: The requested pull request was not found.",
        error_code: "failed",
      },
    },
  ];
  const seedByURL = new Map(seeds.map((seed) => [seed.url, seed]));
  const cache = new Map<string, PullRequestStatus>();

  const fresh = (status: PullRequestStatus): boolean => {
    const ttl = status.error
      ? FRESH_ERROR_MS
      : status.state === "merged"
        ? FRESH_MERGED_MS
        : status.state === "closed"
          ? FRESH_CLOSED_MS
          : FRESH_MS;
    return Date.now() - new Date(status.checked_at).getTime() < ttl;
  };

  const numberOf = (url: string): number | undefined => {
    const match = url.match(/\/(?:pull|merge_requests|pullrequest)\/(\d+)/);
    return match ? Number(match[1]) : undefined;
  };

  const taskRow = (record: PullRequestRecord): BranchTask => ({
    id: record.task.id,
    title: record.task.title,
    status: record.task.status,
    run_id: record.run?.id ?? "",
    isolated: Boolean(record.run?.branch),
    issue_id: record.task.issue_id,
  });

  const entries = (): PullRequestEntry[] => {
    const byURL = new Map<string, PullRequestEntry>();
    const add = (url: string, record: PullRequestRecord, fallback?: Seed) => {
      const existing = byURL.get(url);
      if (existing) {
        if (!existing.tasks.some((task) => task.id === record.task.id)) {
          existing.tasks.push(taskRow(record));
        }
        return;
      }
      const cached = cache.get(url);
      byURL.set(url, {
        url,
        provider: providerOfRequestURL(url),
        number: numberOf(url),
        repo: record.task.repo_path,
        runner_id: record.run?.runner_id,
        branch: record.run?.branch || record.run?.checkout_branch || fallback?.branch,
        base_branch: record.run?.base_branch || fallback?.base,
        recorded_at:
          fallback !== undefined
            ? deps.minutesAgo(fallback.recordedMinutesAgo)
            : (record.run?.started_at ?? deps.nowIso()),
        tasks: [taskRow(record)],
        status: cached,
        status_stale: cached ? !fresh(cached) : undefined,
      });
    };
    for (const record of deps.records.values()) {
      if (record.task.project_id !== deps.projectId) continue;
      const url = record.run?.pr_url;
      if (url) add(url, record, seedByURL.get(url));
    }
    for (const seed of seeds) {
      const record = deps.records.get(seed.task);
      if (record) add(seed.url, record, seed);
    }
    return Array.from(byURL.values()).sort((a, b) => b.recorded_at.localeCompare(a.recorded_at));
  };

  const read = async (url: string): Promise<PullRequestStatus> => {
    // gh answers in about a second; az under WSL takes several.
    const slow = providerOfRequestURL(url) === "azure-devops";
    await new Promise((resolve) => window.setTimeout(resolve, (slow ? 1800 : 500) + Math.random() * 900));
    const seed = seedByURL.get(url);
    const answer: PullRequestStatus = {
      url,
      provider: providerOfRequestURL(url) ?? "",
      number: numberOf(url),
      checked_at: deps.nowIso(),
      ...(usesForgeAPI(providerOfRequestURL(url)) ? { error_code: "unsupported", error: "Check status on the forge", comments: 0, unresolved: 0 } : seed?.status ?? {
        // A request opened in this session: nobody has looked yet.
        title: "Opened from Delta Agent",
        state: "open",
        review: "none",
        comments: 0,
        unresolved: 0,
        ci: "pending",
      }),
    };
    cache.set(url, answer);
    return answer;
  };

  const status = (url: string, refresh: boolean): Promise<PullRequestStatus> => {
    const cached = cache.get(url);
    return cached && !refresh && fresh(cached) ? Promise.resolve(cached) : read(url);
  };

  return {
    openFor(repo) {
      return entries().filter((entry) => entry.repo === repo).flatMap((entry) => {
        const state = seedByURL.get(entry.url)?.status;
        if ((state?.state && state.state !== "open") || state?.error) return [];
        return [{
          url: entry.url, number: entry.number, task_ids: entry.tasks.map((task) => task.id),
          state: state?.draft ? "draft" : "open", ci: state?.ci ?? "pending",
          review: state?.review, conflicts: state?.conflicts, blocked: state?.blocked,
        }];
      });
    },
    route(method, pathname, params) {
      if (method !== "GET") return null;
      if (pathname === "/api/pull-requests") {
        const report: PullRequestReport = { project_id: deps.projectId, pull_requests: entries() };
        return Promise.resolve({ status: 200, body: report });
      }
      if (pathname === "/api/pull-requests/statuses") {
        const urls = new Set(params.getAll("url").map((url) => url.trim()).filter(Boolean));
        if (!urls.size || urls.size > 50) {
          const message = urls.size ? "at most 50 urls at once" : "url is required";
          return Promise.resolve({ status: 400, body: { error: { code: "invalid_input", message } } });
        }
        const known = entries().filter((entry) => urls.has(entry.url));
        return Promise.all(known.map((entry) => status(entry.url, params.get("refresh") === "1"))).then((statuses) => {
          const report: PullRequestStatusReport = { project_id: deps.projectId, statuses };
          return { status: 200, body: report };
        });
      }
      if (pathname === "/api/pull-requests/status") {
        const url = (params.get("url") ?? "").trim();
        if (!url) {
          return Promise.resolve({
            status: 400,
            body: { error: { code: "invalid_input", message: "url is required" } },
          });
        }
        if (!entries().some((entry) => entry.url === url)) {
          return Promise.resolve({
            status: 404,
            body: { error: { code: "not_found", message: `no task of this project recorded ${url}` } },
          });
        }
        return status(url, params.get("refresh") === "1").then((body) => ({ status: 200, body }));
      }
      return null;
    },
  };
}
