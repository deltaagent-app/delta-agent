import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { bakeOffHref } from "../../lib/bakeOffs";
import { statusLabel } from "../../lib/format";
import { useProject } from "../../lib/project";
import { Link } from "../../lib/router";
import type { ActionWords } from "./IssueChange";
import { TaskLink } from "./TaskLink";

/*
 * Bake-offs an agent wants to create, and the result it recommends to keep
 * (internal/orchestrator/thread_bake_off_actions.go). input.runs and
 * input.shown are the server's: accepting starts exactly those tasks, or keeps
 * a contender only while all of them are still as shown.
 */

interface Runs {
  agent_kind: string;
  agent_effort?: string;
  subscription?: string;
  model_name?: string;
}

interface Contender {
  task_id: string;
  name: string;
  status?: string;
  changed_files: number;
  additions: number;
  deletions: number;
}

const text = (value: unknown) => (typeof value === "string" ? value : "");
const runsOf = ({ input }: AgentAction) => (input.runs as Runs[] | undefined) ?? [];
const shownOf = ({ input }: AgentAction) => (input.shown as Contender[] | undefined) ?? [];
const choiceOf = ({ input }: AgentAction) => (input.close === true ? "close" : input.merge === true ? "merge" : "keep");

export const isBakeOffAction = ({ name }: AgentAction) => name === "create_bake_off" || name === "keep_bake_off";

/** Its texts belong to a project that the reader cannot open now. */
export const bakeOffActionHidden = (action: AgentAction) => isBakeOffAction(action) && !action.project?.name && !action.title;

/** What to call an action on a bake-off; undefined for another kind. */
export function bakeOffActionWords(action: AgentAction): ActionWords | undefined {
  if (!isBakeOffAction(action)) return undefined;
  const { title } = action;
  if (action.name === "create_bake_off") {
    return {
      ask: t("agentAction.createBakeOff.ask"),
      accept: t("agentAction.createBakeOff.accept", { count: runsOf(action).length }),
      running: t("agentAction.createBakeOff.running", { title }),
      failed: t("agentAction.createBakeOff.failed", { title }),
      rejected: t("agentAction.createBakeOff.rejected", { title }),
    };
  }
  const choice = choiceOf(action);
  return {
    ask: t("agentAction.keepBakeOff.ask", { choice }),
    accept: t("agentAction.keepBakeOff.accept", { choice }),
    running: t("agentAction.keepBakeOff.running", { title }),
    failed: t("agentAction.keepBakeOff.failed", { title }),
    rejected: t("agentAction.keepBakeOff.rejected", { title }),
  };
}

function Comparison({ action }: { action: AgentAction }): ReactNode {
  const { select, activeProjects } = useProject();
  const id = text(action.input.bake_off_id);
  const project = action.project?.id ?? "";
  if (!id || !activeProjects.some((candidate) => candidate.id === project)) return null;
  return (
    <p className="agent-action__facts">
      <Link to={bakeOffHref(id)} onClick={() => select(project)}>{t("agentAction.bakeOff.compare")}</Link>
    </p>
  );
}

function CreateBody({ action }: { action: AgentAction }): ReactNode {
  const runs = runsOf(action);
  const issue = text(action.input.issue);
  return (
    <>
      <p className="agent-file__shared-title">{action.title}</p>
      <p className="agent-change__subs-title">{t("agentAction.createBakeOff.starts", { count: runs.length })}</p>
      <ol className="agent-change__subs">
        {runs.map((run, index) => (
          <li key={index}>
            {[run.model_name || run.agent_kind, run.agent_effort].filter(Boolean).join(" · ")}
            <p className="agent-action__facts">
              <span>{t("agentAction.createBakeOff.on", { subscription: run.subscription || run.agent_kind })}</span>
            </p>
          </li>
        ))}
      </ol>
      {issue ? <p className="agent-action__facts"><span>{t("agentAction.createBakeOff.issue", { issue })}</span></p> : null}
      <details className="agent-change__more">
        <summary>{t("agentAction.createBakeOff.brief")}</summary>
        <p className="agent-action__description">{text(action.input.brief)}</p>
      </details>
    </>
  );
}

function KeepBody({ action }: { action: AgentAction }): ReactNode {
  const kept = text(action.input.task_id);
  const tasks = action.tasks ?? [];
  return (
    <>
      <p className="agent-file__shared-title">{action.title}</p>
      <ul className="agent-change__subs">
        {shownOf(action).map((contender) => {
          const task = tasks.find(({ id }) => id === contender.task_id);
          const line = (
            <>
              <span className="lamp" data-status={contender.status ?? "stopped"} aria-hidden="true" />
              <span className="agent-filed__name">{contender.name}</span>
              <span className="agent-filed__state">{contender.status ? statusLabel(contender.status) : t("agentAction.keepBakeOff.deleted")}</span>
            </>
          );
          return (
            <li key={contender.task_id}>
              {task ? <TaskLink action={action} task={task}>{line}</TaskLink> : <span className="agent-filed__link">{line}</span>}
              <p className="agent-action__facts">
                <span>{t("agentAction.keepBakeOff.changes", { files: contender.changed_files, additions: contender.additions, deletions: contender.deletions })}</span>
                {contender.task_id === kept ? <strong>{t("agentAction.keepBakeOff.recommended")}</strong> : null}
              </p>
            </li>
          );
        })}
      </ul>
      <p className="agent-file__shared-text">{text(action.input.reason)}</p>
      <Comparison action={action} />
    </>
  );
}

/** Everything the action asks for: accepting covers exactly this. */
export function AskedBakeOff({ action }: { action: AgentAction }): ReactNode {
  const create = action.name === "create_bake_off";
  return (
    <div className="agent-file__shared-body">
      {create ? <CreateBody action={action} /> : <KeepBody action={action} />}
      <p className="agent-file__hint">
        {create ? t("agentAction.createBakeOff.means") : t("agentAction.keepBakeOff.means", { choice: choiceOf(action) })}
      </p>
    </div>
  );
}

/** A bake-off that was started or decided, as one line that opens. */
export function MadeBakeOff({ action, project }: { action: AgentAction; project: string }): ReactNode {
  const create = action.name === "create_bake_off";
  const { title } = action;
  const name = shownOf(action).find(({ task_id }) => task_id === action.input.task_id)?.name ?? "";
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="checklist" size={12} />
        <span className="agent-action__line">
          {create
            ? t("agentAction.createBakeOff.done", { count: runsOf(action).length, title, project })
            : t("agentAction.keepBakeOff.done", { choice: choiceOf(action), name, title, project })}
        </span>
      </p>
      {create ? <Comparison action={action} /> : null}
      <details className="agent-change__more agent-change__done">
        <summary>{t("agentAction.showChange")}</summary>
        <div className="agent-file__shared-body">{create ? <CreateBody action={action} /> : <KeepBody action={action} />}</div>
      </details>
    </>
  );
}
