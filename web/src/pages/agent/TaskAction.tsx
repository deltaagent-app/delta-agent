import type { ReactNode } from "react";
import { IssueLamp } from "../../components/IssueMarks";
import { Icon } from "../../components/Icon";
import { Markdown } from "../../components/Markdown";
import { t } from "../../i18n";
import type { AgentAction, AgentTaskRef } from "../../lib/api";
import { formatList, statusLabel } from "../../lib/format";
import type { ActionWords } from "./IssueChange";
import { ProjectViewerProvider } from "../../lib/viewer";
import { WorkIssueLink } from "./ProposalDrafts";
import { Judgement } from "./Judgement";
import { AskedPush, PushedRequest, pushWords } from "./PushAction";
import { ReopenTask } from "./ReopenTask";
import { StartOptionsOf, type ChosenOptions } from "./StartOptions";
import { HiddenTask, TaskCard, useCarriesCard } from "./TaskCard";
import { TaskLink } from "./TaskLink";

/*
 * What an agent does with tasks, in the words of the person who has to accept
 * it: start one for an issue or without one, ask something about the code,
 * reply to it, answer its question, start it again, stop it, run its checks,
 * and order the queue; edit a queued one, start it now, link it to an issue,
 * follow it up, hand its subtasks back; mark one done that it judges done;
 * push its branch (PushAction.tsx);
 * and that it finished one, which it never asks. The input is the server's
 * (internal/orchestrator/thread_task_actions.go, thread_code_question.go,
 * thread_answer_action.go, thread_check_actions.go, thread_close_action.go, thread_finish_action.go,
 * thread_task_manage.go).
 * A started task gets a live card (TaskCard.tsx).
 */

const text = (value: unknown) => (typeof value === "string" ? value : "");
const texts = (value: unknown) => (Array.isArray(value) ? value.map(text).filter(Boolean) : []);

