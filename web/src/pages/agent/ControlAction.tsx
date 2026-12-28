import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction, AgentTaskRef } from "../../lib/api";
import { statusLabel } from "../../lib/format";
import type { ActionWords } from "./IssueChange";
import { Judgement } from "./Judgement";
import { TaskLink } from "./TaskLink";

/*
 * The cards and lines of an agent's brakes and watching: pause_project,
 * resume_project, stop_all_tasks and watch_task
 * (internal/orchestrator/thread_control_actions.go). AgentActions.tsx holds
 * what every action's card shares.
 */

const NAMES: readonly string[] = ["pause_project", "resume_project", "stop_all_tasks", "watch_task"];

export const isControlAction = (action: AgentAction) => NAMES.includes(action.name);

const text = (value: unknown) => (typeof value === "string" ? value : "");

/** What a stop-all did, as the server keeps it on the action. */
interface StopResult {
  stopped: string[];
  failed?: { task_id: string; error: string }[];
  queued: number;
}

const resultOf = (action: AgentAction) => action.input.result as StopResult | undefined;

/** The words of an action on a project's brakes or on watching; undefined for any other. */
export function controlActionWords(action: AgentAction): ActionWords | undefined {
  const { name, title, input } = action;
  switch (name) {
    case "pause_project":
      return {
        ask: t("agentAction.pause.ask"),
        accept: t("agentAction.pause.accept"),
        running: t("agentAction.pause.running", { title }),
        failed: t("agentAction.pause.failed", { title }),
        rejected: t("agentAction.pause.rejected", { title }),
      };
    case "resume_project":
      return {
        ask: t("agentAction.resume.ask"),
        accept: t("agentAction.resume.accept"),
        running: t("agentAction.resume.running", { title }),
        failed: t("agentAction.resume.failed", { title }),
        rejected: t("agentAction.resume.rejected", { title }),
      };
    case "stop_all_tasks":
      return {
        ask: t("agentAction.stopAll.ask"),
        accept: t("agentAction.stopAll.accept"),
        running: t("agentAction.stopAll.running", { title }),
        failed: t("agentAction.stopAll.failed", { title }),
        rejected: t("agentAction.stopAll.rejected", { title }),
      };
    case "watch_task": {
      const watch = input.watch === true ? "watch" : "unwatch";
      return {
        ask: t("agentAction.watch.ask", { watch }),
        accept: t("agentAction.watch.accept", { watch }),
        running: t("agentAction.watch.running", { watch, title }),
        failed: t("agentAction.watch.failed", { watch, title }),
        rejected: t("agentAction.watch.rejected", { watch, title }),
      };
    }
  }
  return undefined;
}

function Tasks({ action, tasks, notes }: { action: AgentAction; tasks: readonly AgentTaskRef[]; notes?: Map<string, string> }): ReactNode {
  return (
    <ul className="agent-change__subs">
      {tasks.map((task) => (
        <li key={task.id}>
          <TaskLink action={action} task={task}>
            <span className="lamp" data-status={task.status} data-lit="true" aria-hidden="true" />
            <span className="agent-filed__name">{task.title}</span>
            <span className="agent-filed__state">{statusLabel(task.status)}</span>
          </TaskLink>
          {notes?.get(task.id) ? <p className="agent-action__error">{notes.get(task.id)}</p> : null}
        </li>
      ))}
    </ul>
  );
}

/** Everything the action asks for: accepting covers exactly this. */
export function AskedControl({ action }: { action: AgentAction }): ReactNode {
  const { name, input } = action;
  const tasks = action.tasks ?? [];
  const reason = text(input.reason);
  return (
    <div className="agent-file__shared-body">
      {name === "watch_task" ? <Tasks action={action} tasks={tasks} /> : null}
      {name === "stop_all_tasks" ? (
        <>
          <p className="agent-file__hint">{t("agentAction.stopAll.stops", { count: tasks.length })}</p>
          {tasks.length ? <Tasks action={action} tasks={tasks} /> : null}
          {action.queued ? <p className="agent-file__hint">{t("agentAction.stopAll.queued", { count: action.queued })}</p> : null}
        </>
      ) : null}
      {reason ? <Judgement input={input} /> : null}
      {name === "pause_project" ? <p className="agent-file__hint">{t("agentAction.pause.means")}</p> : null}
      {name === "resume_project" ? <p className="agent-file__hint">{t("agentAction.resume.means")}</p> : null}
      {name === "stop_all_tasks" ? <p className="agent-file__hint">{t("agentAction.stopAll.means")}</p> : null}
    </div>
  );
}

/** A finished action: one line, and for a stop-all what stopped. */
export function MadeControl({ action, project }: { action: AgentAction; project: string }): ReactNode {
  const { name, input, title } = action;
  const tasks = action.tasks ?? [];
  const result = resultOf(action);
  const notStopped = new Map((result?.failed ?? []).map((failure) => [failure.task_id, failure.error]));
  const line = (icon: "pause" | "queue" | "terminal", words: string) => (
    <p className="agent-filed__item">
      <Icon name={icon} size={12} />
      <span className="agent-action__line">{words}</span>
    </p>
  );
  if (name === "watch_task") {
    return (
      <>
        {line("terminal", t("agentAction.watch.done", { watch: input.watch === true ? "watch" : "unwatch", title }))}
        {tasks.length ? <Tasks action={action} tasks={tasks} /> : null}
      </>
    );
  }
  if (name !== "stop_all_tasks") {
    return line("pause", t(name === "pause_project" ? "agentAction.pause.done" : "agentAction.resume.done", { project }));
  }
  const stopped = tasks.filter((task) => !notStopped.has(task.id));
  return (
    <>
      {line("pause", t("agentAction.stopAll.done", { project, count: result?.stopped.length ?? 0 }))}
      {stopped.length ? <Tasks action={action} tasks={stopped} /> : null}
      {notStopped.size ? (
        <>
          <p className="agent-action__error" role="alert">{t("agentAction.stopAll.notStopped", { count: notStopped.size })}</p>
          <Tasks action={action} tasks={tasks.filter((task) => notStopped.has(task.id))} notes={notStopped} />
        </>
      ) : null}
    </>
  );
}
