/*
 * Mock-mode work tracking: issues, saved views and the triage inbox, held in
 * memory and served through the same routes as the server
 * (docs/contracts/api.md, "Issues: board, backlog and triage"). mock.ts owns
 * the tasks; this module reads them through IssueMockDeps and follows their
 * status the way the server does.
 */
import type {
  Issue,
  IssueComment,
  IssueDetail,
  IssueExternal,
  IssueGroupBy,
  IssueLayout,
  IssuePriority,
  IssueRef,
  IssueSettings,
  IssueSource,
  IssueStatus,
  IssueTaskSummary,
  IssueTracker,
  IssueTrackerProvider,
  IssueView,
  IssueViewFilters,
  PersonRef,
  ProfileSummary,
  ServerEventType,
  Task,
  TaskStatus,
  TimelineEvent,
  WaitingIssue,
} from "./api";
import type { MockResponse } from "./mock";
import type { AgentBy, AgentIssues } from "./mockIssueActions";

export interface IssueMockDeps {
  hasProjectSecret(projectId: string, name: string): boolean;
  /** The project the fixtures belong to. */
  fixtureProjectId: string;
  fixtureActor?: { id: string; name: string };
  taskIds: Record<
    | "oauth"
    | "redis"
    | "logs"
    | "flags"
    | "billing"
    | "toolchain"
    | "checklist"
    | "followup"
    | "subtask"
    | "subtaskDocs"
    | "preview",
    string
  >;
  profileIds: { mara: string; jules: string; kai: string };
  triggerId: string;
  minutesAgo(minutes: number): string;
  nowIso(): string;
  makeId(prefix: string): string;
  /** Every mock task (mutable records; issue_id is written here). */
  tasks(): Task[];
  task(id: string): Task | undefined;
  /** A task as the API returns it after a change. */
  taskView(id: string): Task | undefined;
  profileSummary(id: string | undefined): ProfileSummary | undefined;
  /** When the upgrade archived the named agents and unassigned their issues. */
  agentsArchivedAt: string;
  projectName(projectId: string): string;
  projectPath(projectId: string): string;
  emit(type: ServerEventType, taskId?: string, issueId?: string): void;
  createTask(body: Record<string, unknown>, projectId: string): Promise<MockResponse>;
  /**
   * The signed-in person in the accounts preview: "me" resolves to their id.
   * Undefined without the preview, where "me" stays "me".
   */
  currentUserId?(): string | undefined;
  /** An account by id, for a user assignee. */
  person?(id: string): PersonRef | undefined;
}

interface IssueRow {
  id: string;
  project_id: string;
  number: number;
  title: string;
  description: string;
  status: IssueStatus;
  priority: IssuePriority;
  labels: string[];
  assignee: string;
  parent_id?: string;
  blocked_by: string[];
  sort_order: number;
  source: IssueSource;
  source_task_id?: string;
  source_trigger_id?: string;
  external?: IssueExternal;
  created_at: string;
  updated_at: string;
  started_at?: string;
  completed_at?: string;
}

const TRACKER_PROVIDERS: IssueTrackerProvider[] = ["github", "gitlab", "linear", "jira"];

const STATUSES: IssueStatus[] = [
  "triage",
  "deferred",
  "backlog",
  "todo",
  "in_progress",
  "in_review",
  "done",
  "cancelled",
];
const ACTIVE: TaskStatus[] = ["queued", "starting", "running", "needs_input", "waiting"];
const parked = (status: IssueStatus) => status === "triage" || status === "deferred";
const closed = (status: IssueStatus) => status === "done" || status === "cancelled";
const clone = <T>(value: T): T => JSON.parse(JSON.stringify(value)) as T;

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function bodyObject(body: unknown): Record<string, unknown> {
  return body && typeof body === "object" ? (body as Record<string, unknown>) : {};
}

function derivePrefix(name: string): string {
  const letters = name.replace(/[^a-z0-9]/gi, "").toUpperCase();
  const prefix = letters.replace(/^[0-9]+/, "").slice(0, 3);
  return prefix.length >= 2 ? prefix : "ISS";
}

export interface IssueMock {
  route(
    method: string,
    pathname: string,
    url: URL,
    body: unknown,
    projectId: string,
  ): Promise<MockResponse> | null;
  /** The issue a task view embeds. */
  ref(issueId: string | undefined): IssueRef | undefined;
  /** iss_ id for an id or identifier in the project; undefined when unknown. */
  resolveId(value: unknown, projectId: string): string | undefined;
  /** A trigger with action "issue" files a triage issue; returns its id. */
  fileFromTrigger(
    triggerId: string,
    title: string,
    description: string,
    projectId: string,
  ): { id: string; identifier: string; status: IssueStatus };
  /**
   * A proposal filed from a private Agent thread: always triage, source
   * agent_thread, nothing about the thread. 201 with its IssueRef, or the error.
   */
  fileFromThread(
    projectId: string,
    fields: { title: string; description?: string; priority?: number; labels?: string[] },
  ): MockResponse;
  /** What an agent changes from a thread (mockIssueActions.ts). */
  agent: AgentIssues;
  /** True when the issue's last triage decision was a dismissal (an Agent thread's list). */
  dismissed(issueId: string): boolean;
  /** Status of an issue by id, for a trigger's skip-while-in-triage guard. */
  statusOf(issueId: string | undefined): IssueStatus | undefined;
  /** The current identifier ("ATL-29") of an issue id; undefined when unknown. */
  identifierOf(issueId: string | undefined): string | undefined;
  /** Call after a linked task changes status: the issue follows it. */
  onTaskChanged(task: Task): void;
  /** The open issues assigned to assignee, in one project or every one. */
  assignedTo(assignee: string, projectId?: string): WaitingIssue[];
  /** A project's issues as Work sources read them (mockSources.ts). */
  sourceRows(projectId: string): SourceIssueRow[];
}

export interface SourceIssueRow {
  id: string;
  identifier: string;
  title: string;
  status: IssueStatus;
  assignee: string;
  created_at: string;
  updated_at: string;
  completed_at?: string;
}