/** What to call an action on tasks; null for another kind. */
export function taskActionWords(action: AgentAction): ActionWords | null {
  const { name, title } = action;
  switch (name) {
    case "push_task":
      return pushWords(action);
    case "start_issue":
    case "start_task":
      return {
        ask: name === "start_issue" ? t("agentAction.startIssue.ask") : t("agentAction.startTask.ask"),
        accept: t("agentAction.startTask.accept"),
        running: t("agentAction.startTask.running", { title }),
        failed: t("agentAction.startTask.failed", { title }),
        rejected: t("agentAction.startTask.rejected", { title }),
      };
    case "ask_code":
      return {
        ask: t("agentAction.askCode.ask"),
        accept: t("agentAction.askCode.accept"),
        running: t("agentAction.askCode.running", { title }),
        failed: t("agentAction.askCode.failed", { title }),
        rejected: t("agentAction.askCode.rejected", { title }),
      };
    case "reply_task":
      return {
        ask: t("agentAction.replyTask.ask"),
        accept: t("agentAction.replyTask.accept"),
        running: t("agentAction.replyTask.running", { title }),
        failed: t("agentAction.replyTask.failed", { title }),
        rejected: t("agentAction.replyTask.rejected", { title }),
      };
    case "answer_task":
      return {
        ask: t("agentAction.answerTask.ask"),
        accept: t("agentAction.answerTask.accept"),
        running: t("agentAction.answerTask.running", { title }),
        failed: t("agentAction.answerTask.failed", { title }),
        rejected: t("agentAction.answerTask.rejected", { title }),
      };
    case "retry_task":
      return {
        ask: t("agentAction.retryTask.ask"),
        accept: t("agentAction.retryTask.accept"),
        running: t("agentAction.retryTask.running", { title }),
        failed: t("agentAction.retryTask.failed", { title }),
        rejected: t("agentAction.retryTask.rejected", { title }),
      };
    case "stop_task":
      return {
        ask: t("agentAction.stopTask.ask"),
        accept: t("agentAction.stopTask.accept"),
        running: t("agentAction.stopTask.running", { title }),
        failed: t("agentAction.stopTask.failed", { title }),
        rejected: t("agentAction.stopTask.rejected", { title }),
      };
    case "run_checks":
      return {
        ask: t("agentAction.runChecks.ask"),
        accept: t("agentAction.runChecks.accept"),
        running: t("agentAction.runChecks.running", { title }),
        failed: t("agentAction.runChecks.failed", { title }),
        rejected: t("agentAction.runChecks.rejected", { title }),
      };
    case "edit_task":
      return {
        ask: t("agentAction.editTask.ask"),
        accept: t("agentAction.editTask.accept"),
        running: t("agentAction.editTask.running", { title }),
        failed: t("agentAction.editTask.failed", { title }),
        rejected: t("agentAction.editTask.rejected", { title }),
      };
    case "start_queued_task":
      return {
        ask: t("agentAction.startQueued.ask"),
        accept: t("agentAction.startQueued.accept"),
        running: t("agentAction.startQueued.running", { title }),
        failed: t("agentAction.startQueued.failed", { title }),
        rejected: t("agentAction.startQueued.rejected", { title }),
      };
    case "link_task":
      return {
        ask: t("agentAction.linkTask.ask", { issue: text(action.input.issue) }),
        accept: t("agentAction.linkTask.accept"),
        running: t("agentAction.linkTask.running", { title }),
        failed: t("agentAction.linkTask.failed", { title }),
        rejected: t("agentAction.linkTask.rejected", { title }),
      };
    case "unlink_task":
      return {
        ask: t("agentAction.unlinkTask.ask", { issue: text(action.input.issue) }),
        accept: t("agentAction.unlinkTask.accept"),
        running: t("agentAction.unlinkTask.running", { title }),
        failed: t("agentAction.unlinkTask.failed", { title }),
        rejected: t("agentAction.unlinkTask.rejected", { title }),
      };
    case "follow_up_task":
      return {
        ask: t("agentAction.followUp.ask"),
        accept: t("agentAction.followUp.accept"),
        running: t("agentAction.followUp.running", { title }),
        failed: t("agentAction.followUp.failed", { title }),
        rejected: t("agentAction.followUp.rejected", { title }),
      };
    case "hand_back_subtasks":
      return {
        ask: t("agentAction.handBack.ask"),
        accept: t("agentAction.handBack.accept"),
        running: t("agentAction.handBack.running", { title }),
        failed: t("agentAction.handBack.failed", { title }),
        rejected: t("agentAction.handBack.rejected", { title }),
      };
    case "close_task":
      return {
        ask: t("agentAction.closeTask.ask"),
        accept: t("agentAction.closeTask.accept"),
        running: t("agentAction.closeTask.running", { title }),
        failed: t("agentAction.closeTask.failed", { title }),
        rejected: t("agentAction.closeTask.rejected", { title }),
      };
    case "finish_task": {
      // Done or refused, never a card that waits for an answer.
      const failed = t("agentAction.finishTask.failed", { title });
      return { ask: failed, accept: t("agentAction.other.accept"), running: t("agentAction.finishTask.running", { title }), failed, rejected: failed };
    }
    case "reorder_queue":
      return {
        ask: t("agentAction.reorderQueue.ask"),
        accept: t("agentAction.reorderQueue.accept"),
        running: t("agentAction.reorderQueue.running", { title }),
        failed: t("agentAction.reorderQueue.failed", { title }),
        rejected: t("agentAction.reorderQueue.rejected", { title }),
      };
  }
  return null;
}

/** What a finished action did to its task. */
function taskActionDone(name: string): string {
  switch (name) {
    case "ask_code":
      return t("agentAction.askCode.done");
    case "run_automation":
      return t("agentAction.automation.ran");
    case "reply_task":
      return t("agentAction.replyTask.done");
    case "answer_task":
      return t("agentAction.answerTask.done");
    case "retry_task":
      return t("agentAction.retryTask.done");
    case "stop_task":
      return t("agentAction.stopTask.done");
    case "run_checks":
      return t("agentAction.runChecks.done");
    case "close_task":
      return t("agentAction.closeTask.done");
    case "push_task":
      return t("agentAction.pushTask.done");
    case "finish_task":
      return t("agentAction.finishTask.done");
    case "edit_task":
      return t("agentAction.editTask.done");
    case "start_queued_task":
      return t("agentAction.startQueued.done");
    case "link_task":
      return t("agentAction.linkTask.done");
    case "unlink_task":
      return t("agentAction.unlinkTask.done");
    case "follow_up_task":
      return t("agentAction.followUp.done");
    case "hand_back_subtasks":
      return t("agentAction.handBack.done");
    default:
      return t("agentAction.startTask.done");
  }
}

