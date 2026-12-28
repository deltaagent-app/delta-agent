import { createContext, useContext, useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";
import { ClockText } from "../../components/Ago";
import { agentModelSummary } from "../../components/AgentModelFields";
import { AgentFinishNote } from "../../components/AgentFinishNote";
import { CheckLamp, checkStatusLabel } from "../../components/ChecksPanel";
import { CodeQuestionMark, codeQuestionNotes } from "../../components/CodeQuestion";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { Markdown } from "../../components/Markdown";
import { RubricReview } from "../../components/RubricReview";
import { MoreMenu, type MenuAction } from "../../components/SaveAsMenu";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { ApiError, errorMessage, getLastReply, getTask, getTaskDiff, updateIssue, type AgentAction, type AgentTaskRef, type IssueRef, type Task } from "../../lib/api";
import { agentLabel, elapsedForTask, queueHoldDetail, statusLabel } from "../../lib/format";
import { changesCard, changeStats, taskCardId } from "../../lib/taskCards";
import { issueToClose, taskMerge, type DoneStep } from "../../lib/taskDone";
import type { MergeCheck } from "../../lib/taskRequest";
import { canOperate, ProjectViewerProvider, useViewer } from "../../lib/viewer";
import { actionCopy } from "../taskDetail/actions";
import { taskActionHandlers } from "../taskDetail/handlers";
import { useTaskBranch } from "../taskDetail/hooks";
import { askBeforeDone, MarkDoneDialogs } from "../taskDetail/MarkDone";
import { useWorktreeConfirm, WorktreeConfirmDialog } from "../taskDetail/WorktreeConfirmDialog";
import { ReopenTask } from "./ReopenTask";
import { TaskLink } from "./TaskLink";
import { pushMore, RequestButton, TaskRequest, useAfterMerge, useTaskRequest } from "./TaskRequest";

/*
 * A task that the thread's agent started, live in the chat: what it does, its
 * result, and what the person decides about it. What it asks is answered above
 * the message box (WaitingRequests.tsx), where a long thread cannot hide it,
 * or beside the chat, where every task of the thread is (TaskBar.tsx).
 *
 * Everything here is the person's own doing in Work, with their own role in
 * the task's project: the same endpoints, dialogs and rules as the task's
 * page (pages/taskDetail/). The card adds none. An agent has a tool for four
 * things of it: answering an ordinary question (thread_answer_action.go),
 * marking it done, on a card or where the person allows it
 * (thread_close_action.go), pushing its branch in the same way
 * (thread_push_action.go), and, on Autopilot, finishing its own task
 * (thread_finish_action.go).
 */

interface TaskCards {
  /** Which action carries each task's card (lib/taskCards.ts). */
  cards: Record<string, string>;
  /** How often to look while the event stream is down; 0 while it is up. */
  pollMs: number;
  /** Goes to what the task asks, above the message box; false when nothing waits there. */
  showRequest: (task: string) => boolean;
  /** What the agent made of each task whose request was merged (lib/taskRequest.ts). */
  checks: Record<string, MergeCheck>;
  /** The agent goes on by nothing now: a limit, a pause or an archived thread holds it. */
  held: boolean;
  /** Goes to a turn of the thread, by the seq of its opener. */
  showTurn: (seq: number) => void;
}

const TaskCardsContext = createContext<TaskCards>({
  cards: {}, pollMs: 0, showRequest: () => false, checks: {}, held: false, showTurn: () => {},
});
export const TaskCardsProvider = TaskCardsContext.Provider;
export const useTaskCards = (): TaskCards => useContext(TaskCardsContext);

/** Whether this action carries the live card of its task. */
export function useCarriesCard(action: AgentAction): boolean {
  const { cards } = useTaskCards();
  const task = action.tasks?.[0];
  return Boolean(task && cards[task.id] === action.id);
}

/** In place of a task out of the person's reach: nothing about it. */
export function HiddenTask(): ReactNode {
  return (
    <p className="agent-filed__item">
      <span className="lamp" data-status="stopped" aria-hidden="true" />
      <span className="agent-action__line">{t("agentTask.hidden")}</span>
    </p>
  );
}

/** Words for the task's agent: what to change, or how to go on. */
export function MessageForm({ label, hint, send, onSend, onCancel, autoFocus = false }: {
  label: string;
  hint: string;
  send: string;
  onSend: (text: string) => Promise<boolean>;
  onCancel?: () => void;
  autoFocus?: boolean;
}): ReactNode {
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const submit = async () => {
    if (busy || !text.trim()) return;
    setBusy(true);
    // The words stay when it was refused; the toast says why.
    if (!(await onSend(text.trim()))) setBusy(false);
  };
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.nativeEvent.isComposing) return;
    if (event.key === "Enter" && (event.ctrlKey || event.metaKey)) {
      event.preventDefault();
      void submit();
    } else if (event.key === "Escape" && onCancel && !busy) {
      event.preventDefault();
      event.stopPropagation();
      onCancel();
    }
  };
  return (
    <form
      className="agent-task__form"
      onKeyDown={onKeyDown}
      onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}
    >
      <TextArea label={label} description={hint} value={text} onChange={setText} rows={3} isDisabled={busy} hasAutoFocus={autoFocus} />
      <div className="agent-file__buttons">
        <Button type="submit" label={busy ? t("common.sending") : send} size="sm" variant="primary" isDisabled={busy || !text.trim()} />
        {onCancel ? <Button label={t("common.cancel")} size="sm" variant="ghost" isDisabled={busy} onClick={onCancel} /> : null}
      </div>
    </form>
  );
}

