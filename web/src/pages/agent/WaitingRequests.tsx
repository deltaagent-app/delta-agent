import { useEffect, useId, useImperativeHandle, useRef, useState, type ReactNode, type Ref } from "react";
import { ApprovalBar } from "../../components/ApprovalBar";
import { Icon } from "../../components/Icon";
import { SandboxAsk } from "../../components/SandboxQuestions";
import { SecretConsent } from "../../components/SecretRequests";
import { t } from "../../i18n";
import type { RequestAdvice, Task } from "../../lib/api";
import { PlainButton } from "../../lib/astryx";
import { agentLabel, formatList } from "../../lib/format";
import { pendingQuestions } from "../../lib/sandboxAsk";
import { dialogLine, heldBy, openRequest, type CardedTask } from "../../lib/taskCards";
import { canOperate, isAdmin, ProjectViewerProvider, useViewer } from "../../lib/viewer";
import { taskActionHandlers } from "../taskDetail/handlers";
import { SpendPausedNotice } from "../taskDetail/parts";
import { LimitSuggestion, limitTitle, waitInThread } from "./LimitStops";
import { RequestAdviceNote } from "./RequestAdvice";
import { LastReply, MessageForm } from "./TaskCard";
import { TaskLink } from "./TaskLink";
import { useThreadTasks, type ThreadTask } from "./ThreadTasks";
import { useSettled } from "./useSettled";

/*
 * What the tasks of a thread ask the person, above its message box: every
 * permission prompt and question of a task that the thread's agent started,
 * however far back its card is.
 *
 * The person decides here as they do on the task's page: the same endpoints,
 * role and dialogs, and the server refuses an answer to a dialog that is no
 * longer the one on screen. The thread's agent can recommend an answer
 * (RequestAdvice.tsx) and gives none.
 *
 * The bar beside the chat (TaskBar.tsx) shows the same request with the same
 * RequestBody. While it does, the request is one line here.
 *
 * Tasks that a usage limit stopped stand here too (LimitStops.tsx): they ask
 * nothing, and go on only when the person says how.
 */

export interface WaitingRequestsHandle {
  /** Opens what the task asks and moves focus there; false when it asks nothing. */
  show: (task: string) => boolean;
}

/** What one task asks, and what the person can do about it. */
export function RequestBody({ task, carded, advice, setTask, refresh }: {
  task: Task;
  carded: CardedTask;
  /** What the thread's agent recommends for this very request. */
  advice?: RequestAdvice;
  setTask: (task: Task) => void;
  refresh: () => void;
}): ReactNode {
  const { role } = useViewer();
  const admin = isAdmin(role);
  const [busy, setBusy] = useState<string | null>(null);
  const settled = useSettled(task.dialog?.id ?? "");
  const handlers = taskActionHandlers({
    id: task.id,
    task,
    busyAction: busy,
    setBusyAction: setBusy,
    setTask,
    refresh,
    refreshConversation: () => {},
    setDiffNonce: () => {},
    // Only for a start and Mark done, which are not here.
    onOpenCriteria: () => {},
    onForcedDone: () => {},
    setStartAnyway: () => {},
  });
  const held = heldBy(task);
  const agent = agentLabel(task.agent_kind);
  return (
    <>
      <SandboxAsk questions={pendingQuestions(task, canOperate(role))} onChanged={refresh} />
      {admin ? <SecretConsent requests={task.secret_requests} onChanged={refresh} /> : null}
      {held === "dialog" ? (
        <ApprovalBar
          dialog={task.dialog}
          fallbackText=""
          agentName={agent}
          busy={busy !== null || !settled}
          onAnswer={handlers.handleAnswer}
          // Several tasks can wait here, and the message box takes digits.
          shortcuts={false}
          ruleScope={admin && task.project_id ? {
            projectId: task.project_id,
            workdir: task.run?.worktree_path || task.repo_path,
            taskTitle: task.title,
            onSaved: refresh,
          } : undefined}
        />
      ) : null}
      {held === "dialog" && advice ? <RequestAdviceNote advice={advice} /> : null}
      {held === "spend" && task.spend ? (
        <>
          <SpendPausedNotice spend={task.spend} />
          <MessageForm
            label={t("agentTask.goOn.label")}
            hint={t("agentTask.goOn.hint")}
            send={t("agentTask.send")}
            onSend={(text) => handlers.handleSend(text, [], [])}
          />
        </>
      ) : null}
      {held === "unread" ? (
        <>
          <p className="agent-waiting__unread">
            {t("agentWaiting.unread", { agent })}{" "}
            <TaskLink {...carded} toRequest>{t("agentWaiting.unread.open")}</TaskLink>
          </p>
          <LastReply task={task} />
        </>
      ) : null}
    </>
  );
}

/** One line for a request, while it is closed. */
export function requestLine(task: Task): string {
  switch (heldBy(task)) {
    case "dialog":
      return task.dialog ? dialogLine(task.dialog) : "";
    case "spend":
      return t("taskDetail.spendPaused.title");
    case "unread":
      return t("agentWaiting.unread.line");
    default:
      return task.pending_sandbox_questions ? t("agentWaiting.sandbox.line") : t("agentWaiting.secret.line");
  }
}