/** The task a waiting card is about, with how it stands. */
function Target({ action, task }: { action: AgentAction; task: AgentTaskRef }): ReactNode {
  return (
    <TaskLink action={action} task={task}>
      <span className="lamp" data-status={task.status} data-lit="true" aria-hidden="true" />
      <span className="agent-filed__name">{task.title}</span>
      <span className="agent-filed__state">{statusLabel(task.status)}</span>
    </TaskLink>
  );
}

/** The queued tasks in the order the agent gave them. */
function QueueOrder({ action }: { action: AgentAction }): ReactNode {
  return (
    <ol className="agent-change__subs">
      {(action.tasks ?? []).map((task) => (
        <li key={task.id}>
          <TaskLink action={action} task={task}><span className="agent-filed__name">{task.title}</span></TaskLink>
        </li>
      ))}
    </ol>
  );
}

/** The subscription, model and effort that the person named. */
function namedIn(input: Record<string, unknown>): string[] {
  const named = (input.named ?? {}) as Record<string, unknown>;
  return [named.subscription, named.model, named.effort].map(text).filter(Boolean);
}

/** What the subscription, model and effort are chosen by. */
function Difficulty({ input }: { input: Record<string, unknown> }): ReactNode {
  const asked = namedIn(input);
  return (
    <dl className="agent-action__input agent-change__fields">
      <div>
        <dt>{t("agentAction.startTask.difficulty")}</dt>
        <dd>{t("agentAction.startTask.difficulty.value", { difficulty: text(input.difficulty), reason: text(input.reason) })}</dd>
      </div>
      {asked.length ? (
        <div>
          <dt>{t("agentAction.startTask.named")}</dt>
          <dd>{asked.join(" · ")}</dd>
        </div>
      ) : null}
    </dl>
  );
}

/** The question of the task's agent, and the answer the agent of the chat gives. */
function Answer({ input }: { input: Record<string, unknown> }): ReactNode {
  const picked = texts(input.picked);
  return (
    <dl className="agent-action__input agent-change__fields">
      <div>
        <dt>{t("agentAction.answerTask.question")}</dt>
        <dd>{text(input.asked)}</dd>
      </div>
      {picked.length ? (
        <div>
          <dt>{t("agentAction.answerTask.picked")}</dt>
          <dd>{formatList(picked)}</dd>
        </div>
      ) : null}
      {text(input.text) ? (
        <div>
          <dt>{t("agentAction.answerTask.ownWords")}</dt>
          <dd>{text(input.text)}</dd>
        </div>
      ) : null}
    </dl>
  );
}

