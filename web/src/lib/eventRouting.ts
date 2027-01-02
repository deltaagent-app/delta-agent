import type { ServerEvent } from "./api";

/**
 * Which server events each kind of read cares about.
 *
 * SSE frames are thin notifications: routing by type and id keeps a burst of
 * one task's messages from refetching the dashboard, project list or other
 * pages. `resync` is handled by useEventRefresh itself and always refetches.
 */

/** task.* and run.*: one task's own state and its current run. */
export function isTaskLifecycleEvent(event: ServerEvent): boolean {
  return event.type.startsWith("task.") || event.type.startsWith("run.");
}

/** Task lists and counts also follow the queue order. */
export function isTaskListEvent(event: ServerEvent): boolean {
  return isTaskLifecycleEvent(event) || event.type === "queue.updated";
}

export function isIssueEvent(event: ServerEvent): boolean {
  return event.type.startsWith("issue.");
}

export function isArtifactEvent(event: ServerEvent): boolean {
  return event.type.startsWith("artifact.");
}

export function isLearningEvent(event: ServerEvent): boolean {
  return event.type.startsWith("learning.");
}

/** GET /api/dashboard: counts, active work, queue, bake-offs, health and runtime. */
export function isDashboardEvent(event: ServerEvent): boolean {
  return (
    isTaskListEvent(event) ||
    isLearningEvent(event) ||
    event.type === "bake_off.ready" ||
    event.type === "herdr.status" ||
    event.type === "health.updated" ||
    event.type === "updates.updated" ||
    event.type === "settings.updated"
  );
}

/** GET /api/waiting: questions, reviews, ready bake-offs and assigned issues. */
export function isWaitingEvent(event: ServerEvent): boolean {
  return (
    isTaskListEvent(event) ||
    isIssueEvent(event) ||
    event.type === "bake_off.ready" ||
    event.type === "settings.updated"
  );
}

/** GET /api/notifications: what waits in every project. Issues are not in it. */
export function isNotificationEvent(event: ServerEvent): boolean {
  return (
    isTaskListEvent(event) ||
    event.type === "bake_off.ready" ||
    event.type === "settings.updated"
  );
}

/** GET /api/projects: task and skill counts plus project settings. */
export function isProjectListEvent(event: ServerEvent): boolean {
  return (
    isTaskListEvent(event) ||
    isLearningEvent(event) ||
    event.type === "settings.updated"
  );
}

/** Schedules and triggers: a blocking task's status and a trigger's last task or issue. */
export function isAutomationEvent(event: ServerEvent): boolean {
  return isTaskListEvent(event) || isIssueEvent(event) || event.type === "settings.updated";
}

/** Whether an event names this task. */
export function belongsToTask(event: ServerEvent, taskId: string): boolean {
  return event.task_id === taskId;
}

/** Whether an artifact event is about this artifact. */
export function isArtifactFor(event: ServerEvent, artifactId: string): boolean {
  return isArtifactEvent(event) && (!event.artifact_id || event.artifact_id === artifactId);
}

/**
 * Events that can change GET /api/tasks/{id}. A task's view carries its
 * parent, children, subtasks and dependency, so those tasks' events matter
 * too; task.created may add a child or subtask not known yet.
 */
export function isTaskDetailEvent(
  event: ServerEvent,
  taskId: string,
  relatedIds: ReadonlySet<string> = new Set(),
): boolean {
  if (event.type === "queue.updated") return true;
  if (event.type === "check.updated") return event.task_id === taskId;
  if (!isTaskLifecycleEvent(event)) return false;
  if (event.type === "task.created") return true;
  if (!event.task_id) return true;
  return event.task_id === taskId || relatedIds.has(event.task_id);
}

/** Events that change the task's terminal drawer. */
export function isTerminalEvent(event: ServerEvent, taskId: string): boolean {
  if (event.type === "check.updated") return event.task_id === taskId;
  if (!event.type.startsWith("task.") && !event.type.startsWith("run.")) return false;
  return !event.task_id || event.task_id === taskId;
}
