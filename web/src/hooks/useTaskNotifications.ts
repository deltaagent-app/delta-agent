import { useEffect, useRef, useSyncExternalStore } from "react";
import {
  ApiError,
  getBakeOff,
  getDesktopAlert,
  getPush,
  getSettings,
  getTask,
  listAgentSchedules,
  type AgentDialog,
  type ServerEvent,
  type Task,
} from "../lib/api";
import { runSkipped } from "../lib/agentSchedules";
import { bakeOffHref } from "../lib/bakeOffs";
import { threadHref } from "../lib/modes";
import { getPushLocal, pushCoversThisBrowser } from "../lib/push";
import {
  notificationPermission,
  notificationsEnabled,
  notificationsSupported,
  showTaskNotification,
  subscribeNotifications,
} from "../lib/notifications";
import type { ServerEventHub } from "../lib/serverEvents";
import { askedHost } from "../lib/sandboxAsk";
import { t } from "../i18n";

/** How long a review or failure alert of a task holds back the next one. */
const DEDUPE_WINDOW_MS = 90_000;
/** How long a check that the server still lists this browser's push device holds. */
const PUSH_CHECK_MS = 60_000;

let pushCheck: { at: number; deviceId: string; listed: boolean } | null = null;

/**
 * This browser gets Web Push for these events, so an in-tab alert would only
 * repeat it. The stored device id is checked against the server now and then:
 * a device removed elsewhere must not silence the tab.
 */
async function pushDeliversHere(): Promise<boolean> {
  const local = getPushLocal();
  if (!pushCoversThisBrowser(local) || !local.deviceId) return false;
  const now = Date.now();
  if (pushCheck && pushCheck.deviceId === local.deviceId && now - pushCheck.at < PUSH_CHECK_MS) {
    return pushCheck.listed;
  }
  try {
    const info = await getPush();
    const listed = info.devices.some((device) => device.id === local.deviceId);
    pushCheck = { at: now, deviceId: local.deviceId, listed };
    return listed;
  } catch {
    // An older server without push, or a blip: alert in the tab.
    return false;
  }
}

/**
 * Whether the server lets this tab alert about this kind of event of a task
 * now. Without an account: [ui] notifications, the [notifications.desktop]
 * project filter and quiet hours, the rule herdr's popup follows. A signed-in
 * person's tab follows their own preferences, and alerts only about a task
 * that concerns them (they briefed or watch it). An older server without the
 * check (404) leaves the alert on; any other failure keeps it quiet, the
 * safer side at night.
 */
async function desktopAllows(
  task: Pick<Task, "id" | "project_id">,
  kind: "needs_input" | "review" | "failed" | "bake_off_ready",
): Promise<boolean> {
  try {
    return (await getDesktopAlert(task.project_id, undefined, { taskId: task.id, event: kind })).alert;
  } catch (error) {
    return error instanceof ApiError && error.status === 404;
  }
}

/** The first line of a dialog field, trimmed. */
function firstLine(text: string | undefined): string {
  return (text ?? "").trim().split("\n", 1)[0].trim();
}

/** The question a dialog asks, as herdr's popup and a push word it. */
function dialogLine(dialog: AgentDialog | undefined): string {
  if (!dialog) return "";
  let head = (dialog.title ?? "").trim();
  const context = firstLine(dialog.context);
  if (context) head = head ? t("useTaskNotifications.dialog.withContext", { title: head, context }) : context;
  const parts = [head, firstLine(dialog.question)].filter(Boolean);
  const line = parts.join(" · ");
  return line.length > 300 ? `${line.slice(0, 299)}…` : line;
}

/** What the task's sandbox asks, in one line. */
function askedLine(task: Task): string {
  const question = task.sandbox_questions?.find(({ status }) => status === "pending");
  if (!question) return "";
  return question.kind === "push"
    ? t("waitingOnMe.sandbox.push", { branch: question.branch ?? "" })
    : t("waitingOnMe.sandbox.host", { host: askedHost(question) });
}