/** What an edit of a queued task changes. */
function Edit({ input }: { input: Record<string, unknown> }): ReactNode {
  const fields: [string, ReactNode][] = [];
  const block = (value: unknown) => <Markdown content={text(value)} className="agent-file__shared-text" />;
  if (typeof input.title === "string") fields.push([t("agentAction.editTask.title"), input.title]);
  if (text(input.brief)) fields.push([t("agentAction.editTask.brief"), block(input.brief)]);
  if (text(input.add_to_brief)) fields.push([t("agentAction.editTask.add"), block(input.add_to_brief)]);
  if (typeof input.depends_on === "string") {
    fields.push([t("agentAction.editTask.dependsOn"), input.depends_on || t("agentAction.editTask.dependsOn.none")]);
  }
  if (typeof input.worktree === "boolean") {
    fields.push([t("agentAction.editTask.worktree"), input.worktree ? t("agentAction.editTask.worktree.on") : t("agentAction.editTask.worktree.off")]);
  }
  return (
    <dl className="agent-action__input agent-change__fields">
      {fields.map(([label, value]) => (
        <div key={label}>
          <dt>{label}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** Why the agent judges a task to be done. */
/** What a question about the code asks for beside its text. */
function AskedModel({ input }: { input: Record<string, unknown> }): ReactNode {
  const named = namedIn(input);
  if (!named.length && input.hard !== true) return null;
  return (
    <dl className="agent-action__input agent-change__fields">
      <div>
        <dt>{named.length ? t("agentAction.startTask.named") : t("agentAction.askCode.hard.label")}</dt>
        <dd>{named.length ? named.join(" · ") : t("agentAction.askCode.hard")}</dd>
      </div>
    </dl>
  );
}

/** Everything an action on tasks asks for: accepting covers exactly this. */
export function AskedTask({ action, chosen, onChoose }: {
  action: AgentAction;
  /** The person's own options of a start. */
  chosen?: ChosenOptions;
  onChoose?: (chosen: ChosenOptions | undefined) => void;
}): ReactNode {
  const { name, input, issue, tasks } = action;
  const task = tasks?.[0];
  const about = task
    ? <p className="agent-change__target"><Target action={action} task={task} /></p>
    : <p className="agent-file__shared-title">{action.title}</p>;
  switch (name) {
    case "start_issue":
      return (
        <div className="agent-file__shared-body">
          {issue ? (
            <p className="agent-change__target">
              <WorkIssueLink projectId={action.project?.id ?? ""} issue={issue} className="agent-filed__link">
                <IssueLamp status={issue.status} />
                <span className="agent-filed__id">{issue.identifier}</span>
                <span className="agent-filed__name">{issue.title}</span>
              </WorkIssueLink>
            </p>
          ) : about}
          {text(input.brief) ? <Markdown content={text(input.brief)} className="agent-file__shared-text" /> : null}
          <Difficulty input={input} />
          <StartOptionsOf action={action} chosen={chosen} onChoose={onChoose} />
          <p className="agent-file__hint">{t("agentAction.startIssue.means")}</p>
        </div>
      );
    case "start_task":
      return (
        <div className="agent-file__shared-body">
          <p className="agent-file__shared-title">{action.title}</p>
          <Markdown content={text(input.brief)} className="agent-file__shared-text" />
          <Difficulty input={input} />
          <StartOptionsOf action={action} chosen={chosen} onChoose={onChoose} />
          <p className="agent-file__hint">{t("agentAction.startTask.means")}</p>
        </div>
      );
    case "ask_code":
      return (
        <div className="agent-file__shared-body">
          {task ? about : null}
          <Markdown content={text(input.question)} className="agent-file__shared-text" />
          <AskedModel input={input} />
          <p className="agent-file__hint">{t("agentAction.askCode.means", { route: text(input.route) })}</p>
        </div>
      );
    case "reply_task":
      return (
        <div className="agent-file__shared-body">
          {about}
          <Markdown content={text(input.message)} className="agent-file__shared-text" />
        </div>
      );
    case "answer_task":
      return (
        <div className="agent-file__shared-body">
          {about}
          <Answer input={input} />
        </div>
      );
    case "close_task":
      return (
        <div className="agent-file__shared-body">
          {about}
          <Judgement input={input} />
          <p className="agent-file__hint">{t("agentAction.closeTask.means")}</p>
        </div>
      );
    case "run_checks":
      return (
        <div className="agent-file__shared-body">
          {about}
          <p className="agent-file__hint">{t("agentAction.runChecks.means", { checks: formatList(texts(input.checks)) })}</p>
        </div>
      );
    case "push_task":
      return (
        <div className="agent-file__shared-body">
          {about}
          <AskedPush action={action} />
        </div>
      );
    case "reorder_queue":
      return <div className="agent-file__shared-body"><QueueOrder action={action} /></div>;
    case "edit_task":
      return (
        <div className="agent-file__shared-body">
          {about}
          <Edit input={input} />
        </div>
      );
    case "start_queued_task":
      return (
        <div className="agent-file__shared-body">
          {about}
          <p className="agent-file__hint">{t("agentAction.startQueued.means")}</p>
        </div>
      );
    case "link_task":
    case "unlink_task":
      return (
        <div className="agent-file__shared-body">
          {about}
          <p className="agent-file__hint">
            {name === "link_task" ? t("agentAction.linkTask.means", { issue: text(input.issue) }) : t("agentAction.unlinkTask.means", { issue: text(input.issue) })}
          </p>
        </div>
      );
    case "follow_up_task":
      return (
        <div className="agent-file__shared-body">
          <p className="agent-file__shared-title">{action.title}</p>
          <Markdown content={text(input.brief)} className="agent-file__shared-text" />
          <p className="agent-file__hint">{t("agentAction.followUp.means", { parent: text(input.parent) })}</p>
        </div>
      );
    case "hand_back_subtasks":
      return (
        <div className="agent-file__shared-body">
          {about}
          <p className="agent-file__hint">{t("agentAction.handBack.means", { subtasks: formatList(texts(input.subtasks)) })}</p>
        </div>
      );
    default:
      return (
        <div className="agent-file__shared-body">
          {about}
          <p className="agent-file__hint">{name === "stop_task" ? t("agentAction.stopTask.means") : t("agentAction.retryTask.means")}</p>
        </div>
      );
  }
}

/**
 * A finished action on tasks, as one line with a link to the task. The newest
 * one that set a task to work carries its live card instead.
 */
export function MadeTask({ action, project, onChanged }: {
  action: AgentAction;
  project: string;
  /** Reads the thread again. */
  onChanged: () => void;
}): ReactNode {
  const { name, tasks, issue, input } = action;
  const task = tasks?.[0];
  const carriesCard = useCarriesCard(action);
  if (!action.project?.name) return <HiddenTask />;
  if (task && carriesCard) return <TaskCard key={task.id} action={action} task={task} project={project} onLost={onChanged} />;
  if (!task) {
    return (
      <p className="agent-filed__item">
        <span className="lamp" data-status="stopped" aria-hidden="true" />
        <span className="agent-action__line">{t("agentAction.gone", { title: action.title })}</span>
      </p>
    );
  }
  const where = (state: string) => <span className="agent-filed__state">{t("agentFile.filed.where", { state, project })}</span>;
  if (name === "reorder_queue") {
    return (
      <>
        <p className="agent-filed__item">
          <Icon name="queue" size={12} />
          <span className="agent-action__line">{t("agentAction.reorderQueue.done", { project })}</span>
        </p>
        <details className="agent-change__more agent-change__done">
          <summary>{t("agentAction.showChange")}</summary>
          <div className="agent-file__shared-body"><QueueOrder action={action} /></div>
        </details>
      </>
    );
  }
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="terminal" size={12} />
        <span className="agent-filed__main">
          <TaskLink action={action} task={task}>
            {name === "start_issue" && issue ? <span className="agent-filed__id">{issue.identifier}</span> : null}
            <span className="agent-filed__name">{task.title}</span>
          </TaskLink>
        </span>
        {where(taskActionDone(name))}
      </p>
      {name === "push_task" && action.request ? <PushedRequest action={action} request={action.request} /> : null}
      {name === "close_task" ? (
        <>
          <Judgement input={input} />
          {task.status === "done" ? (
            <ProjectViewerProvider projectId={action.project.id}>
              <div className="agent-file__buttons"><ReopenTask id={task.id} onReopened={onChanged} /></div>
            </ProjectViewerProvider>
          ) : null}
        </>
      ) : null}
      {name === "answer_task" ? (
        <details className="agent-change__more agent-change__done">
          <summary>{t("agentAction.answerTask.show")}</summary>
          <div className="agent-file__shared-body"><Answer input={input} /></div>
        </details>
      ) : null}
      {name === "edit_task" ? (
        <details className="agent-change__more agent-change__done">
          <summary>{t("agentAction.showChange")}</summary>
          <div className="agent-file__shared-body"><Edit input={input} /></div>
        </details>
      ) : null}
      {name === "ask_code" ? (
        <details className="agent-change__more agent-change__done">
          <summary>{t("agentAction.askCode.show")}</summary>
          <div className="agent-file__shared-body">
            <Markdown content={text(input.question)} className="agent-file__shared-text" />
          </div>
        </details>
      ) : null}
      {name === "reply_task" ? (
        <details className="agent-change__more agent-change__done">
          <summary>{t("agentAction.replyTask.show")}</summary>
          <div className="agent-file__shared-body">
            <Markdown content={text(input.message)} className="agent-file__shared-text" />
          </div>
        </details>
      ) : null}
    </>
  );
}