/** What the task's agent said last. It wrote this itself, so the card says so. */
export function LastReply({ task, working = false }: {
  task: Task;
  /** It is still at work: this is where it is, not what it did. */
  working?: boolean;
}): ReactNode {
  const labelId = useId();
  const { data, error } = useApi((signal) => getLastReply(task.id, signal), [task.id, task.updated_at, working ? task.stats?.messages : 0]);
  if (error && !data) return <p className="agent-task__note"><ErrorText error={error} /></p>;
  const reply = data?.messages.at(-1)?.content;
  if (!data || !reply) return data && !working ? <p className="agent-task__note">{t("agentTask.reply.none")}</p> : null;
  return (
    <div className="agent-task__reply">
      <p className="agent-task__label" id={labelId}>
        {working
          ? t("agentTask.reply.working", { agent: agentLabel(task.agent_kind) })
          : task.question
          ? t("agentTask.answer.title", { agent: agentLabel(task.agent_kind) })
          : t("agentTask.reply.title", { agent: agentLabel(task.agent_kind) })}
      </p>
      <div className="agent-task__words" role="region" aria-labelledby={labelId} tabIndex={0}>
        <Markdown content={reply} />
      </div>
    </div>
  );
}

/** What the task changed and how the project's checks went, as Delta Agent saw it. */
function Outcome({ task }: { task: Task }): ReactNode {
  // A task without a folder of its own to compare has no numbers to show.
  const { data: stats } = useApi(
    (signal) => getTaskDiff(task.id, signal).then(changeStats, () => null),
    [task.id, task.updated_at],
  );
  const checks = task.checks ?? [];
  if (!stats && !checks.length) return null;
  return (
    <ul className="agent-task__facts" aria-label={t("agentTask.outcome")}>
      {stats ? (
        <li>
          <Icon name="file" size={12} />
          {stats.files
            ? t("agentTask.changed", { count: stats.files, additions: stats.additions, deletions: stats.deletions })
            : t("agentTask.changedNone")}
        </li>
      ) : null}
      {checks.map((run) => (
        <li key={run.id}>
          <CheckLamp status={run.status} />
          {t("agentTask.check", { name: run.name, result: checkStatusLabel(run) })}
        </li>
      ))}
    </ul>
  );
}