export function createIssueMock(deps: IssueMockDeps): IssueMock {
  const T = deps.taskIds;
  const P = deps.profileIds;
  const prefixes = new Map<string, string>();
  const lastNumbers = new Map<string, number>();
  const rows: IssueRow[] = [];
  const events: TimelineEvent[] = [];
  const comments: IssueComment[] = [];
  let commentId = 0;
  const views: IssueView[] = [];
  const trackers = new Map<string, IssueTracker>();
  let eventId = 9_000;
  let proposalTimer = 0;
  /** The agent whose change runs now: the timeline names it and its person. */
  let acting: AgentBy | undefined;
  /** The person puts back what an agent changed: the timeline says so. */
  let undoing = false;

  const prefixOf = (projectId: string): string => {
    let prefix = prefixes.get(projectId);
    if (!prefix) {
      prefix = derivePrefix(deps.projectName(projectId));
      prefixes.set(projectId, prefix);
    }
    return prefix;
  };

  const identifier = (row: IssueRow) => `${prefixOf(row.project_id)}-${row.number}`;

  const log = (
    row: IssueRow,
    type: string,
    payload: Record<string, unknown>,
    at = deps.nowIso(),
    taskId?: string,
    actor?: { id: string; name: string },
  ) => {
    eventId += 1;
    events.push({
      id: eventId,
      issue_id: row.id,
      task_id: taskId,
      type,
      payload: acting ? { ...payload, agent: acting.agent, by: "agent" } : payload,
      created_at: at,
      actor_id: (actor ?? acting?.actor)?.id,
      actor_name: (actor ?? acting?.actor)?.name,
    });
  };

  /* ── Fixtures ─────────────────────────────────────────────────────────── */

  const seed = (
    number: number,
    { was, ...spec }: Omit<IssueRow, "id" | "project_id" | "number" | "sort_order" | "blocked_by" | "updated_at"> & {
      blocked_by?: string[];
      updated_at?: string;
      rank?: number;
      /** The named agent the upgrade unassigned it from. */
      was?: string;
    },
  ): IssueRow => {
    const row: IssueRow = {
      ...spec,
      id: `iss_01JD${String(number).padStart(4, "0")}MOCK${"ABCDEFGHJKMNPQRS"[number % 16]}${number}X`,
      project_id: deps.fixtureProjectId,
      number,
      blocked_by: spec.blocked_by ?? [],
      sort_order: (spec.rank ?? number) * 1024,
      updated_at: spec.updated_at ?? spec.created_at,
    };
    // In the accounts preview the fixtures' "me" is the person who signed
    // in first (Ada), as the server stores a signed-in "me".
    if (row.assignee === "me" && deps.fixtureActor) row.assignee = deps.fixtureActor.id;
    rows.push(row);
    lastNumbers.set(
      row.project_id,
      Math.max(lastNumbers.get(row.project_id) ?? 0, number),
    );
    log(
      row,
      row.source === "human" ? "issue.created" : "issue.proposed",
      row.source === "agent"
        ? { task: row.source_task_id, title: row.title }
        : row.source === "trigger"
          ? { trigger: row.source_trigger_id, title: row.title }
          : { title: row.title },
      row.created_at,
      row.source_task_id,
      row.source === "human" ? deps.fixtureActor : undefined,
    );
    if (was) {
      log(row, "issue.agent_unassigned", { agent_id: was, agent_name: deps.profileSummary(was)?.name }, deps.agentsArchivedAt);
    }
    return row;
  };

  const oauth = seed(14, {
    title: "Harden the OAuth callback against typed provider failures",
    description: [
      "The callback handler turns every provider error into a 500. Map the provider's",
      "error codes to typed errors and keep the response opaque to the caller.",
      "",
      "- `access_denied` and `invalid_grant` become a redirect to the login page with a flag",
      "- a state mismatch is a 400 and never logs the state value",
      "- the expired-token path keeps its sentinel error through wrapping",
      "",
      "Done when the three cases have tests and the error copy is updated.",
    ].join("\n"),
    status: "in_progress",
    priority: 1,
    labels: ["auth", "security"],
    assignee: "",
    was: P.mara,
    source: "human",
    created_at: deps.minutesAgo(4_300),
    updated_at: deps.minutesAgo(14),
    started_at: deps.minutesAgo(240),
    rank: 1,
  });
  seed(15, {
    title: "Regression tests for an OAuth state mismatch",
    description: "Cover the replayed and the tampered state parameter. Both must return 400 without echoing the value.",
    status: "todo",
    priority: 2,
    labels: ["auth", "tests"],
    assignee: "",
    was: P.kai,
    parent_id: oauth.id,
    source: "human",
    created_at: deps.minutesAgo(3_100),
    rank: 2,
  });
  seed(16, {
    title: "Document the typed OAuth callback errors",
    description: "A short reference for support: each error, what the user sees, and what to check.",
    status: "done",
    priority: 3,
    labels: ["docs"],
    assignee: "me",
    parent_id: oauth.id,
    source: "human",
    created_at: deps.minutesAgo(3_000),
    updated_at: deps.minutesAgo(90),
    completed_at: deps.minutesAgo(90),
  });
  const redis = seed(17, {
    title: "Move web sessions from memory to Redis",
    description: "Sessions vanish on every deploy. Store them in Redis with the same TTL and a rolling refresh.",
    status: "in_progress",
    priority: 2,
    labels: ["infra"],
    assignee: "",
    was: P.jules,
    source: "human",
    created_at: deps.minutesAgo(5_800),
    updated_at: deps.minutesAgo(31),
    started_at: deps.minutesAgo(180),
    rank: 2,
  });
  // A linked issue with a discussion mirrored from GitHub.
  redis.external = {
    provider: "github",
    id: "42",
    key: "#42",
    url: "https://github.com/acme/web/issues/42",
    synced_at: deps.minutesAgo(5),
  };
  const seedComment = (row: IssueRow, spec: Omit<IssueComment, "id" | "issue_id" | "updated_at">) => {
    commentId += 1;
    const comment: IssueComment = {
      ...spec,
      id: `icm_mock${commentId}`,
      issue_id: row.id,
      updated_at: spec.created_at,
    };
    comments.push(comment);
    return comment;
  };
  seedComment(redis, {
    source: "tracker",
    author: "ops-dana",
    body: "Our Redis cluster has a 24 h eviction policy on the `sess:` prefix. Keep the TTL under that.",
    external: { provider: "github", id: "9001", url: "https://github.com/acme/web/issues/42#issuecomment-9001" },
    created_at: deps.minutesAgo(1_440),
  });
  const redisNote = seedComment(redis, {
    source: "platform",
    body: "Noted: the rolling refresh stays at 12 h, so sessions never outlive the eviction window.",
    external: { provider: "github", id: "9002", url: "https://github.com/acme/web/issues/42#issuecomment-9002" },
    pushed_at: deps.minutesAgo(118),
    created_at: deps.minutesAgo(120),
  });
  log(redis, "issue.comments_imported", { provider: "github", key: "#42", count: 1 }, deps.minutesAgo(1_400));
  log(redis, "issue.comment", { comment: redisNote.id, by: "human" }, deps.minutesAgo(120), undefined, deps.fixtureActor);
  seed(18, {
    title: "Stream worker logs as JSON lines",
    description: "One JSON object per line, with the request id, level and duration fields our collector expects.",
    status: "in_progress",
    priority: 3,
    labels: ["observability"],
    assignee: "",
    was: P.kai,
    source: "human",
    created_at: deps.minutesAgo(2_900),
    updated_at: deps.minutesAgo(6),
    started_at: deps.minutesAgo(75),
    rank: 3,
  });
  seed(19, {
    title: "Refactor CLI flags onto pflag",
    description: "Replace the hand-rolled flag parser. Keep every flag name and the current error text.",
    status: "in_review",
    priority: 3,
    labels: ["cli", "refactor"],
    assignee: "",
    was: P.mara,
    source: "human",
    created_at: deps.minutesAgo(7_200),
    updated_at: deps.minutesAgo(42),
    started_at: deps.minutesAgo(400),
    rank: 1,
  });
  seed(20, {
    title: "Fix the flaky billing integration test",
    description: "`TestInvoiceRetry` fails about one run in ten on CI. Find the race, fix it, and prove it with `-count=50`.",
    status: "in_review",
    priority: 2,
    labels: ["tests", "flaky"],
    assignee: "",
    was: P.kai,
    source: "human",
    created_at: deps.minutesAgo(9_000),
    updated_at: deps.minutesAgo(1_500),
    started_at: deps.minutesAgo(1_700),
    rank: 2,
  });
  seed(21, {
    title: "Bump the Go toolchain to 1.27 and tidy modules",
    description: "Update `go.mod`, the CI image and the Dockerfile together.",
    status: "in_progress",
    priority: 4,
    labels: ["deps"],
    assignee: "",
    source: "human",
    created_at: deps.minutesAgo(3_600),
    updated_at: deps.minutesAgo(210),
    started_at: deps.minutesAgo(260),
    rank: 4,
  });
  seed(22, {
    title: "Write the 1.4 release checklist",
    description: "",
    status: "in_progress",
    priority: 3,
    labels: ["release"],
    assignee: "me",
    source: "human",
    created_at: deps.minutesAgo(1_440),
    updated_at: deps.minutesAgo(20),
    started_at: deps.minutesAgo(20),
    rank: 5,
  });
  seed(23, {
    title: "Rate-limit the public token endpoint",
    description: "Per-client token bucket on `/oauth/token`. Needs shared state, so it waits for the Redis sessions work.",
    status: "todo",
    priority: 2,
    labels: ["security", "api"],
    assignee: "",
    was: P.jules,
    blocked_by: [redis.id],
    source: "human",
    created_at: deps.minutesAgo(2_400),
    rank: 1,
  });
  seed(24, {
    title: "Drop the legacy v1 webhooks",
    description: "Nothing has called them in 90 days. Remove the handlers, the routes and the docs page.",
    status: "backlog",
    priority: 4,
    labels: ["api", "cleanup"],
    assignee: "",
    source: "human",
    created_at: deps.minutesAgo(12_000),
    rank: 2,
  });
  seed(25, {
    title: "Run the checkout e2e suite against preview builds",
    description: "Every preview deploy should run the checkout suite once and post the result.",
    status: "in_progress",
    priority: 3,
    labels: ["tests", "ci"],
    assignee: "",
    source: "human",
    created_at: deps.minutesAgo(1_900),
    updated_at: deps.minutesAgo(12),
    started_at: deps.minutesAgo(50),
    rank: 6,
  });
  seed(26, {
    title: "Audit dependency licenses before 1.4",
    description: "",
    status: "backlog",
    priority: 0,
    labels: ["release"],
    assignee: "me",
    source: "human",
    created_at: deps.minutesAgo(800),
    rank: 1,
  });
  seed(13, {
    title: "Spike: replace the in-house cron parser",
    description: "Superseded by the scheduler rewrite.",
    status: "cancelled",
    priority: 4,
    labels: ["cleanup"],
    assignee: "",
    source: "human",
    created_at: deps.minutesAgo(20_000),
    updated_at: deps.minutesAgo(6_000),
    completed_at: deps.minutesAgo(6_000),
  });
  seed(27, {
    title: "Retry test is flaky under -race",
    description: [
      "`internal/worker/retry_test.go` fails about one run in five with `-race`:",
      "",
      "```",
      "--- FAIL: TestRetryBackoff (0.31s)",
      "    retry_test.go:88: attempts = 2, want 3",
      "```",
      "",
      "The backoff timer and the test's fake clock race. Found while streaming the worker logs.",
    ].join("\n"),
    status: "triage",
    priority: 2,
    labels: ["tests", "flaky"],
    assignee: "",
    source: "agent",
    source_task_id: T.logs,
    created_at: deps.minutesAgo(9),
    rank: 1,
  });
  seed(28, {
    title: "Session cookie lacks SameSite on the callback path",
    description:
      "The callback sets `session` without `SameSite`. Browsers default to Lax, but the explicit attribute is missing and the login redirect depends on it.",
    status: "triage",
    priority: 1,
    labels: ["auth", "security"],
    assignee: "",
    source: "agent",
    source_task_id: T.oauth,
    created_at: deps.minutesAgo(16),
    rank: 2,
  });
  seed(29, {
    title: "CI failure on main: lint step timed out",
    description: [
      "Pipeline 88213 failed on refs/heads/main.",
      "",
      "The lint job hit its 10 minute limit. Read the failing job log, find the cause and fix it on a branch.",
    ].join("\n"),
    status: "triage",
    priority: 0,
    labels: ["ci"],
    assignee: "",
    source: "trigger",
    source_trigger_id: deps.triggerId,
    created_at: deps.minutesAgo(48),
    rank: 3,
  });

  seed(30, {
    title: "Offer a dark theme for exported reports",
    description: "Asked for twice, but nobody is blocked. Look at it again after 1.4.",
    status: "deferred",
    priority: 4,
    labels: ["reports"],
    assignee: "",
    source: "human",
    created_at: deps.minutesAgo(9_000),
    updated_at: deps.minutesAgo(1_300),
    rank: 1,
  });

  const byNumber = (number: number) => rows.find((row) => row.number === number);
  const links: [string, number][] = [
    [T.oauth, 14],
    [T.followup, 14],
    [T.subtask, 14],
    [T.subtaskDocs, 14],
    [T.redis, 17],
    [T.logs, 18],
    [T.flags, 19],
    [T.billing, 20],
    [T.toolchain, 21],
    [T.checklist, 22],
    [T.preview, 25],
  ];
  for (const [taskId, number] of links) {
    const task = deps.task(taskId);
    const row = byNumber(number);
    if (!task || !row) continue;
    task.issue_id = row.id;
    log(row, "issue.task_linked", { task: taskId }, task.created_at, taskId);
  }
  for (const row of rows) {
    if (row.started_at) {
      const first = linkedTasks(row).at(-1);
      log(row, "issue.started", { task: first?.id }, row.started_at, first?.id);
      log(
        row,
        "issue.status",
        { from: "todo", to: "in_progress", by: first ? "task" : "human", task: first?.id },
        row.started_at,
        first?.id,
      );
    }
    if (row.status === "in_review") {
      log(row, "issue.status", { from: "in_progress", to: "in_review", by: "task" }, row.updated_at);
    }
    if (row.completed_at) {
      log(row, "issue.status", { from: "in_review", to: row.status, by: "human" }, row.completed_at);
    }
  }
  events.sort((a, b) => a.created_at.localeCompare(b.created_at));

  const seedView = (
    name: string,
    layout: IssueLayout,
    groupBy: IssueGroupBy,
    filters: IssueViewFilters,
  ) => {
    const at = deps.minutesAgo(3_000);
    views.push({
      id: deps.makeId("ivw"),
      project_id: deps.fixtureProjectId,
      name,
      layout,
      group_by: groupBy,
      filters,
      created_at: at,
      updated_at: at,
    });
  };
  seedView("Mine", "list", "status", { assignee: ["me"] });
  seedView("Security board", "board", "status", { labels: ["security"] });

  /* ── Views of a row ───────────────────────────────────────────────────── */

  function linkedTasks(row: IssueRow): Task[] {
    return deps
      .tasks()
      .filter((task) => task.issue_id === row.id)
      .sort((a, b) => b.created_at.localeCompare(a.created_at));
  }

  const taskSummary = (task: Task): IssueTaskSummary => ({
    id: task.id,
    title: task.title,
    status: task.status,
    agent_kind: task.agent_kind,
    parent_id: task.parent_id,
    subtask_key: task.subtask_key,
    profile: deps.profileSummary(task.profile_id),
    created_at: task.created_at,
    updated_at: task.updated_at,
  });

  const toRef = (row: IssueRow): IssueRef => ({
    id: row.id,
    identifier: identifier(row),
    title: row.title,
    status: row.status,
    priority: row.priority,
  });

  const rankSort = (a: IssueRow, b: IssueRow) =>
    a.sort_order - b.sort_order || a.created_at.localeCompare(b.created_at);

  const toIssue = (row: IssueRow): Issue => {
    const tasks = linkedTasks(row);
    const children = rows.filter((candidate) => candidate.parent_id === row.id);
    const blockedOpen = row.blocked_by
      .map((id) => rows.find((candidate) => candidate.id === id))
      .filter((blocker) => blocker && !closed(blocker.status)).length;
    const userAssignee = row.assignee.startsWith("usr_");
    const assigneeUser = userAssignee
      ? (deps.person?.(row.assignee) ?? { id: row.assignee, name: row.assignee })
      : undefined;
    return clone({
      ...row,
      identifier: identifier(row),
      assignee_user: assigneeUser,
      tasks: {
        total: tasks.length,
        active: tasks.filter((task) => ACTIVE.includes(task.status)).length,
        needs_input: tasks.filter((task) => task.status === "needs_input").length,
        review: tasks.filter((task) => task.status === "review").length,
        done: tasks.filter((task) => task.status === "done").length,
        failed: tasks.filter((task) => task.status === "failed").length,
      },
      latest_task: tasks[0] ? taskSummary(tasks[0]) : undefined,
      sub_issues: {
        total: children.length,
        closed: children.filter((child) => closed(child.status)).length,
      },
      blocked_open: blockedOpen || undefined,
    });
  };

  /* ── External tracker (no network: links are simulated) ────────────── */

  const trackerView = (projectId: string) => ({
    status: 200,
    body: { project_id: projectId, tracker: clone(trackers.get(projectId) ?? null), providers: TRACKER_PROVIDERS },
  });

  const fakeExternal = (tracker: IssueTracker, n: number): IssueExternal => {
    const id = String(n);
    if (tracker.provider === "jira") {
      const key = `${tracker.repo}-${n}`;
      return { provider: "jira", id, key, url: `${tracker.base_url}/browse/${key}`, synced_at: deps.nowIso() };
    }
    if (tracker.provider === "linear") {
      return { provider: "linear", id: `uuid-${n}`, key: `${tracker.repo}-${n}`, url: `https://linear.app/team/issue/${tracker.repo}-${n}`, synced_at: deps.nowIso() };
    }
    const host = tracker.base_url || (tracker.provider === "github" ? "https://github.com" : "https://gitlab.com");
    const path = tracker.provider === "github" ? "issues" : "-/issues";
    return { provider: tracker.provider, id, key: `#${n}`, url: `${host}/${tracker.repo}/${path}/${n}`, synced_at: deps.nowIso() };
  };

  const trackerRoute = (
    pathname: string,
    method: string,
    input: Record<string, unknown>,
    projectId: string,
  ): MockResponse | null => {
    const tracker = trackers.get(projectId);
    if (pathname === "/api/issues/tracker") {
      if (method === "GET") return trackerView(projectId);
      if (method === "DELETE") {
        if (!tracker) return fail(404, "not_found", "No tracker is linked to this project.");
        trackers.delete(projectId);
        for (const row of rows) if (row.project_id === projectId) row.external = undefined;
        return { status: 200, body: { deleted: true } };
      }
      if (method === "PUT") {
        const provider = (input.provider ?? tracker?.provider) as IssueTrackerProvider | undefined;
        if (!provider || !TRACKER_PROVIDERS.includes(provider)) {
          return fail(400, "invalid_input", "provider is github, gitlab, linear or jira.");
        }
        const repo = String(input.repo ?? tracker?.repo ?? "").trim().replace(/^\/+|\/+$/g, "");
        const repoOk = provider === "jira" || (provider === "linear" ? /^[A-Za-z0-9]{1,7}$/.test(repo) : repo.split("/").filter(Boolean).length >= 2);
        if (!repoOk) {
          return fail(400, "invalid_input", provider === "linear" ? "repo is a Linear team key, such as ENG." : "repo is owner/name.");
        }
        const tokenSecret = String(input.token_secret ?? tracker?.token_secret ?? "").trim();
        let baseURL = String(input.base_url ?? tracker?.base_url ?? "").trim().replace(/\/+$/, "");
        if (provider === "jira") {
          baseURL = baseURL.toLowerCase();
          if (!/^[a-z][a-z0-9]{1,9}$/i.test(repo)) {
            return fail(400, "invalid_input", "Use a Jira project key such as ENG.");
          }
          if (!/^https:\/\/[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.atlassian\.net$/.test(baseURL)) {
            return fail(400, "invalid_input", "Use the Jira Cloud site URL.");
          }
          if (!deps.hasProjectSecret(projectId, tokenSecret)) {
            return fail(400, "invalid_input", "Choose a Jira secret available to this project.");
          }
        }
        if (provider === "linear" && !tokenSecret) {
          return fail(400, "invalid_input", "Linear needs a secret holding an API key.");
        }
        const now = deps.nowIso();
        const next: IssueTracker = {
          project_id: projectId,
          provider,
          repo: provider === "linear" || provider === "jira" ? repo.toUpperCase() : repo,
          base_url: provider === "linear" ? undefined : baseURL || undefined,
          token_secret: tokenSecret || undefined,
          import: typeof input.import === "boolean" ? input.import : (tracker?.import ?? true),
          import_status: (input.import_status as IssueTracker["import_status"]) ?? tracker?.import_status ?? "backlog",
          export: typeof input.export === "boolean" ? input.export : (tracker?.export ?? false),
          enabled: typeof input.enabled === "boolean" ? input.enabled : (tracker?.enabled ?? true),
          last_sync_at: now,
          created_at: tracker?.created_at ?? now,
          updated_at: now,
        };
        if (tracker && (tracker.provider !== next.provider || tracker.repo !== next.repo || tracker.base_url !== next.base_url)) {
          for (const row of rows) if (row.project_id === projectId) row.external = undefined;
        }
        trackers.set(projectId, next);
        return trackerView(projectId);
      }
      return null;
    }
    if (method !== "POST") return null;
    if (!tracker) return fail(404, "not_found", "No tracker is linked to this project.");
    if (pathname === "/api/issues/tracker/test") {
      return { status: 200, body: { ok: true, auth: tracker.token_secret ? "secret" : tracker.provider === "github" ? "gh" : "glab" } };
    }
    if (pathname === "/api/issues/tracker/sync") {
      if (!tracker.enabled) return fail(409, "conflict", "Sync is paused for this tracker.");
      tracker.last_sync_at = deps.nowIso();
      tracker.last_error = undefined;
      return { status: 200, body: { imported: 0, updated: 0, pushed: 0, comments: 0, errors: [], at: tracker.last_sync_at } };
    }
    return null;
  };

  const externalAction = (row: IssueRow, input: Record<string, unknown>, projectId: string): MockResponse => {
    const tracker = trackers.get(projectId);
    const action = input.action;
    if (action === "unlink") {
      if (!row.external) return fail(409, "conflict", `${identifier(row)} is not linked.`);
      log(row, "issue.external_unlinked", {
        provider: row.external.provider,
        key: row.external.key,
        reason: "unlinked by the human",
        reason_msg: { code: "server.issueActivity.unlinkedByHuman" },
      });
      row.external = undefined;
    } else if (action === "push" || action === "link") {
      if (!tracker) return fail(409, "conflict", "No tracker is linked to this project.");
      if (action === "link") {
        const ref = String(input.ref ?? "").trim();
        if (tracker.provider === "jira" && !new RegExp(`^(${tracker.repo}-)?[1-9][0-9]*$`, "i").test(ref)) {
          return fail(400, "invalid_input", "Use a key from the configured Jira project or a numeric ID.");
        }
        const n = Number(ref.replace(/^.*?(\d+)$/, "$1"));
        if (!ref || !Number.isFinite(n) || n <= 0) return fail(400, "invalid_input", "ref names an issue, such as #12.");
        row.external = fakeExternal(tracker, n);
        log(row, "issue.external_linked", { provider: tracker.provider, key: row.external.key });
      } else if (row.external) {
        row.external.synced_at = deps.nowIso();
        log(row, "issue.external_pushed", { provider: tracker.provider, key: row.external.key });
      } else {
        row.external = fakeExternal(tracker, 100 + row.number);
        log(row, "issue.external_pushed", { provider: tracker.provider, key: row.external.key, created: true });
      }
    } else {
      return fail(400, "invalid_input", "action is push, link or unlink.");
    }
    deps.emit("issue.updated", undefined, row.id);
    return { status: 200, body: toDetail(row) };
  };

  const toDetail = (row: IssueRow): IssueDetail => {
    const parent = row.parent_id ? rows.find((candidate) => candidate.id === row.parent_id) : undefined;
    const sourceTask = row.source_task_id ? deps.task(row.source_task_id) : undefined;
    return {
      ...toIssue(row),
      parent: parent ? toRef(parent) : undefined,
      children: rows
        .filter((candidate) => candidate.parent_id === row.id)
        .sort(rankSort)
        .map(toRef),
      blocked_by_issues: row.blocked_by
        .map((id) => rows.find((candidate) => candidate.id === id))
        .filter((blocker): blocker is IssueRow => Boolean(blocker))
        .map(toRef),
      blocking: rows.filter((candidate) => candidate.blocked_by.includes(row.id)).map(toRef),
      task_list: linkedTasks(row).map(taskSummary),
      source_task: sourceTask ? taskSummary(sourceTask) : undefined,
      events: clone(events.filter((event) => event.issue_id === row.id)),
      comments: clone(comments.filter((comment) => comment.issue_id === row.id)),
    };
  };

  const addComment = (row: IssueRow, input: Record<string, unknown>): MockResponse => {
    const body = typeof input.body === "string" ? input.body.trim() : "";
    if (!body) return fail(400, "invalid_input", "A comment needs text.");
    if (body.length > 32 * 1024) return fail(400, "invalid_input", "A comment is at most 32 KiB.");
    commentId += 1;
    const now = deps.nowIso();
    const comment: IssueComment = {
      id: `icm_mock${commentId}`,
      issue_id: row.id,
      source: "platform",
      body,
      created_at: now,
      updated_at: now,
    };
    comments.push(comment);
    log(row, "issue.comment", { comment: comment.id, by: "human" });
    if (row.external) {
      // The mock tracker accepts it at once.
      const id = String(9_000 + commentId);
      comment.external = { provider: row.external.provider, id, url: row.external.url ? `${row.external.url}#comment-${id}` : undefined };
      comment.pushed_at = now;
      log(row, "issue.external_pushed", { provider: row.external.provider, key: row.external.key, fields: ["comment"], comment: comment.id });
    }
    deps.emit("issue.updated", undefined, row.id);
    return { status: 201, body: toDetail(row) };
  };

  /* ── Mutations ────────────────────────────────────────────────────────── */

  const resolve = (value: unknown, projectId: string): IssueRow | undefined => {
    if (typeof value !== "string" || !value.trim()) return undefined;
    const needle = value.trim().toLowerCase();
    return rows.find(
      (row) =>
        row.project_id === projectId &&
        (row.id.toLowerCase() === needle || identifier(row).toLowerCase() === needle),
    );
  };

  const changed = (row: IssueRow) => {
    row.updated_at = deps.nowIso();
    deps.emit("issue.updated", undefined, row.id);
  };

  const setStatus = (
    row: IssueRow,
    status: IssueStatus,
    by: "human" | "task",
    taskId?: string,
  ) => {
    if (row.status === status) return false;
    const from = row.status;
    row.status = status;
    if (closed(status)) row.completed_at = deps.nowIso();
    else row.completed_at = undefined;
    if (status === "in_progress" && !row.started_at) row.started_at = deps.nowIso();
    // An agent's triage decision is one event.
    if (!acting) log(row, "issue.status", { from, to: status, by, task: taskId }, deps.nowIso(), taskId);
    return true;
  };

  /** As on the server: the issue follows its tasks, unless closed. */
  const follow = (row: IssueRow, taskId?: string): boolean => {
    if (closed(row.status)) return false;
    const tasks = linkedTasks(row);
    if (tasks.some((task) => ACTIVE.includes(task.status))) {
      return setStatus(row, "in_progress", "task", taskId);
    }
    if (tasks.some((task) => task.status === "review")) {
      return setStatus(row, "in_review", "task", taskId);
    }
    return false;
  };

  const firstRank = (projectId: string, status: IssueStatus, except?: string) => {
    const inStatus = rows.filter(
      (row) => row.project_id === projectId && row.status === status && row.id !== except,
    );
    return inStatus.length ? Math.min(...inStatus.map((row) => row.sort_order)) - 1024 : 1024;
  };

  const normLabels = (value: unknown): string[] | string => {
    if (!Array.isArray(value)) return "labels must be a list of strings.";
    const out: string[] = [];
    for (const raw of value) {
      if (typeof raw !== "string") return "labels must be a list of strings.";
      const label = raw.trim();
      if (!label) continue;
      if (label.length > 40) return `Label "${label.slice(0, 20)}…" is longer than 40 characters.`;
      if (out.some((item) => item.toLowerCase() === label.toLowerCase())) continue;
      out.push(label);
    }
    if (out.length > 12) return "An issue takes at most 12 labels.";
    return out;
  };

  const checkTitle = (value: unknown): string | { error: string } => {
    const title = typeof value === "string" ? value.trim() : "";
    if (!title) return { error: "title is required." };
    if (title.includes("\n")) return { error: "title must be one line." };
    if (title.length > 200) return { error: "title is longer than 200 characters." };
    return title;
  };

  /** "me" is the signed-in person in the accounts preview. */
  const resolveMe = (value: string): string => (value === "me" ? (deps.currentUserId?.() ?? "me") : value);

  const checkAssignee = (value: unknown): string | { error: string } => {
    if (value === "") return value;
    if (value === "me") return resolveMe(value);
    if (typeof value === "string" && value.startsWith("usr_")) {
      const person = deps.person?.(value);
      if (!person) return { error: `assignee ${value} is no user account.` };
      if (person.disabled) return { error: `${person.name}'s account is disabled; assign someone whose account is on.` };
      return value;
    }
    const agent = typeof value === "string" ? deps.profileSummary(value) : undefined;
    if (agent) {
      return {
        error: `${agent.name} was a named agent, and named agents were archived; assign a person, or start the issue without one`,
      };
    }
    return { error: `assignee must be "", "me" or a user.` };
  };

  const isDescendant = (candidate: IssueRow, ancestor: IssueRow): boolean => {
    let cursor: IssueRow | undefined = candidate;
    const seen = new Set<string>();
    while (cursor?.parent_id && !seen.has(cursor.id)) {
      seen.add(cursor.id);
      if (cursor.parent_id === ancestor.id) return true;
      cursor = rows.find((row) => row.id === cursor?.parent_id);
    }
    return false;
  };

  const blocksTransitively = (from: IssueRow, target: IssueRow): boolean => {
    const stack = [...from.blocked_by];
    const seen = new Set<string>();
    while (stack.length) {
      const id = stack.pop() as string;
      if (id === target.id) return true;
      if (seen.has(id)) continue;
      seen.add(id);
      const row = rows.find((candidate) => candidate.id === id);
      if (row) stack.push(...row.blocked_by);
    }
    return false;
  };

  const applyRelations = (
    row: IssueRow,
    input: Record<string, unknown>,
    projectId: string,
  ): string | null => {
    if ("parent_id" in input) {
      if (input.parent_id === "" || input.parent_id === null) {
        row.parent_id = undefined;
      } else {
        const parent = resolve(input.parent_id, projectId);
        if (!parent) return "The parent issue was not found in this project.";
        if (parent.id === row.id) return "An issue cannot be its own parent.";
        if (isDescendant(parent, row)) return "The parent cannot be one of this issue's sub-issues.";
        row.parent_id = parent.id;
      }
    }
    if ("blocked_by" in input) {
      if (!Array.isArray(input.blocked_by)) return "blocked_by must be a list.";
      const ids: string[] = [];
      for (const value of input.blocked_by) {
        const blocker = resolve(value, projectId);
        if (!blocker) return `Blocker ${String(value)} was not found in this project.`;
        if (blocker.id === row.id) return "An issue cannot block itself.";
        if (blocksTransitively(blocker, row)) return "That blocker would make a loop.";
        if (!ids.includes(blocker.id)) ids.push(blocker.id);
      }
      row.blocked_by = ids;
    }
    return null;
  };

  /** A demo agent proposal, so the triage badge and inbox move in mock mode. */
  const scheduleProposal = () => {
    if (proposalTimer) return;
    proposalTimer = window.setTimeout(() => {
      const projectId = deps.fixtureProjectId;
      const number = (lastNumbers.get(projectId) ?? 0) + 1;
      lastNumbers.set(projectId, number);
      const at = deps.nowIso();
      const row: IssueRow = {
        id: deps.makeId("iss"),
        project_id: projectId,
        number,
        title: "Log lines drop the request id under load",
        description:
          "Above ~400 req/s the JSON log line is written before the middleware sets `request_id`. Seen while streaming the worker logs; out of scope for that task.",
        status: "triage",
        priority: 3,
        labels: ["observability"],
        assignee: "",
        blocked_by: [],
        sort_order: firstRank(projectId, "triage"),
        source: "agent",
        source_task_id: T.logs,
        created_at: at,
        updated_at: at,
      };
      rows.push(row);
      log(row, "issue.proposed", { task: T.logs, title: row.title }, at, T.logs);
      deps.emit("issue.created", T.logs, row.id);
    }, 75_000);
  };

  /* ── Routes ───────────────────────────────────────────────────────────── */

  const listIssues = (url: URL, projectId: string): MockResponse => {
    const split = (key: string) =>
      (url.searchParams.get(key) ?? "")
        .split(",")
        .map((value) => value.trim())
        .filter(Boolean);
    const statuses = split("status");
    const priorities = split("priority").map(Number);
    const labels = split("label").map((label) => label.toLowerCase());
    const assignees = split("assignee");
    const parent = url.searchParams.get("parent_id") ?? "";
    const q = (url.searchParams.get("q") ?? "").trim().toLowerCase();
    const inProject = rows.filter((row) => row.project_id === projectId);
    const counts: Partial<Record<IssueStatus, number>> = {};
    for (const status of STATUSES) {
      counts[status] = inProject.filter((row) => row.status === status).length;
    }
    const parentRow = parent && parent !== "none" ? resolve(parent, projectId) : undefined;
    const issues = inProject
      .filter((row) => !statuses.length || statuses.includes(row.status))
      .filter((row) => !priorities.length || priorities.includes(row.priority))
      .filter(
        (row) =>
          !labels.length || row.labels.some((label) => labels.includes(label.toLowerCase())),
      )
      .filter(
        (row) =>
          !assignees.length ||
          assignees.some((value) =>
            value === "none" ? row.assignee === "" : row.assignee === resolveMe(value),
          ),
      )
      .filter((row) =>
        !parent ? true : parent === "none" ? !row.parent_id : row.parent_id === parentRow?.id,
      )
      .filter(
        (row) =>
          !q ||
          q
            .split(/\s+/)
            .every(
              (word) =>
                row.title.toLowerCase().includes(word) ||
                row.description.toLowerCase().includes(word),
            ) ||
          identifier(row).toLowerCase().includes(q),
      )
      .sort(rankSort)
      .map(toIssue);
    return { status: 200, body: { issues, counts } };
  };

  const createIssue = (input: Record<string, unknown>, projectId: string): MockResponse => {
    if (!projectId) return fail(400, "invalid_input", "An issue needs a project.");
    const title = checkTitle(input.title);
    if (typeof title !== "string") return fail(400, "invalid_input", title.error);
    const description = typeof input.description === "string" ? input.description : "";
    if (description.length > 65_536) {
      return fail(400, "invalid_input", "description is longer than 64 KiB.");
    }
    const status = (input.status ?? "backlog") as IssueStatus;
    if (!STATUSES.includes(status)) return fail(400, "invalid_input", `Unknown status ${String(status)}.`);
    const priority = Number(input.priority ?? 0);
    if (!Number.isInteger(priority) || priority < 0 || priority > 4) {
      return fail(400, "invalid_input", "priority must be 0–4.");
    }
    const labels = input.labels === undefined ? [] : normLabels(input.labels);
    if (typeof labels === "string") return fail(400, "invalid_input", labels);
    const assignee = checkAssignee(input.assignee ?? "");
    if (typeof assignee !== "string") return fail(400, "invalid_input", assignee.error);
    const sourceTask =
      typeof input.source_task_id === "string" ? deps.task(input.source_task_id) : undefined;
    const number = (lastNumbers.get(projectId) ?? 0) + 1;
    const at = deps.nowIso();
    const row: IssueRow = {
      id: deps.makeId("iss"),
      project_id: projectId,
      number,
      title,
      description,
      status,
      priority: priority as IssuePriority,
      labels,
      assignee,
      blocked_by: [],
      sort_order: firstRank(projectId, status),
      source: sourceTask ? "agent" : "human",
      source_task_id: sourceTask?.id,
      created_at: at,
      updated_at: at,
      started_at: status === "in_progress" ? at : undefined,
      completed_at: closed(status) ? at : undefined,
    };
    const relationError = applyRelations(row, input, projectId);
    if (relationError) return fail(400, "invalid_input", relationError);
    lastNumbers.set(projectId, number);
    rows.push(row);
    log(row, sourceTask ? "issue.proposed" : "issue.created", { title }, at, sourceTask?.id);
    deps.emit("issue.created", sourceTask?.id, row.id);
    return { status: 201, body: toDetail(row) };
  };

  /** `place` is the issue it stood after, when an agent moved it too. */
  const patchIssue = (
    row: IssueRow,
    input: Record<string, unknown>,
    projectId: string,
    place?: string,
  ): MockResponse => {
    const fields: string[] = [];
    const name = (id: string) => rows.filter((other) => other.id === id).map(identifier).join();
    const was: Record<string, unknown> = {
      title: row.title, description: row.description, priority: row.priority, labels: row.labels, assignee: row.assignee,
      parent_id: name(row.parent_id ?? ""), blocked_by: row.blocked_by.map(name), status: row.status, rank: place,
    };
    if ("title" in input) {
      const title = checkTitle(input.title);
      if (typeof title !== "string") return fail(400, "invalid_input", title.error);
      if (title !== row.title) fields.push("title");
      row.title = title;
    }
    if ("description" in input) {
      const description = typeof input.description === "string" ? input.description : "";
      if (description !== row.description) fields.push("description");
      row.description = description;
    }
    if ("priority" in input) {
      const priority = Number(input.priority);
      if (!Number.isInteger(priority) || priority < 0 || priority > 4) {
        return fail(400, "invalid_input", "priority must be 0–4.");
      }
      if (priority !== row.priority) fields.push("priority");
      row.priority = priority as IssuePriority;
    }
    if ("labels" in input) {
      const labels = normLabels(input.labels);
      if (typeof labels === "string") return fail(400, "invalid_input", labels);
      if (JSON.stringify(labels) !== JSON.stringify(row.labels)) fields.push("labels");
      row.labels = labels;
    }
    if ("assignee" in input) {
      const assignee = checkAssignee(input.assignee);
      if (typeof assignee !== "string") return fail(400, "invalid_input", assignee.error);
      if (assignee !== row.assignee) fields.push("assignee");
      row.assignee = assignee;
    }
    const before = { parent: row.parent_id, blocked: row.blocked_by.join(",") };
    const relationError = applyRelations(row, input, projectId);
    if (relationError) return fail(400, "invalid_input", relationError);
    if (before.parent !== row.parent_id) fields.push("parent_id");
    if (before.blocked !== row.blocked_by.join(",")) fields.push("blocked_by");
    if ("status" in input) {
      const status = input.status as IssueStatus;
      if (!STATUSES.includes(status)) return fail(400, "invalid_input", `Unknown status ${String(status)}.`);
      if (status !== row.status) row.sort_order = firstRank(projectId, status, row.id);
      // A person's own move is an event of its own.
      if (status !== row.status && (acting || undoing)) fields.push("status");
      setStatus(row, status, "human");
    }
    if (place !== undefined) fields.push("rank");
    if (fields.length) {
      log(row, "issue.updated", { fields, ...(undoing ? { undo: true } : {}), ...(acting ? { was: Object.fromEntries(fields.map((field) => [field, was[field]])) } : {}) });
    }
    changed(row);
    return { status: 200, body: toDetail(row) };
  };

  const moveIssue = (
    row: IssueRow,
    input: Record<string, unknown>,
    projectId: string,
  ): MockResponse => {
    if (input.status !== undefined) {
      const status = input.status as IssueStatus;
      if (!STATUSES.includes(status)) return fail(400, "invalid_input", `Unknown status ${String(status)}.`);
      setStatus(row, status, "human");
    }
    const before = input.before_id ? resolve(input.before_id, projectId) : undefined;
    const after = input.after_id ? resolve(input.after_id, projectId) : undefined;
    if ((input.before_id && !before) || (input.after_id && !after)) {
      return fail(400, "invalid_input", "The neighbour issue was not found.");
    }
    const peers = rows
      .filter((candidate) => candidate.project_id === projectId && candidate.id !== row.id)
      .filter((candidate) => candidate.status === row.status)
      .sort(rankSort);
    if (before) {
      const index = peers.findIndex((candidate) => candidate.id === before.id);
      const previous = index > 0 ? peers[index - 1] : undefined;
      row.sort_order = previous
        ? (previous.sort_order + before.sort_order) / 2
        : before.sort_order - 1024;
    } else if (after) {
      const index = peers.findIndex((candidate) => candidate.id === after.id);
      const next = index >= 0 ? peers[index + 1] : undefined;
      row.sort_order = next ? (after.sort_order + next.sort_order) / 2 : after.sort_order + 1024;
    } else {
      row.sort_order = firstRank(projectId, row.status, row.id);
    }
    changed(row);
    return { status: 200, body: toDetail(row) };
  };

  const leaveParked = (row: IssueRow, action: "accept" | "dismiss", input: Record<string, unknown>): MockResponse => {
    const to: IssueStatus = action === "dismiss" ? "cancelled" : input.status === "todo" ? "todo" : "backlog";
    row.sort_order = firstRank(row.project_id, to, row.id);
    setStatus(row, to, "human");
    log(row, action === "accept" ? "issue.accepted" : "issue.dismissed", input.into ? { to, into: input.into, into_id: input.into_id } : { to });
    changed(row);
    return { status: 200, body: toDetail(row) };
  };

  const as = <T>(by: AgentBy, change: () => T): T => {
    acting = by;
    try {
      return change();
    } finally {
      acting = undefined;
    }
  };

  /** The issue it stands after, "" for the first. */
  const placeOf = (row: IssueRow): string => {
    const peers = rows.filter((other) => other.project_id === row.project_id && other.status === row.status).sort(rankSort);
    const previous = peers[peers.indexOf(row) - 1];
    return previous ? identifier(previous) : "";
  };

  const agent: AgentIssues = {
    detail(ref, projectId) {
      const row = resolve(ref, projectId);
      return row && (toDetail(row) as IssueDetail);
    },
    exportsTo(projectId) {
      const tracker = trackers.get(projectId);
      return tracker?.enabled && tracker.export ? tracker.provider : undefined;
    },
    create: (by, projectId, input) => as(by, () => {
      const created = createIssue(input, projectId);
      if (created.status !== 201) return created;
      const row = rows.find((candidate) => candidate.id === (created.body as { id: string }).id);
      if (!row) return fail(500, "internal_error", "issue vanished");
      row.source = "agent_thread";
      return { status: 201, body: toRef(row) };
    }),
    change: (by, id, what, input) => as(by, () => {
      const row = rows.find((candidate) => candidate.id === id);
      if (!row) return fail(404, "not_found", `Issue ${id} was not found.`);
      if (what === "comment") return addComment(row, input);
      if (what !== "update") return leaveParked(row, what, input);
      const { before, after, ...fields } = input;
      if (!before && !after) return patchIssue(row, fields, row.project_id);
      const place = placeOf(row);
      const moved = moveIssue(row, { before_id: before, after_id: after }, row.project_id);
      return moved.status === 200 ? patchIssue(row, fields, row.project_id, place) : moved;
    }),
    close: (by, id, task) => as(by, () => {
      const row = rows.find((candidate) => candidate.id === id);
      const from = row?.status;
      if (!row || !setStatus(row, "done", "human")) return;
      log(row, "issue.status", { from, to: "done", task }, deps.nowIso(), task);
      changed(row);
    }),
    judged: (by, id, reason, accepted) => as(by, () => {
      const row = rows.find((candidate) => candidate.id === id);
      const from = row?.status;
      if (!row || !setStatus(row, "done", "human")) return;
      log(row, "issue.status", { from, to: "done", reason, ...(accepted ? { accepted } : {}) }, deps.nowIso());
      changed(row);
    }),
    move: (by, id, to, reason) => as(by, () => {
      const row = rows.find((candidate) => candidate.id === id);
      const from = row?.status;
      if (!row || !setStatus(row, to, "human")) return fail(409, "conflict", "the issue cannot move there now");
      log(row, "issue.status", { from, to, reason, accepted: true }, deps.nowIso());
      follow(row);
      changed(row);
      return { status: 200, body: toDetail(row) };
    }),
    saveView: (projectId, input) => addView(input, projectId),
    place(id) {
      const row = rows.find((candidate) => candidate.id === id);
      return row ? placeOf(row) : "";
    },
    putBack(id, { rank, ...fields }) {
      const row = rows.find((candidate) => candidate.id === id);
      if (!row) return fail(404, "not_found", `Issue ${id} was not found.`);
      if (rank !== undefined) moveIssue(row, rank ? { after_id: rank } : {}, row.project_id);
      undoing = true;
      try {
        return patchIssue(row, fields, row.project_id, rank === undefined ? undefined : String(rank));
      } finally {
        undoing = false;
      }
    },
    start: async (by, id, input) => {
      const row = rows.find((candidate) => candidate.id === id);
      return row ? startIssue(row, input, row.project_id, by) : fail(404, "not_found", `Issue ${id} was not found.`);
    },
  };

  const startIssue = async (
    row: IssueRow,
    input: Record<string, unknown>,
    projectId: string,
    by?: AgentBy,
  ): Promise<MockResponse> => {
    const body: Record<string, unknown> = {
      ...input,
      prompt:
        typeof input.prompt === "string" && input.prompt.trim()
          ? input.prompt
          : row.description.trim() || row.title,
      title: typeof input.title === "string" && input.title.trim() ? input.title : row.title,
      issue_id: row.id,
    };
    if (!body.repo_path) body.repo_path = deps.projectPath(projectId);
    const reopen = parked(row.status) || closed(row.status);
    const created = await deps.createTask(body, projectId);
    if (created.status >= 400) return created;
    const taskId = (created.body as Task).id;
    const started = () => {
      if (reopen) setStatus(row, "in_progress", "human", taskId);
      follow(row, taskId);
      log(row, "issue.started", { task: taskId }, deps.nowIso(), taskId);
      changed(row);
      return { status: 201, body: { issue: toDetail(row), task: deps.taskView(taskId) } };
    };
    return by ? as(by, started) : started();
  };

  const labelsOf = (projectId: string) => {
    const counts = new Map<string, { name: string; count: number }>();
    for (const row of rows) {
      if (row.project_id !== projectId) continue;
      for (const label of row.labels) {
        const key = label.toLowerCase();
        const entry = counts.get(key) ?? { name: label, count: 0 };
        entry.count += 1;
        counts.set(key, entry);
      }
    }
    return [...counts.values()].sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
  };

  const settingsOf = (projectId: string): IssueSettings => ({
    project_id: projectId,
    prefix: prefixOf(projectId),
    next_number: (lastNumbers.get(projectId) ?? 0) + 1,
  });

  const viewInput = (input: Record<string, unknown>, view: IssueView): string | null => {
    if ("name" in input) {
      const name = typeof input.name === "string" ? input.name.trim() : "";
      if (!name) return "name is required.";
      view.name = name.slice(0, 80);
    }
    if ("layout" in input) {
      if (input.layout !== "list" && input.layout !== "board") return "layout is list or board.";
      view.layout = input.layout;
    }
    if ("group_by" in input) {
      const allowed: IssueGroupBy[] = ["status", "priority", "assignee", "label", "none"];
      if (!allowed.includes(input.group_by as IssueGroupBy)) return "Unknown group_by.";
      view.group_by = input.group_by as IssueGroupBy;
    }
    if ("filters" in input) {
      view.filters = clone(bodyObject(input.filters)) as IssueViewFilters;
    }
    return null;
  };

  const addView = (input: Record<string, unknown>, projectId: string): MockResponse => {
    const at = deps.nowIso();
    const view: IssueView = {
      id: deps.makeId("ivw"),
      project_id: projectId,
      name: "",
      layout: "list",
      group_by: "status",
      filters: {},
      created_at: at,
      updated_at: at,
    };
    const error = viewInput({ name: "", ...input }, view);
    if (error) return fail(400, "invalid_input", error);
    views.push(view);
    return { status: 201, body: clone(view) };
  };

  const route: IssueMock["route"] = (method, pathname, url, body, projectId) => {
    if (!pathname.startsWith("/api/issue")) return null;
    const input = bodyObject(body);
    scheduleProposal();

    if (pathname === "/api/issue-views" || pathname.startsWith("/api/issue-views/")) {
      const id = pathname.split("/")[3];
      if (!id && method === "GET") {
        return Promise.resolve({
          status: 200,
          body: { views: clone(views.filter((view) => view.project_id === projectId)) },
        });
      }
      if (!id && method === "POST") return Promise.resolve(addView(input, projectId));
      const view = views.find((candidate) => candidate.id === id && candidate.project_id === projectId);
      if (!view) return Promise.resolve(fail(404, "not_found", `View ${id} was not found.`));
      if (method === "PATCH") {
        const error = viewInput(input, view);
        if (error) return Promise.resolve(fail(400, "invalid_input", error));
        view.updated_at = deps.nowIso();
        return Promise.resolve({ status: 200, body: clone(view) });
      }
      if (method === "DELETE") {
        views.splice(views.indexOf(view), 1);
        return Promise.resolve({ status: 200, body: { deleted: true, id: view.id } });
      }
      return null;
    }

    if (pathname === "/api/issues") {
      if (method === "GET") return Promise.resolve(listIssues(url, projectId));
      if (method === "POST") return Promise.resolve(createIssue(input, projectId));
      return null;
    }
    if (pathname === "/api/issues/labels" && method === "GET") {
      return Promise.resolve({ status: 200, body: { labels: labelsOf(projectId) } });
    }
    if (pathname === "/api/issues/settings") {
      if (method === "GET") return Promise.resolve({ status: 200, body: settingsOf(projectId) });
      if (method === "PATCH") {
        const prefix = typeof input.prefix === "string" ? input.prefix.trim().toUpperCase() : "";
        if (!/^[A-Z][A-Z0-9]{1,5}$/.test(prefix)) {
          return Promise.resolve(
            fail(400, "invalid_input", "prefix is 2–6 letters or digits and starts with a letter."),
          );
        }
        prefixes.set(projectId, prefix);
        for (const row of rows) {
          if (row.project_id === projectId) deps.emit("issue.updated", undefined, row.id);
        }
        return Promise.resolve({ status: 200, body: settingsOf(projectId) });
      }
      return null;
    }

    if (pathname === "/api/issues/tracker" || pathname.startsWith("/api/issues/tracker/")) {
      const response = trackerRoute(pathname, method, input, projectId);
      return response ? Promise.resolve(response) : null;
    }

    const match = pathname.match(/^\/api\/issues\/([^/]+)(?:\/(move|start|accept|dismiss|tasks|external|comments))?(?:\/([^/]+))?$/);
    if (!match) return null;
    const id = decodeURIComponent(match[1]);
    const action = match[2];
    const sub = match[3] ? decodeURIComponent(match[3]) : undefined;
    const row = resolve(id, projectId);
    if (!row) return Promise.resolve(fail(404, "not_found", `Issue ${id} was not found.`));

    if (!action) {
      if (method === "GET") return Promise.resolve({ status: 200, body: toDetail(row) });
      if (method === "PATCH") return Promise.resolve(patchIssue(row, input, projectId));
      if (method === "DELETE") {
        for (const task of linkedTasks(row)) task.issue_id = undefined;
        for (const child of rows) {
          if (child.parent_id === row.id) child.parent_id = undefined;
          child.blocked_by = child.blocked_by.filter((blocker) => blocker !== row.id);
        }
        rows.splice(rows.indexOf(row), 1);
        deps.emit("issue.deleted", undefined, row.id);
        return Promise.resolve({ status: 200, body: { deleted: true, id: row.id } });
      }
      return null;
    }
    if (method === "POST" && action === "move") {
      return Promise.resolve(moveIssue(row, input, projectId));
    }
    if (method === "POST" && action === "start") return startIssue(row, input, projectId);
    if (method === "POST" && action === "external") {
      return Promise.resolve(externalAction(row, input, projectId));
    }
    if (method === "POST" && action === "comments") {
      return Promise.resolve(addComment(row, input));
    }
    if (method === "POST" && (action === "accept" || action === "dismiss")) {
      if (!parked(row.status)) {
        return Promise.resolve(
          fail(409, "illegal_transition", `${identifier(row)} is not in triage or deferred.`),
        );
      }
      if (action === "accept" && input.status !== undefined && input.status !== "backlog" && input.status !== "todo") {
        return Promise.resolve(fail(400, "invalid_input", "accept takes backlog or todo."));
      }
      return Promise.resolve(leaveParked(row, action, input));
    }
    if (action === "tasks" && method === "POST" && !sub) {
      const taskId = typeof input.task_id === "string" ? input.task_id.trim() : "";
      const task = taskId ? deps.task(taskId) : undefined;
      if (!task || (task.project_id && task.project_id !== projectId)) {
        return Promise.resolve(fail(400, "invalid_input", `Task ${taskId} was not found in this project.`));
      }
      const previous = task.issue_id ? rows.find((candidate) => candidate.id === task.issue_id) : undefined;
      task.issue_id = row.id;
      log(row, "issue.task_linked", { task: task.id }, deps.nowIso(), task.id);
      if (previous && previous !== row) {
        log(previous, "issue.task_unlinked", { task: task.id }, deps.nowIso(), task.id);
        changed(previous);
      }
      follow(row, task.id);
      changed(row);
      deps.emit("task.updated", task.id);
      return Promise.resolve({ status: 200, body: toDetail(row) });
    }
    if (action === "tasks" && method === "DELETE" && sub) {
      const task = deps.task(sub);
      if (!task || task.issue_id !== row.id) {
        return Promise.resolve(fail(404, "not_found", `Task ${sub} is not linked to ${identifier(row)}.`));
      }
      task.issue_id = undefined;
      log(row, "issue.task_unlinked", { task: task.id }, deps.nowIso(), task.id);
      changed(row);
      deps.emit("task.updated", task.id);
      return Promise.resolve({ status: 200, body: toDetail(row) });
    }
    return null;
  };

  return {
    route,
    ref(issueId) {
      const row = issueId ? rows.find((candidate) => candidate.id === issueId) : undefined;
      return row ? toRef(row) : undefined;
    },
    resolveId(value, projectId) {
      return resolve(value, projectId)?.id;
    },
    fileFromTrigger(triggerId, title, description, projectId) {
      const created = createIssue(
        { title: title.slice(0, 200) || "Trigger call", description, status: "triage" },
        projectId,
      );
      const detail = created.body as { id: string; identifier: string };
      const row = rows.find((candidate) => candidate.id === detail.id);
      if (row) {
        row.source = "trigger";
        row.source_trigger_id = triggerId;
      }
      return { id: detail.id, identifier: detail.identifier, status: "triage" };
    },
    fileFromThread(projectId, fields) {
      const created = createIssue(
        { title: fields.title, description: fields.description ?? "", priority: fields.priority ?? 0, labels: fields.labels ?? [], status: "triage" },
        projectId,
      );
      if (created.status !== 201) return created;
      const row = rows.find((candidate) => candidate.id === (created.body as { id: string }).id);
      if (!row) return fail(500, "internal_error", "issue vanished");
      row.source = "agent_thread";
      return { status: 201, body: toRef(row) };
    },
    agent,
    dismissed(issueId) {
      for (let i = events.length - 1; i >= 0; i--) {
        const event = events[i];
        if (event.issue_id !== issueId) continue;
        if (event.type === "issue.dismissed") return true;
        if (event.type === "issue.accepted") return false;
      }
      return false;
    },
    statusOf(issueId) {
      return issueId ? rows.find((candidate) => candidate.id === issueId)?.status : undefined;
    },
    assignedTo(assignee, projectId) {
      const open: IssueStatus[] = ["backlog", "todo", "in_progress", "in_review"];
      const rank = (priority: number) => (priority === 0 ? 99 : priority);
      return rows
        .filter((row) => row.assignee === assignee && open.includes(row.status))
        .filter((row) => !projectId || row.project_id === projectId)
        .sort((a, b) => rank(a.priority) - rank(b.priority) || b.updated_at.localeCompare(a.updated_at))
        .map((row) => ({
          id: row.id,
          project_id: row.project_id,
          identifier: identifier(row),
          title: row.title,
          status: row.status,
          priority: row.priority,
          updated_at: row.updated_at,
        }));
    },
    sourceRows(projectId) {
      return rows
        .filter((row) => row.project_id === projectId)
        .map((row) => ({
          id: row.id, identifier: identifier(row), title: row.title, status: row.status, assignee: row.assignee,
          created_at: row.created_at, updated_at: row.updated_at, completed_at: row.completed_at,
        }));
    },
    identifierOf(issueId) {
      const row = issueId ? rows.find((candidate) => candidate.id === issueId) : undefined;
      return row ? identifier(row) : undefined;
    },
    onTaskChanged(task) {
      if (!task.issue_id) return;
      const row = rows.find((candidate) => candidate.id === task.issue_id);
      if (!row) return;
      // Only a move publishes issue.updated; the pages also refetch on
      // task.updated for the latest-task lamp.
      if (follow(row, task.id)) changed(row);
    },
  };
}
