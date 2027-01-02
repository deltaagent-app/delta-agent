/*
 * Mock of each person's own notifications: GET/PATCH
 * /api/me/notifications, GET /api/waiting and the task watch routes
 * (GET /api/tasks/{id}/watchers, PUT/DELETE /api/tasks/{id}/watch), and the
 * notification tray (GET /api/notifications, POST /api/notifications/read).
 *
 * Without the accounts preview everyone is the operator: the waiting list
 * holds every question and review and the issues assigned to "me", and the
 * per-person routes answer 400 no_account as the server does. In the preview
 * (?accounts=1) Ada briefed every fixture task except the one Bob did, and
 * Bob watches one of Ada's, so ?role=operator shows a different list.
 */
import type {
  DashboardRun,
  DesktopAlert,
  Notification,
  NotificationEvent,
  Notifications,
  NotifyPrefs,
  NotifyTasks,
  OpenBakeOff,
  PersonRef,
  QuietHours,
  ServerEventType,
  Task,
  TaskWatchers,
  User,
  WaitingBakeOff,
  WaitingIssue,
  WaitingOnMe,
  WaitingTask,
  WaitingWhy,
} from "./api";
import type { MockResponse } from "./mock";

export interface NotifyPeopleMockDeps {
  nowIso(): string;
  /** Every mock task. */
  tasks(): Task[];
  /** A task as a dashboard card. */
  dashboardRun(taskId: string): DashboardRun | undefined;
  /** A project's name. */
  projectName(id: string): string | undefined;
  /** The signed-in person in the accounts preview, if any. */
  currentUser(): User | null;
  /** True when the accounts preview is on. */
  accounts(): boolean;
  /** An account by id. */
  person(id: string): PersonRef | undefined;
  /** The server's quiet hours. */
  serverQuietHours(): QuietHours;
  /** The open issues assigned to assignee ("me" or a user id). */
  assignedIssues(assignee: string, projectId: string | undefined): WaitingIssue[];
  /** The undecided bake-offs, ready ones first. */
  openBakeOffs(projectId: string | undefined): OpenBakeOff[];
  /** Who briefed a fixture task in the preview. */
  owner(task: Task): string | undefined;
  /** [ui] notifications: server alerts on. */
  serverAlerts(): boolean;
  /** Whether quiet hours hold notifications now, and until when. */
  quietState(quiet: QuietHours): { active: boolean; until?: string };
  emit(type: ServerEventType, taskId?: string): void;
}

export interface NotifyPeopleMock {
  route(method: string, pathname: string, body: unknown, query: URLSearchParams): MockResponse | null;
  /** Bob watches one of Ada's tasks from the start. */
  seedWatch(taskId: string, userId: string): void;
  /**
   * A signed-in person's answer to a tab's desktop check, as the server's
   * DesktopAlertFor; null without an account (the server-wide rule).
   */
  desktopAlertFor(projectId: string, taskId: string, event: string): DesktopAlert | null;
}

const TAB_EVENTS: NotificationEvent[] = ["needs_input", "review", "failed", "bake_off_ready", "agent_schedule", "agent_waiting"];
const TASKS: NotifyTasks[] = ["mine", "unowned", "all"];

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function bodyObject(body: unknown): Record<string, unknown> {
  return body && typeof body === "object" ? (body as Record<string, unknown>) : {};
}

const clone = <T>(value: T): T => JSON.parse(JSON.stringify(value)) as T;

interface StoredPrefs {
  tasks: NotifyTasks;
  events: NotificationEvent[];
  push: boolean;
  desktop: boolean;
  quiet_hours: QuietHours | null;
  updated_at?: string;
}

const DEFAULT_PREFS: StoredPrefs = {
  tasks: "unowned",
  events: [...TAB_EVENTS],
  push: true,
  desktop: true,
  quiet_hours: null,
};