/** Its request, and what the person can do about the task as it is now. */
function TaskControls({ task, setTask, refresh, answered }: TaskBodyProps): ReactNode {
  const operates = canOperate(useViewer().role);
  const { showRequest } = useTaskCards();
  const [busy, setBusy] = useState<string | null>(null);
  const [step, setStep] = useState<DoneStep | null>(null);
  const [asking, setAsking] = useState(false);
  const askRef = useRef<HTMLButtonElement>(null);
  const confirm = useWorktreeConfirm();
  // A merge or a push from the other place that shows this task, or from Work,
  // leaves the task itself as it was, and only says that something changed.
  const changed = useEventRefresh((event) => event.type === "task.updated" && event.task_id === task.id);
  const { taskBranch, settled: branchKnown, refetch } = useTaskBranch(
    task.id,
    // A question leaves nothing to merge.
    !task.question && (task.status === "review" || task.status === "done") ? task.run?.branch || task.run?.checkout_branch : undefined,
    `${task.updated_at}|${task.run?.id}|${task.run?.status}|${changed}`,
  );
  const merge = taskMerge(task, taskBranch);
  const openIssue = issueToClose(task);
  const request = useTaskRequest({
    task, merge, taskBranch, branchKnown, operates,
    onOpened: () => {
      refresh();
      refetch();
    },
  });
  const { step: next } = request;
  const after = useAfterMerge(task, request);
  const handlers = taskActionHandlers({
    id: task.id,
    task,
    busyAction: busy,
    setBusyAction: setBusy,
    setTask,
    refresh,
    refreshConversation: () => {},
    setDiffNonce: () => {},
    onOpenCriteria: () => setStep("rubric"),
    onForcedDone: () => setStep(null),
    // Only for a start, which a card does not offer.
    setStartAnyway: () => {},
  });

  const approve = () => {
    const first = askBeforeDone(task);
    setStep(first);
    if (!first) void handlers.runTaskAction("done");
  };
  const closeForm = () => {
    setAsking(false);
    window.requestAnimationFrame(() => askRef.current?.focus());
  };
  const send = async (text: string) => {
    const sent = await handlers.handleSend(text, [], []);
    if (sent) setAsking(false);
    return sent;
  };
  // As on the issue's own page.
  const closeIssue = async (issue: IssueRef) => {
    if (busy) return;
    setBusy("issue");
    try {
      await updateIssue(issue.id, { status: "done" });
      toast.success(t("issueDetail.toast.closed", { identifier: issue.identifier }));
    } catch (failure) {
      toast.error(errorMessage(failure));
    }
    refresh();
    setBusy(null);
  };
  // A branch whose work the base already has needs no merge.
  const canMergeHere = operates && merge.canMerge && Boolean(taskBranch) && !taskBranch?.branch.merged;
  const mergeHere = () => confirm.ask({ kind: "merge" });
  // Without a request to go by, merging here is the way: then it has a button.
  const mergeButton = canMergeHere && next.kind === "plain" ? (
    <Button
      label={t("agentTask.merge")}
      size="sm"
      variant="secondary"
      icon={<Icon name="merge" size={13} />}
      isDisabled={busy !== null}
      aria-haspopup="dialog"
      onClick={mergeHere}
    />
  ) : null;
  // The agent hears the person only while its session is open.
  const listens = Boolean(task.run) && task.run?.status !== "ended";

  const commit = listens ? () => void send(t("agentTask.commit.message")) : undefined;
  const lead = <RequestButton task={task} request={request} isDisabled={busy !== null} onCommit={commit} />;
  // The agent looks at a merged task by itself. Where it does not, or left the
  // task open, the person decides: then marking it done has a button.
  const decides = next.kind === "merged" && after !== "checking" && after !== "proposed";
  const done = actionCopy("done");
  const more: MenuAction[] = [];
  if (next.kind !== "plain" && next.kind !== "loading") {
    const push = pushMore(request);
    if (push) more.push({ ...push, disabled: busy !== null });
    if (task.status === "review" && !decides) {
      more.push({ key: "done", label: done.label, hint: done.hint, icon: "check", onSelect: approve, disabled: busy !== null });
    }
    // Merged on the host already: a merge here would only make the two differ.
    if (canMergeHere && next.kind !== "merged") {
      more.push({
        key: "merge",
        label: t("agentTask.mergeHere"),
        hint: next.kind === "review"
          ? t("agentTask.mergeHere.open", { provider: request.provider ?? "", base: merge.mergeBase ?? "" })
          : t("agentTask.mergeHere.hint", { base: merge.mergeBase ?? "" }),
        icon: "merge",
        onSelect: mergeHere,
        disabled: busy !== null,
      });
    }
  }
  // A done task still has work to bring to the base branch.
  const requested = next.kind === "open" || next.kind === "review";
  const menu = more.length ? <MoreMenu actions={more} label={t("agentTask.more")} alignment="start" /> : null;
  const pushNow = next.kind === "review" && next.update === "now" && request.canPush ? (
    <Button
      label={t("taskDetail.request.update", { provider: request.provider ?? "" })}
      tooltip={t("agentTask.request.update.hint")}
      size="sm"
      variant="secondary"
      icon={<Icon name="branch" size={13} />}
      isDisabled={busy !== null}
      aria-haspopup="dialog"
      onClick={request.show}
    />
  ) : null;

  const limit = operates && task.limit_stop ? (
    <div className="agent-task__line">
      <p className="agent-task__note">{t("agentTask.limit")}</p>
      <Button label={t("agentTask.limit.show")} size="sm" variant="secondary" onClick={() => showRequest(task.id)} />
    </div>
  ) : null;
  let body: ReactNode = null;
  if (!operates) {
    body = ["needs_input", "review", "failed", "stopped"].includes(task.status)
      ? <p className="agent-task__note">{t("taskDetail.readOnly.note")}</p> : null;
  } else if (task.status === "needs_input") {
    body = limit || answered ? null : (
      <div className="agent-task__line">
        <p className="agent-task__note">{t("agentTask.waits")}</p>
        <Button label={t("agentTask.waits.show")} size="sm" variant="secondary" onClick={() => showRequest(task.id)} />
      </div>
    );
  } else if (task.status === "review") {
    body = asking && listens ? (
      <MessageForm
        label={task.question ? t("agentTask.goOn.label") : t("agentTask.changes.label")}
        hint={task.question ? t("agentTask.message.hint") : t("agentTask.changes.hint")}
        send={t("agentTask.send")}
        onSend={send}
        onCancel={closeForm}
        autoFocus
      />
    ) : (
      <>
        <div className="agent-file__buttons">
          {next.kind === "plain" || decides ? (
            <Button
              label={busy === "done" ? done.busy : task.question || decides ? done.label : t("agentTask.approve")}
              tooltip={done.hint}
              size="sm"
              variant={decides ? "secondary" : "primary"}
              icon={<Icon name="check" size={13} />}
              isDisabled={busy !== null}
              onClick={approve}
            />
          ) : lead}
          {pushNow}
          {listens ? (
            <Button
              ref={askRef}
              label={task.question ? t("agentTask.message") : t("agentTask.changes")}
              size="sm"
              variant="secondary"
              icon={<Icon name="comment" size={13} />}
              isDisabled={busy !== null}
              onClick={() => setAsking(true)}
            />
          ) : null}
          {mergeButton}
          {menu}
        </div>
        {merge.uncommitted ? (
          <div className="agent-task__line">
            <p className="agent-task__note">{next.kind === "plain" ? t("agentTask.uncommitted") : t("agentTask.uncommitted.request")}</p>
            {commit && next.kind !== "commit" ? (
              <Button
                label={t("agentTask.commit")}
                size="sm"
                variant="ghost"
                isDisabled={busy !== null}
                onClick={commit}
              />
            ) : null}
          </div>
        ) : null}
        {listens ? null : <p className="agent-task__note">{t("agentTask.ended")}</p>}
      </>
    );
  } else if (task.status === "failed" || task.status === "stopped") {
    const copy = actionCopy("retry");
    body = (
      <div className="agent-file__buttons">
        <Button
          label={busy === "retry" ? copy.busy : copy.label}
          tooltip={copy.hint}
          size="sm"
          variant="secondary"
          icon={<Icon name={copy.icon} size={13} />}
          isDisabled={busy !== null}
          onClick={() => void handlers.runTaskAction("retry")}
        />
      </div>
    );
  } else if (task.status === "done" && (mergeButton || requested || menu || openIssue || merge.uncommitted || task.agent_finish?.state === "closed")) {
    body = (
      <>
        {mergeButton || requested || menu || openIssue || task.agent_finish?.state === "closed" ? (
          <div className="agent-file__buttons">
            {task.agent_finish?.state === "closed" ? <ReopenTask id={task.id} isDisabled={busy !== null} onReopened={refresh} /> : null}
            {requested ? <>{lead}{pushNow}</> : mergeButton}
            {openIssue ? (
              <Button
                label={t("agentTask.closeIssue", { identifier: openIssue.identifier })}
                size="sm"
                variant="secondary"
                icon={<Icon name="check" size={13} />}
                isDisabled={busy !== null}
                isLoading={busy === "issue"}
                onClick={() => void closeIssue(openIssue)}
              />
            ) : null}
            {menu}
          </div>
        ) : null}
        {merge.uncommitted ? <p className="agent-task__note">{t("agentTask.uncommitted.done")}</p> : null}
      </>
    );
  }

  return (
    <>
      <TaskRequest task={task} request={request} after={after} />
      {limit}
      {request.signInProblem ? (
        <p className="agent-task__note agent-task__note--failed" role="status">{request.signInProblem}</p>
      ) : null}
      {body}
      {request.dialog}
      <MarkDoneDialogs
        task={task}
        step={step}
        onStep={setStep}
        busy={busy === "done"}
        onDone={() => void handlers.runTaskAction("done")}
        onForceDone={() => void handlers.confirmForceDone()}
      />
      {confirm.confirmState ? (
        <WorktreeConfirmDialog
          confirm={confirm}
          id={task.id}
          onDone={() => {
            refetch();
            refresh();
          }}
          task={task}
          taskBranch={taskBranch}
          runBranch={merge.runBranch}
          mergeBase={merge.mergeBase}
          commitsOnBase={merge.commitsOnBase}
          mergeCheckout={merge.mergeCheckout}
          runWorktree={merge.runWorktree}
        />
      ) : null}
    </>
  );
}