/** A task that waits: which one it is, and what it asks once opened. */
function WaitingTask({ waiting: { id, title, project, carded, advice, setTask, refresh }, task, open, beside, onToggle }: {
  waiting: ThreadTask;
  task: Task;
  open: boolean;
  /** It is open in the bar beside the chat, so it is answered there. */
  beside: boolean;
  onToggle: () => void;
}): ReactNode {
  const bodyId = useId();
  return (
    <li className="agent-waiting__item" data-open={open || undefined}>
      <div className="agent-waiting__row">
        <PlainButton
          className="agent-waiting__toggle"
          data-request={id}
          aria-expanded={open}
          aria-controls={open ? bodyId : undefined}
          onClick={onToggle}
        >
          <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
          <span className="agent-waiting__about">
            <span className="agent-waiting__title">
              {task.issue ? <span className="agent-filed__id">{task.issue.identifier}</span> : null}
              <span>{title}</span>
            </span>
            <span className="agent-waiting__meta">
              {open ? `${agentLabel(task.agent_kind)} · ${project}` : beside ? t("agentWaiting.beside") : requestLine(task)}
            </span>
          </span>
          <Icon name={open ? "chevron-down" : "chevron-right"} size={14} />
        </PlainButton>
        <TaskLink {...carded} toRequest>{t("agentWaiting.open")}</TaskLink>
      </div>
      {open ? (
        <div className="agent-waiting__body" id={bodyId}>
          <RequestBody task={task} carded={carded} advice={advice} setTask={setTask} refresh={refresh} />
        </div>
      ) : null}
    </li>
  );
}

/** Every request of the thread's tasks that waits for the person, and every limit that stopped some, one of them open. */
export function WaitingRequests({ thread, pollMs, onEmptied, ref }: {
  thread: string;
  /** How often to look while the event stream is down; 0 while it is up. */
  pollMs: number;
  /** The last one was settled while focus was in it. */
  onEmptied: () => void;
  ref?: Ref<WaitingRequestsHandle>;
}): ReactNode {
  const titleId = useId();
  const root = useRef<HTMLElement>(null);
  const { tasks, limits: groups, isWaitedOut, setWaits, open: opened, setOpen, shown } = useThreadTasks();
  const asking = tasks.filter(({ asks }) => asks);
  const waiting = asking.map(({ id }) => id);
  // One that waits for its reset stays in view and asks nothing.
  const asks = groups.filter((group) => !isWaitedOut(group));
  const items = [...waiting, ...groups.map(({ key }) => key)];
  const due = [...waiting, ...asks.map(({ key }) => key)];
  const count = waiting.length + asks.reduce((sum, group) => sum + group.tasks.length, 0);
  const beside = shown && opened ? opened : undefined;
  // Undefined until the person opens or closes one themselves.
  const [picked, setPicked] = useState<string | null>();
  const open = picked && picked !== beside && items.includes(picked) ? picked : openRequest(due, picked, beside);
  // Opening one here takes it back from the bar.
  const pick = (item: string) => {
    if (item === beside) setOpen(null);
    setPicked(item);
  };
  const any = items.length > 0;
  useEffect(() => {
    if (!any) setPicked(undefined);
  }, [any]);

  const focus = (item: string) =>
    root.current?.querySelector<HTMLElement>(`[data-request="${CSS.escape(item)}"]`)?.focus();
  useImperativeHandle(ref, () => ({
    show(task) {
      const item = waiting.includes(task) ? task : groups.find((group) => group.tasks.some(({ id }) => id === task))?.key;
      if (!item) return false;
      pick(item);
      focus(item);
      return true;
    },
  }));

  // A pressed button goes with its request; focus stays here, or goes to the
  // message box when nothing waits any more.
  const held = useRef(false);
  useEffect(() => {
    if (!held.current || (document.activeElement && document.activeElement !== document.body)) return;
    if (open ?? items[0]) return focus(open ?? items[0]);
    held.current = false;
    onEmptied();
  });

  return (
    <>
      <p className="sr-only" role="status">
        {waiting.length ? t("agentWaiting.announce", { count: waiting.length, tasks: formatList(asking.map(({ title }) => title), { type: "conjunction" }) }) : ""}
      </p>
      <p className="sr-only" role="status">
        {asks.map(({ stop, tasks: stopped }) => t("agentLimit.announce", {
          count: stopped.length, title: limitTitle(stop), tasks: formatList(stopped.map(({ task }) => task.title), { type: "conjunction" }),
        })).join(" ")}
      </p>
      <section
        ref={root}
        className="agent-waiting"
        aria-labelledby={titleId}
        data-quiet={!count || undefined}
        hidden={!any}
        onFocus={() => { held.current = true; }}
        onBlur={(event) => {
          // Focus that moved elsewhere is the person's; one that vanished with its button is not.
          if (event.relatedTarget && !root.current?.contains(event.relatedTarget)) held.current = false;
        }}
      >
        <h2 className={count && items.length > 1 ? "agent-waiting__head" : "sr-only"} id={titleId}>
          {count ? t("agentWaiting.title", { count }) : t("agentLimit.head.waits")}
        </h2>
        <ul className="agent-waiting__list">
          {asking.map((one) => (one.task ? (
            <ProjectViewerProvider key={one.id} projectId={one.task.project_id}>
              <WaitingTask
                waiting={one}
                task={one.task}
                open={open === one.id}
                beside={beside === one.id}
                onToggle={() => (open === one.id ? setPicked(null) : pick(one.id))}
              />
            </ProjectViewerProvider>
          ) : null))}
          {groups.map((group) => (
            <LimitSuggestion
              key={group.key}
              group={group}
              waits={!asks.includes(group)}
              open={open === group.key}
              pollMs={pollMs}
              onToggle={(key) => setPicked(open === key ? null : key)}
              onWait={(stops, wait) => {
                setWaits(stops, wait);
                if (wait) void waitInThread(thread, group.tasks.map(({ id }) => id));
                setPicked(undefined);
              }}
            />
          ))}
        </ul>
      </section>
    </>
  );
}