/** What the alert of a task of this kind says. */
function taskAlert(
  task: Task,
  kind: "needs_input" | "review" | "failed",
): { title: string; body: string } {
  switch (kind) {
    case "needs_input":
      return {
        title: t("useTaskNotifications.needsInput.title", { task: task.title }),
        body: dialogLine(task.dialog) || askedLine(task) || t("useTaskNotifications.needsInput.body"),
      };
    case "review":
      return {
        title: t("useTaskNotifications.review.title", { task: task.title }),
        body: t("useTaskNotifications.review.body"),
      };
    case "failed":
      return {
        title: t("useTaskNotifications.failed.title", { task: task.title }),
        body: task.error || t("useTaskNotifications.failed.body"),
      };
  }
}

/**
 * The alert of a bake-off whose contenders have all settled. The server sends
 * `bake_off.ready` once per bake-off, so there is nothing to dedupe here.
 */
async function alertBakeOffReady(
  id: string,
  contenderId: string,
  navigate: (to: string) => void,
): Promise<void> {
  const [bakeOff, pushed] = await Promise.all([getBakeOff(id), pushDeliversHere()]);
  // Decided meanwhile: nothing waits any more.
  if (pushed || bakeOff.decision || document.visibilityState !== "hidden") return;
  if (!(await desktopAllows({ id: contenderId, project_id: bakeOff.project_id }, "bake_off_ready"))) return;
  if (document.visibilityState !== "hidden") return;
  const path = bakeOffHref(id);
  await showTaskNotification({
    taskId: contenderId,
    title: t("useTaskNotifications.bakeOffReady.title", { bakeOff: bakeOff.title }),
    body: t("useTaskNotifications.bakeOffReady.body", { count: bakeOff.contenders.length }),
    tag: `platform-bake_off_ready-${id}`,
    path,
    onOpen: () => navigate(path),
  });
}

/**
 * The alert of a scheduled Agent run that ended. The server sends
 * `agent_schedule.run` once per run, to its owner's tabs only. It says what
 * happened, never the question or the answer: a screen may be shared.
 */
async function alertAgentSchedule(thread: string, turn: number, navigate: (to: string) => void): Promise<void> {
  const [{ schedules }, pushed] = await Promise.all([listAgentSchedules(thread), pushDeliversHere()]);
  const schedule = schedules.find((candidate) => candidate.last_run?.turn === turn);
  if (pushed || !schedule?.last_run || document.visibilityState !== "hidden") return;
  if (!(await getDesktopAlert("", undefined, { event: "agent_schedule" })).alert) return;
  if (document.visibilityState !== "hidden") return;
  const { state, failure } = schedule.last_run;
  const path = threadHref(thread);
  await showTaskNotification({
    title:
      state === "completed"
        ? t("useTaskNotifications.agentSchedule.ready")
        : runSkipped(failure)
          ? t("useTaskNotifications.agentSchedule.skipped")
          : t("useTaskNotifications.agentSchedule.failed"),
    body: schedule.stopped
      ? t("useTaskNotifications.agentSchedule.stopped", { count: schedule.failures })
      : state === "completed"
        ? t("useTaskNotifications.agentSchedule.read")
        : t("useTaskNotifications.agentSchedule.why"),
    tag: `platform-agent_schedule-${schedule.id}`,
    path,
    renotify: true,
    onOpen: () => navigate(path),
  });
}

/**
 * The alert of a private thread that went on by itself and now waits for its
 * reader. The server sends `agent.waiting` to their tabs only. It names no
 * task, question or project: a screen may be shared.
 */
async function alertAgentWaiting(thread: string, navigate: (to: string) => void): Promise<void> {
  if ((await pushDeliversHere()) || !(await getDesktopAlert("", undefined, { event: "agent_waiting" })).alert) return;
  if (document.visibilityState !== "hidden") return;
  const path = `${threadHref(thread)}?waiting=1`;
  await showTaskNotification({
    title: t("useTaskNotifications.agentWaiting.title"),
    body: t("useTaskNotifications.agentWaiting.body"),
    tag: `platform-agent_waiting-${thread}`,
    path,
    renotify: true,
    onOpen: () => navigate(path),
  });
}

/**
 * Native notifications for the moments a human is needed: a question of a
 * blocked agent, a settled turn in review, a failure, a bake-off that can be
 * compared, a scheduled Agent run that ended, and an Agent thread that waits
 * for its reader after it went on by itself. They only fire while the
 * tab is hidden, respect the server's [ui] notifications flag, its
 * desktop routing (projects, quiet hours) and the local opt-in toggle.
 *
 * A question alerts on the server's `task.question` cue, sent once per
 * question of a run, as herdr's popup is: the agent's next question right
 * after an answer alerts again, the same one seen again does not. Review and
 * failure follow the task's status, deduped per task for a short window
 * against rapid SSE chatter. Every frame is read from the event hub, as one
 * that React batches away would be a lost alert.
 * A browser with an active push device gets these by push instead.
 */