/** What there is to know of the task before the person decides. */
function TaskFacts({ task, setTask }: { task: Task; setTask: (task: Task) => void }): ReactNode {
  switch (task.status) {
    case "queued":
      return task.queue_hold ? <p className="agent-task__note">{queueHoldDetail(task.queue_hold)}</p> : null;
    case "review":
      return task.question ? <CodeAnswer task={task} /> : (
        <>
          <AgentFinishNote finish={task.agent_finish} />
          <LastReply task={task} />
          <Outcome task={task} />
          <RubricReview task={task} onUpdated={setTask} variant="bar" />
        </>
      );
    case "done":
      return task.question ? <CodeAnswer task={task} /> : <AgentFinishNote finish={task.agent_finish} />;
    case "failed":
      return <p className="agent-task__note agent-task__note--failed">{task.error || t("agentTask.failedNoReason")}</p>;
    default:
      return null;
  }
}

/** The answer to a question about the code, what it rests on and how it ended. */
function CodeAnswer({ task }: { task: Task }): ReactNode {
  return (
    <>
      <LastReply task={task} />
      <p className="agent-task__note">{codeQuestionNotes(task)}</p>
    </>
  );
}

interface TaskBodyProps {
  task: Task;
  setTask: (task: Task) => void;
  refresh: () => void;
  /** What it asks can be answered right here, so nothing points above the message box. */
  answered?: boolean;
}