export function createNotifyPeopleMock(deps: NotifyPeopleMockDeps): NotifyPeopleMock {
  const prefs = new Map<string, StoredPrefs>();
  const watches = new Map<string, Set<string>>();

  // Per reader ("" without accounts): entry id to the time its news was read.
  const reads = new Map<string, Map<string, string>>();

  const prefsOf = (userId: string): StoredPrefs => prefs.get(userId) ?? clone(DEFAULT_PREFS);

  function view(userId: string): NotifyPrefs {
    const stored = prefsOf(userId);
    return clone({
      tasks: stored.tasks,
      events: stored.events,
      push: stored.push,
      desktop: stored.desktop,
      quiet_hours: stored.quiet_hours,
      server_quiet_hours: deps.serverQuietHours(),
      quiet: followedQuiet(stored),
      saved: Boolean(stored.updated_at),
      ...(stored.updated_at ? { updated_at: stored.updated_at } : {}),
    });
  }

  /** The quiet hours a person follows, read now. */
  function followedQuiet(stored: StoredPrefs): { active: boolean; until?: string } {
    const quiet = stored.quiet_hours ?? deps.serverQuietHours();
    return quiet.enabled ? deps.quietState(quiet) : { active: false };
  }

  function why(task: Task, userId: string): WaitingWhy | "" {
    const owner = deps.owner(task);
    if (owner && owner === userId) return "briefed";
    if (watches.get(task.id)?.has(userId)) return "watching";
    const tasks = prefsOf(userId).tasks;
    if (tasks === "all") return "all";
    if (tasks === "unowned" && !owner) return "unowned";
    return "";
  }

  /** Why a bake-off reaches a person: the strongest reason of its contenders. */
  function bakeOffWhy(bakeOff: OpenBakeOff, userId: string): WaitingWhy | "" {
    const ids = new Set(bakeOff.contenders.map((contender) => contender.task_id));
    const reasons = deps.tasks().filter((task) => ids.has(task.id)).map((task) => why(task, userId));
    return (["briefed", "watching", "all", "unowned"] as const).find((reason) => reasons.includes(reason)) ?? "";
  }

  function watchers(taskId: string, userId: string | undefined): TaskWatchers | null {
    const task = deps.tasks().find((candidate) => candidate.id === taskId);
    if (!task) return null;
    const owner = deps.owner(task);
    const ids = [...(watches.get(taskId) ?? [])];
    const reason = userId ? why(task, userId) : "";
    return {
      task_id: taskId,
      owner: owner ? (deps.person(owner) ?? { id: owner, name: owner }) : null,
      watchers: ids.map((id) => deps.person(id) ?? { id, name: id }),
      watching: Boolean(userId && ids.includes(userId)),
      ...(reason ? { why: reason } : {}),
    };
  }

  function waiting(projectId: string | undefined): WaitingOnMe {
    const user = deps.accounts() ? deps.currentUser() : null;
    const questions: WaitingTask[] = [];
    const review: WaitingTask[] = [];
    for (const task of deps.tasks()) {
      if (task.status !== "needs_input" && (task.status !== "review" || task.question)) continue;
      if (projectId && task.project_id !== projectId) continue;
      const reason: WaitingWhy | "" = user ? why(task, user.id) : "operator";
      if (!reason) continue;
      const run = deps.dashboardRun(task.id);
      if (!run) continue;
      const item: WaitingTask = { ...run, ...(task.project_id ? { project_id: task.project_id } : {}), why: reason };
      (task.status === "needs_input" ? questions : review).push(item);
    }
    const oldestFirst = (a: WaitingTask, b: WaitingTask) =>
      Date.parse(a.last_activity_at) - Date.parse(b.last_activity_at);
    questions.sort(oldestFirst);
    review.sort(oldestFirst);
    const issues = deps.assignedIssues(user ? user.id : "me", projectId);
    const bakeOffs: WaitingBakeOff[] = deps.openBakeOffs(projectId).flatMap((bakeOff) => {
      if (bakeOff.state !== "ready") return [];
      const reason = user ? bakeOffWhy(bakeOff, user.id) : "operator";
      return reason ? [{ ...bakeOff, why: reason }] : [];
    });
    return {
      personal: Boolean(user),
      ...(user ? { tasks: prefsOf(user.id).tasks } : {}),
      questions,
      review,
      bake_offs: bakeOffs,
      issues,
      counts: {
        questions: questions.length,
        review: review.length,
        bake_offs: bakeOffs.length,
        issues: issues.length,
        total: questions.length + review.length + bakeOffs.length + issues.length,
      },
      generated_at: deps.nowIso(),
    };
  }

  const TRAY_ORDER = ["needs_input", "failed", "bake_off_ready", "review"];

  /** What waits in every project now, as the server's NotificationsFor. */
  function tray(): Notifications {
    const user = deps.accounts() ? deps.currentUser() : null;
    const read = reads.get(user?.id ?? "");
    const place = (projectId: string | undefined) => ({
      ...(projectId ? { project_id: projectId } : {}),
      ...(projectId && deps.projectName(projectId) ? { project_name: deps.projectName(projectId) } : {}),
    });
    const open = waiting(undefined);
    const ready = open.bake_offs ?? [];
    const contenders = new Set(ready.flatMap((bakeOff) => bakeOff.contenders.map(({ task_id }) => task_id)));
    const items: Omit<Notification, "read">[] = [
      ...open.questions.map((task) => ({
        id: `task:${task.task_id}`, kind: "needs_input" as const, task_id: task.task_id, title: task.title,
        text: task.dialog?.question ?? task.dialog?.title ?? task.pending_prompt, at: task.last_activity_at, ...place(task.project_id),
      })),
      ...open.review.filter((task) => !contenders.has(task.task_id)).map((task) => ({
        id: `task:${task.task_id}`, kind: "review" as const, task_id: task.task_id, title: task.title,
        at: task.last_activity_at, ...place(task.project_id),
      })),
      ...deps.tasks()
        .filter((task) => task.status === "failed" && !contenders.has(task.id) && (!user || why(task, user.id)))
        .map((task) => ({
          id: `task:${task.id}`, kind: "failed" as const, task_id: task.id, title: task.title, text: task.error,
          at: task.updated_at, ...place(task.project_id),
        })),
      ...ready.map((bakeOff) => ({
        id: `bake_off:${bakeOff.id}`, kind: "bake_off_ready" as const, bake_off_id: bakeOff.id, title: bakeOff.title,
        at: bakeOff.ready_at ?? bakeOff.last_activity_at, ...place(bakeOff.project_id),
      })),
    ];
    const listed = items
      .map((item) => ({ ...item, read: Date.parse(read?.get(item.id) ?? "") >= Date.parse(item.at) }))
      .sort((a, b) => TRAY_ORDER.indexOf(a.kind) - TRAY_ORDER.indexOf(b.kind) || Date.parse(b.at) - Date.parse(a.at));
    return {
      items: listed,
      unread: listed.filter((item) => !item.read).length,
      needs_input: open.questions.length,
      generated_at: deps.nowIso(),
    };
  }

  function markRead(body: unknown): MockResponse {
    const input = bodyObject(body).items;
    if (!Array.isArray(input) || !input.length) return fail(400, "invalid_input", "items must name at least one notification");
    const reader = (deps.accounts() ? deps.currentUser()?.id : undefined) ?? "";
    const read = reads.get(reader) ?? new Map<string, string>();
    const listed = new Set(tray().items.map((item) => item.id));
    for (const { id, at } of input as { id: string; at: string }[]) if (listed.has(id)) read.set(id, at);
    reads.set(reader, read);
    return { status: 200, body: tray() };
  }

  function patchPrefs(userId: string, body: unknown): MockResponse {
    const input = bodyObject(body);
    const next = prefsOf(userId);
    if (input.tasks !== undefined) {
      if (!TASKS.includes(input.tasks as NotifyTasks)) {
        return fail(400, "invalid_input", "tasks must be mine, unowned or all");
      }
      next.tasks = input.tasks as NotifyTasks;
    }
    if (input.events !== undefined) {
      if (!Array.isArray(input.events)) return fail(400, "invalid_input", "events must be a list");
      const events: NotificationEvent[] = [];
      for (const raw of input.events) {
        if (!TAB_EVENTS.includes(raw as NotificationEvent)) {
          return fail(400, "invalid_input", `events: an open tab alerts about ${TAB_EVENTS.join(", ")} only, not "${String(raw)}"`);
        }
        if (!events.includes(raw as NotificationEvent)) events.push(raw as NotificationEvent);
      }
      next.events = events;
    }
    if (typeof input.push === "boolean") next.push = input.push;
    if (typeof input.desktop === "boolean") next.desktop = input.desktop;
    if (input.use_server_quiet_hours === true) {
      if (input.quiet_hours !== undefined) {
        return fail(400, "invalid_input", "give quiet_hours or use_server_quiet_hours, not both");
      }
      next.quiet_hours = null;
    } else if (input.quiet_hours && typeof input.quiet_hours === "object") {
      const q = input.quiet_hours as QuietHours;
      if (q.enabled && !q.start && !(q.all_day ?? []).length) {
        return fail(400, "invalid_input", "quiet_hours: enabled quiet hours need a start and end time or at least one whole day");
      }
      next.quiet_hours = clone({ ...q, all_day: q.all_day ?? [] });
    }
    next.updated_at = deps.nowIso();
    prefs.set(userId, next);
    deps.emit("settings.updated");
    return { status: 200, body: view(userId) };
  }

  const noAccount = () =>
    fail(
      400,
      "no_account",
      "this request is not signed in to a user account: the operator token and an instance without accounts have none",
    );

  return {
    desktopAlertFor(_projectId, taskId, event) {
      const user = deps.accounts() ? deps.currentUser() : null;
      if (!user) return null;
      if (!deps.serverAlerts()) return { alert: false, reason: "off" };
      const stored = prefsOf(user.id);
      if (!stored.desktop || (event && !stored.events.includes(event as NotificationEvent))) {
        return { alert: false, reason: "muted" };
      }
      const task = taskId ? deps.tasks().find((candidate) => candidate.id === taskId) : undefined;
      const bakeOff =
        event === "bake_off_ready"
          ? deps.openBakeOffs(undefined).find((open) => open.contenders.some((contender) => contender.task_id === taskId))
          : undefined;
      if (bakeOff ? !bakeOffWhy(bakeOff, user.id) : task && !why(task, user.id)) return { alert: false, reason: "not_yours" };
      const quiet = followedQuiet(stored);
      if (quiet.active) {
        return { alert: false, reason: "quiet_hours", ...(quiet.until ? { quiet_until: quiet.until } : {}) };
      }
      return { alert: true };
    },
    seedWatch(taskId, userId) {
      const set = watches.get(taskId) ?? new Set<string>();
      set.add(userId);
      watches.set(taskId, set);
    },
    route(method, pathname, body, query) {
      const user = deps.accounts() ? deps.currentUser() : null;
      if (pathname === "/api/me/notifications") {
        if (!user) return noAccount();
        if (method === "GET") return { status: 200, body: view(user.id) };
        if (method === "PATCH") return patchPrefs(user.id, body);
        return null;
      }
      if (pathname === "/api/waiting" && method === "GET") {
        return { status: 200, body: waiting(query.get("project_id") || undefined) };
      }
      if (pathname === "/api/notifications" && method === "GET") return { status: 200, body: tray() };
      if (pathname === "/api/notifications/read" && method === "POST") return markRead(body);
      const watch = /^\/api\/tasks\/([^/]+)\/(watchers|watch)$/.exec(pathname);
      if (!watch) return null;
      const taskId = decodeURIComponent(watch[1]);
      if (watch[2] === "watchers" && method === "GET") {
        const result = watchers(taskId, user?.id);
        return result ? { status: 200, body: result } : fail(404, "not_found", `task ${taskId} not found`);
      }
      if (watch[2] === "watch" && (method === "PUT" || method === "DELETE")) {
        if (!user) return noAccount();
        if (!deps.tasks().some((candidate) => candidate.id === taskId)) {
          return fail(404, "not_found", `task ${taskId} not found`);
        }
        const set = watches.get(taskId) ?? new Set<string>();
        if (method === "PUT") set.add(user.id);
        else set.delete(user.id);
        watches.set(taskId, set);
        const result = watchers(taskId, user.id);
        return result ? { status: 200, body: result } : fail(404, "not_found", `task ${taskId} not found`);
      }
      return null;
    },
  };
}