export function useTaskNotifications(
  events: ServerEventHub,
  navigate: (to: string) => void,
): void {
  const backendAllowsRef = useRef(true);
  const seenRef = useRef(new Map<string, number>());
  const enabled = useSyncExternalStore(
    subscribeNotifications,
    notificationsEnabled,
    notificationsEnabled,
  );
  const enabledRef = useRef(enabled);
  enabledRef.current = enabled;
  const navigateRef = useRef(navigate);
  navigateRef.current = navigate;

  useEffect(() => {
    let cancelled = false;
    getSettings()
      .then((settings) => {
        if (!cancelled) backendAllowsRef.current = settings.notifications !== false;
      })
      .catch(() => {
        // Older or unavailable servers are not a reason to break notifications.
        if (!cancelled) backendAllowsRef.current = true;
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    const onEvent = (event: ServerEvent) => {
      if (!enabledRef.current) return;
      if (!backendAllowsRef.current) return;
      if (!notificationsSupported()) return;
      if (notificationPermission() !== "granted") return;
      if (document.visibilityState !== "hidden") return;

      if (event.type === "agent_schedule.run") {
        if (!event.thread_id || !event.seq) return;
        void alertAgentSchedule(event.thread_id, event.seq, (to) => navigateRef.current(to)).catch(() => {
          // As below: a failed read is never a notification error.
        });
        return;
      }
      if (event.type === "agent.waiting") {
        if (!event.thread_id) return;
        void alertAgentWaiting(event.thread_id, (to) => navigateRef.current(to)).catch(() => {
          // As below: a failed read is never a notification error.
        });
        return;
      }
      const taskId = event.task_id;
      if (!taskId) return;
      if (event.type === "bake_off.ready") {
        if (!event.bake_off_id) return;
        void alertBakeOffReady(event.bake_off_id, taskId, (to) => navigateRef.current(to)).catch(() => {
          // As below: a failed read is never a notification error.
        });
        return;
      }
      const question = event.type === "task.question";
      if (!question && !["task.updated", "run.updated"].includes(event.type)) return;

      void Promise.all([getTask(taskId), pushDeliversHere()])
        .then(async ([task, pushed]) => {
          if (pushed || document.visibilityState !== "hidden") return;

          let kind: "needs_input" | "review" | "failed" | null = null;
          if (question) {
            // Answered meanwhile: nothing waits any more.
            if (task.status === "needs_input" || task.pending_sandbox_questions) kind = "needs_input";
          } else if (task.status === "review") {
            // A question about the code is nobody's to review.
            if (!task.question) kind = "review";
          }
          else if (task.status === "failed") kind = "failed";
          if (!kind) return;

          if (kind !== "needs_input") {
            const key = `${task.id}:${kind}`;
            const now = Date.now();
            const last = seenRef.current.get(key);
            if (last !== undefined && now - last < DEDUPE_WINDOW_MS) return;
            seenRef.current.set(key, now);
            for (const [entry, at] of seenRef.current) {
              if (now - at > DEDUPE_WINDOW_MS * 4) seenRef.current.delete(entry);
            }
          }
          // Asked only for an alert about to show, so quiet SSE chatter costs
          // no request. A silenced review or failure still counts as seen: it
          // would be silenced again a moment later.
          if (!(await desktopAllows(task, kind))) return;
          if (document.visibilityState !== "hidden") return;

          const { title, body } = taskAlert(task, kind);
          const path = `/tasks/${encodeURIComponent(task.id)}${kind === "needs_input" ? "#approval" : ""}`;
          void showTaskNotification({
            taskId: task.id,
            title,
            body,
            tag: `platform-${kind}-${task.id}`,
            path,
            urgent: kind !== "review",
            // The task's next question is news even while its last one is
            // still on screen.
            renotify: kind === "needs_input",
            onOpen: () => navigateRef.current(path),
          });
        })
        .catch(() => {
          // A refetch failure should never surface as a notification error.
        });
    };
    return events.subscribe(onEvent);
  }, [events]);
}