/**
 * What the person sees of a task and can do about it, the same on its card and
 * beside the chat (TaskBar.tsx): a change to what a task offers is made here.
 */
export function TaskBody(props: TaskBodyProps): ReactNode {
  return (
    <>
      <TaskFacts task={props.task} setTask={props.setTask} />
      <TaskControls {...props} />
    </>
  );
}

/** How a task goes, on what and for how long; `status` is what is known of it before its own read is in. */
export function TaskMeta({ status, task, project }: { status: string; task: Task | null; project: string }): ReactNode {
  const model = task ? agentModelSummary(task.agent_model, task.agent_effort) : "";
  return (
    <p className="agent-task__meta">
      <span className="agent-task__status" aria-live="polite">{statusLabel(status)}</span>
      {task ? (
        <>
          <span>{agentLabel(task.agent_kind)}{model ? ` · ${model}` : ""}</span>
          {status === "queued" ? null : <span><ClockText text={(now) => elapsedForTask(task, now)} /></span>}
        </>
      ) : null}
      {task?.question ? <CodeQuestionMark chip={false} /> : null}
      <span className="agent-action__project"><Icon name="folder" size={12} /><span>{project}</span></span>
    </p>
  );
}

/** The live card of a task, on the action that started it. */
export function TaskCard({ action, task: named, project, onLost }: {
  action: AgentAction;
  /** The task as the thread names it: shown until its own read is in. */
  task: AgentTaskRef;
  project: string;
  /** It is out of the person's reach since the thread was read. */
  onLost: () => void;
}): ReactNode {
  const { pollMs } = useTaskCards();
  const titleId = useId();
  const card = useRef<HTMLElement>(null);
  const known = useRef(named.status);
  const issue = useRef<string | undefined>(undefined);
  const nonce = useEventRefresh((event) => changesCard(event, named.id, known.current === "queued", known.current === "done" ? issue.current : undefined));
  const { data: task, error, refresh, setData } = useApi((signal) => getTask(named.id, signal), [named.id, nonce], {
    pollMs: known.current === "done" ? 0 : pollMs,
  });
  const status = task?.status ?? named.status;
  known.current = status;
  issue.current = task?.issue?.id;

  const lost = error instanceof ApiError && (error.status === 403 || error.status === 404);
  const onLostRef = useRef(onLost);
  onLostRef.current = onLost;
  useEffect(() => {
    if (lost) onLostRef.current();
  }, [lost]);

  // A pressed button goes with the state it was for; focus stays on the card.
  const held = useRef(false);
  useEffect(() => {
    if (held.current && (!document.activeElement || document.activeElement === document.body)) card.current?.focus();
  }, [status, task?.issue?.status]);

  if (lost) return <HiddenTask />;
  return (
    <section
      ref={card}
      id={taskCardId(named.id)}
      className="agent-file agent-task"
      data-status={status}
      aria-labelledby={titleId}
      tabIndex={-1}
      onFocus={() => { held.current = true; }}
      onBlur={(event) => {
        // Focus that moved elsewhere is the person's; one that vanished with its button is not.
        if (event.relatedTarget && !card.current?.contains(event.relatedTarget)) held.current = false;
      }}
    >
      <div className="agent-action__head">
        <span className="lamp" data-status={status} data-lit={status === "done" || status === "stopped" ? undefined : "true"} aria-hidden="true" />
        <h3 className="agent-file__title agent-task__title" id={titleId}>
          <TaskLink action={action} task={named}>
            {task?.issue ? <span className="agent-filed__id">{task.issue.identifier}</span> : null}
            <span className="agent-filed__name">{task?.title ?? named.title}</span>
          </TaskLink>
        </h3>
      </div>
      <TaskMeta status={status} task={task} project={project} />
      {task ? (
        <ProjectViewerProvider projectId={task.project_id}>
          <TaskBody task={task} setTask={setData} refresh={refresh} />
        </ProjectViewerProvider>
      ) : error ? (
        <p className="agent-task__note" role="alert">
          <ErrorText error={error} /> <Button label={t("common.retry")} size="sm" variant="ghost" onClick={refresh} />
        </p>
      ) : null}
    </section>
  );
}
