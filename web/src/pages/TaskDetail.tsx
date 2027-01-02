import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  errorMessage,
  providerOfRequestURL,
  HOST_SESSION,
  type RequestProvider,
} from "../lib/api";
import { usePhone } from "../hooks/usePhone";
import { useTask } from "../hooks/useTask";
import { toast } from "../hooks/useToasts";
import { copyText } from "../lib/clipboard";
import { useKeyboard } from "../lib/shortcuts";
import { loadRequestProvider } from "../lib/requestProvider";
import { useLocation, useNavigate } from "../lib/router";
import { useModules } from "../lib/modules";
import { useProject } from "../lib/project";
import { taskMerge, type DoneStep } from "../lib/taskDone";
import { agentLabel, queueHoldDetail, stripAnsi } from "../lib/format";
import { t } from "../i18n";
import { Icon } from "../components/Icon";
import { runnerLabel, useRunners } from "../components/RunnerField";
import { canOperate, isAdmin, useViewer } from "../lib/viewer";
import { useReportProblem } from "../lib/reportProblem";
import { ApprovalBar } from "../components/ApprovalBar";
import { BackgroundJobs } from "../components/BackgroundJobs";
import { Composer } from "../components/Composer";
import { OpenQuestions } from "../components/OpenQuestions";
import type { MenuAction } from "../components/SaveAsMenu";
import { Conversation } from "../components/Conversation";
import { MarkdownCodeTextContext } from "../components/Markdown";
import { statusText } from "../components/MessageBlock";
import { EditTaskDialog } from "../components/EditTaskDialog";
import { HandbackDialog, takeHandbackFollowup } from "../components/HandbackDialog";
import { canMoveTask, MoveTaskDialog } from "../components/MoveTaskDialog";
import { SwitchTaskDialog } from "../components/SwitchTaskDialog";
import { FirstTaskGuide } from "../components/FirstTaskGuide";
import { EmptyState } from "../components/EmptyState";
import { AgentFinishNote } from "../components/AgentFinishNote";
import { KeptCommitsNote } from "../components/KeptCommits";
import { MergeNote, changeKeepOpen } from "../components/MergeNote";
import { RubricReview, rubricProgress } from "../components/RubricReview";
import { SandboxAsk } from "../components/SandboxQuestions";
import { SecretConsent, SecretRequestsPanel } from "../components/SecretRequests";
import { ChecksPanel, checksNeedingAttention } from "../components/ChecksPanel";
import { TaskChanges } from "../components/TaskChanges";
import { TerminalDrawer } from "../components/TerminalDrawer";
import { Button } from "@astryxdesign/core/Button";
import {
  reviewRouteFor,
  taskMenuActions,
  type DetailTab,
  type HeaderActionKey,
} from "./taskDetail/actions";
import { pendingQuestions } from "../lib/sandboxAsk";
import { OutsideSandboxPanel, SandboxPanel } from "./taskDetail/SandboxPanel";
import { handbackHandlers, taskActionHandlers } from "./taskDetail/handlers";
import {
  prefersReducedMotion,
  useApprovalFocus,
  useCollapsingHeader,
  useMessageAnchor,
  usePageTop,
  usePullRequestTarget,
  useRelationTitles,
  useTabKeepsHeader,
  useTaskBranch,
  useTaskExtras,
  useWide,
} from "./taskDetail/hooks";
import { SpendPausedNotice, TaskSkeleton } from "./taskDetail/parts";
import { TimelinePanel, timelineFor } from "./taskDetail/Timeline";
import { SharedBranchPanel, WorktreePanel } from "./taskDetail/WorktreePanels";
import {
  ArtifactsPanel,
  ImagesPanel,
  LearningsPanel,
  ReferencedPanel,
  RunPanel,
  TaskInfoPanel,
} from "./taskDetail/RailPanels";
import { isFinishedSubtask, RelatedPanel, SubtasksPanel } from "./taskDetail/SubtaskPanels";
import { PrimaryAction, TaskActionBar, TaskBar, TaskHeader, TaskMetaLine } from "./taskDetail/TaskHeader";
import { TaskPhoneBar, TaskPhoneTitle } from "./taskDetail/PhoneBar";
import { useWorktreeConfirm, WorktreeConfirmDialog } from "./taskDetail/WorktreeConfirmDialog";
import { DeleteTaskDialog, StartAnywayDialog, useDeleteTaskDialog } from "./taskDetail/ConfirmDialogs";
import { askBeforeDone, MarkDoneDialogs } from "./taskDetail/MarkDone";
import { PullRequestDialog, usePullRequestDialog } from "./taskDetail/PullRequestDialog";
import {
  FollowupDialog,
  reviewFollowupTitle,
  useFollowupDialog,
} from "./taskDetail/FollowupDialog";

/*
 * The task page. Its parts live in pages/taskDetail/: the header and tab bar,
 * the rail's panels, the timeline, the dialogs (each with its own state where
 * it has any), and the page's hooks. This file holds the task's state, its
 * actions and how the parts are put together.
 */

export function TaskDetail({
  id,
  pollMs,
  pendingPrompt: dashboardPrompt,
}: {
  id: string;
  pollMs: number;
  /**
   * This task's held prompt from the shell's dashboard read: a plain-text
   * prompt's choices. A string, not the dashboard, so another task's change
   * to the dashboard does not render this page.
   */
  pendingPrompt?: string;
}): ReactNode {
  // No clock here: each relative time reads the shared one (useClock), so
  // the page renders only when the task, its messages or its state change.
  const navigate = useNavigate();
  const location = useLocation();
  const modules = useModules();
  const { role } = useViewer();
  const { projects } = useProject();
  const operates = canOperate(role);
  const reportProblem = useReportProblem();
  const admin = isAdmin(role);
  const {
    task,
    messages,
    loading,
    error,
    conversationLoading,
    conversationError,
    refresh,
    refreshConversation,
    setTask,
  } = useTask(id, { pollMs });

  const [busyAction, setBusyAction] = useState<string | null>(null);
  const [terminalOpen, setTerminalOpen] = useState(false);
  const [tab, setTab] = useState<DetailTab>("conversation");
  const confirm = useWorktreeConfirm();
  const [diffNonce, setDiffNonce] = useState(0);
  const followup = useFollowupDialog(task?.project_id);
  // The subtasks whose outcome the handback dialog previews, and the task
  // they go to (this task from its Subtasks panel, the parent from a subtask).
  const [handback, setHandback] = useState<{ parentId: string; subtaskIds: string[] } | null>(
    null,
  );
  // Stable, for the memoised Subtasks and Related panels.
  const openHandback = useCallback((parentId: string, subtaskIds: string[]) => {
    if (subtaskIds.length) setHandback({ parentId, subtaskIds });
  }, []);
  const pr = usePullRequestDialog();
  // The question Mark done is at (MarkDone.tsx).
  const [doneStep, setDoneStep] = useState<DoneStep | null>(null);
  // Edit (queued) or rename (any other status), and delete.
  const [editOpen, setEditOpen] = useState(false);
  const [moveOpen, setMoveOpen] = useState(false);
  const [switchOpen, setSwitchOpen] = useState(false);
  // Move to another machine needs the runners only for a task that can move.
  const moveRunners = useRunners(
    operates && ["failed", "stopped", "done"].includes(task?.status ?? ""),
  );
  const deletion = useDeleteTaskDialog();
  // The explanation shown before starting a task whose account is out of
  // plan usage; null while the dialog is closed.
  const [startAnyway, setStartAnyway] = useState<string | null>(null);
  const terminalButtonRef = useRef<HTMLButtonElement | null>(null);
  const pageRef = useRef<HTMLElement | null>(null);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const sentinelRef = useRef<HTMLDivElement | null>(null);
  const wide = useWide();
  const phone = usePhone();
  const hasTask = Boolean(task);
  const canDelete = task ? ["queued", "done", "failed", "stopped"].includes(task.status) : false;
  useKeyboard(
    [
      {
        keys: "e",
        handler: () => {
          if (task) setEditOpen(true);
        },
      },
      {
        keys: "d",
        handler: () => {
          if (!canDelete) return;
          deletion.ask();
        },
      },
    ],
    operates && hasTask,
  );
  usePageTop(pageRef, hasTask);

  const { proposedLearnings, refreshLearnings, taskArtifacts, taskSchedule, taskTrigger } =
    useTaskExtras(id, task);

  useEffect(() => {
    if (task) document.title = t("taskDetail.documentTitle", { title: task.title });
    return () => {
      document.title = t("app.productName");
    };
  }, [task?.title]);

  // The details tab exists only while the rail is folded away; widening the
  // window puts the rail back beside the conversation.
  useEffect(() => {
    if (wide) setTab((current) => (current === "details" ? "conversation" : current));
  }, [wide]);

  const collapsed = useCollapsingHeader(scrollRef, sentinelRef, hasTask);
  useTabKeepsHeader(tab, scrollRef, sentinelRef);
  const relationTitle = useRelationTitles(task);

  const searchParams = useMemo(() => new URLSearchParams(location.search), [location.search]);
  const focusSeq = useMemo(() => {
    const value = Number(searchParams.get("seq"));
    return Number.isFinite(value) && value > 0 ? value : undefined;
  }, [searchParams]);

  useMessageAnchor(location.hash, messages.length, setTab);
  // #changes opens the diff (the demo tour links there).
  useEffect(() => {
    if (location.hash === "#changes") setTab("changes");
  }, [location.hash]);
  useApprovalFocus({
    approvalHash: location.hash === "#approval",
    heldNow: task?.status === "needs_input" || Boolean(task?.pending_sandbox_questions),
    approvalDialog: task?.dialog?.id ?? task?.sandbox_questions?.[0]?.id ?? "",
    tab,
    setTab,
  });

  // Only the plain-text fallback reads the dashboard; a parsed dialog arrives
  // on the task itself.
  const pendingPrompt = task?.status === "needs_input" && !task.dialog ? dashboardPrompt : undefined;

  const lastBlockedMessage = useMemo(() => {
    for (let index = messages.length - 1; index >= 0; index -= 1) {
      const message = messages[index];
      if (message.kind === "status") return statusText(message);
      if (message.kind === "error") return message.content;
    }
    return "";
  }, [messages]);

  const question = stripAnsi(
    pendingPrompt?.trim() ||
      lastBlockedMessage.trim() ||
      t("taskDetail.blockedFallback"),
  );

  const targetBranch = task?.run?.branch || task?.run?.checkout_branch;
  const { target: prTarget, refetch: refetchPrTarget } = usePullRequestTarget(
    id,
    targetBranch,
    modules.on("git_review"),
  );
  const branchStamp = `${task?.updated_at ?? ""}|${task?.run?.id ?? ""}|${task?.run?.status ?? ""}`;
  const { taskBranch, refetch: refetchTaskBranch } = useTaskBranch(id, targetBranch, branchStamp);

  // Only a task on a runner, or held on one, names a runner on its timeline.
  const runners = useRunners(Boolean(task?.runner_id || task?.queue_hold?.runner));
  const timeline = useMemo(
    () => (task ? timelineFor(task, messages, runners) : []),
    [task, messages, runners],
  );

  // A handback the parent could not take (no live agent) arrives here from
  // the subtask's page: open the follow-up dialog prefilled with it.
  const loadedId = task?.id;
  const loadedStatus = task?.status;
  useEffect(() => {
    if (loadedId !== id) return;
    const stash = takeHandbackFollowup(id);
    if (!stash) return;
    followup.setPrompt(stash.prompt);
    followup.setRefs(stash.refs.slice(0, 8));
    followup.setTitle("");
    followup.setFromReview(false);
    followup.setWait(loadedStatus === "done");
    followup.setError(null);
    followup.setOpen(true);
  }, [id, loadedId, loadedStatus]);

  if (loading && !task) return <TaskSkeleton />;

  if (!task) {
    return (
      <section className="page">
        <EmptyState
          title={t("taskDetail.unavailable.title")}
          body={error ? errorMessage(error) : t("taskDetail.unavailable.body")}
          action={
            <div className="empty-actions">
              <Button label={t("common.tryAgain")} size="sm" onClick={refresh} />
              <Button href="/tasks" label={t("taskDetail.backToTasks")} variant="ghost" size="sm" />
            </div>
          }
        />
      </section>
    );
  }

  const canStop = ["queued", "starting", "running", "needs_input", "review", "waiting"].includes(
    task.status,
  );
  const usageLimited = Boolean(task.usage_limited) && task.status !== "done";
  const canSwitch =
    operates && Boolean(task.usage_limited) && task.status !== "done" && task.status !== "starting";
  const canRetry = ["failed", "stopped", "done"].includes(task.status);
  const canDone = ["queued", "review", "waiting", "needs_input", "stopped"].includes(task.status);
  const canStart = task.status === "queued";
  // Queued or finished tasks can be deleted; the server refuses one other
  // work depends on, or whose worktree is still on disk.
  const actionsDisabled = busyAction !== null;
  // Paused at its task limit with no dialog up: the person's reply is what
  // lets it go on, so the composer stays open.
  const spendPaused = task.status === "needs_input" && Boolean(task.spend?.paused) && !task.dialog;
  const {
    active: taskIsActive, runWorktree, sharedBranch, runBranch, mergeBase, commitsOnBase, mergeCheckout,
  } = taskMerge(task, taskBranch);
  const canMaintainWorktree = Boolean(runWorktree) && !taskIsActive;
  const canCleanup = canMaintainWorktree && task.run?.status === "ended";
  const canMergeShared = Boolean(sharedBranch) && !taskIsActive;
  const prURL = task.run?.pr_url;
  // Pull and merge requests belong to the Git review module.
  const gitReviewOn = modules.on("git_review");
  const canOpenPR = gitReviewOn && Boolean(runBranch) && !taskIsActive;
  // The provider the rail speaks for: the open request's, else the human's
  // last successful choice for this repository, else the one the remote's
  // host names, else GitHub.
  const prURLProvider = providerOfRequestURL(prURL);
  const railProvider: RequestProvider =
    prURLProvider ?? loadRequestProvider(task.repo_path) ?? prTarget?.detected ?? "github";
  const {
    signed: rubricSigned,
    total: rubricTotal,
    open: rubricOpen,
  } = rubricProgress(task);
  const checkAttention = checksNeedingAttention(task);

  const {
    runTaskAction,
    confirmStartAnyway,
    confirmForceDone,
    handleAnswer,
    handleRawKeys,
    handleCapture,
    handleSend,
  } = taskActionHandlers({
    id,
    task,
    busyAction,
    setBusyAction,
    setTask,
    refresh,
    refreshConversation,
    setDiffNonce,
    onOpenCriteria: () => setDoneStep("rubric"),
    onForcedDone: () => setDoneStep(null),
    setStartAnyway,
  });

  const reviewRoute = reviewRouteFor(
    task,
    async (text) => {
      const sent = await handleSend(text, [], []);
      if (sent) setTab("conversation");
      return sent;
    },
    (text) => openFollowup(text, true),
  );

  const openPRDialog = () => {
    pr.show({ title: task.title, body: task.prompt, provider: railProvider });
    refetchPrTarget();
  };

  const herdrSession = task.run?.herdr_session ?? "platform";
  // A run in the built-in terminal host has no herdr session to attach to;
  // the terminal drawer is its only view.
  const inHost = herdrSession === HOST_SESSION;
  const openInHerdr = async () => {
    const command = `herdr session attach ${herdrSession}`;
    const copied = await copyText(command);
    if (copied) {
      toast.success(t("taskDetail.toast.herdrCopied", { command }));
    } else {
      toast.error(t("taskDetail.toast.herdrClipboard", { command }));
    }
  };

  const closeTerminal = () => {
    setTerminalOpen(false);
    // On a phone the terminal was opened from the More menu.
    window.setTimeout(() => {
      const more = document.querySelector<HTMLElement>(".task-tabbar__more");
      (terminalButtonRef.current ?? more)?.focus();
    }, 0);
  };

  const toggleTerminal = () => {
    setTerminalOpen((open) => {
      if (!open && tab === "details") setTab("conversation");
      return !open;
    });
  };

  // On a phone the terminal is a row of the More menu.
  const terminalAction: MenuAction = {
    key: "terminal",
    label: t("taskDetail.terminal.label"),
    hint: !task.run
      ? t("taskDetail.terminal.noPane")
      : terminalOpen
        ? t("taskDetail.terminal.hide")
        : t("taskDetail.terminal.show"),
    icon: "terminal",
    onSelect: toggleTerminal,
    disabled: !task.run && !terminalOpen,
  };

  const openFollowup = (prompt = "", fromReview = false) => {
    followup.setPrompt(prompt);
    followup.setFromReview(fromReview);
    followup.setTitle(fromReview ? reviewFollowupTitle(task.title) : "");
    followup.setWait(true);
    followup.setError(null);
    followup.setRefs([]);
    followup.images.clear();
    followup.setOpen(true);
  };

  const canHandBack = Boolean(task.subtask_key && task.parent_id) && isFinishedSubtask(task);
  const { onHandbackSent, onHandbackFollowup } = handbackHandlers({
    id,
    handback,
    setHandback,
    setTask,
    refresh,
    openFollowup,
    followup,
    navigate,
  });

  // One lit button per state: the action the signaller most likely takes
  // next. Everything else that is allowed lives in the "More" menu, except
  // Stop while an agent is actually on the line; on a phone that is there too.
  const allowed: Record<HeaderActionKey, boolean> = {
    start: operates && canStart,
    stop: operates && canStop,
    retry: operates && canRetry,
    done: operates && canDone,
    followup: operates && !taskIsActive,
  };
  const runAction = (key: HeaderActionKey) => {
    if (key === "followup") openFollowup();
    else if (key === "start" && task.queue_hold) {
      const holdRunner = task.queue_hold.runner;
      setStartAnyway(queueHoldDetail(task.queue_hold, holdRunner ? runnerLabel(runners, holdRunner) : undefined));
    }
    else if (key === "done") {
      const step = askBeforeDone(task);
      setDoneStep(step);
      if (!step) void runTaskAction("done");
    }
    else void runTaskAction(key);
  };
  const primaryKey: HeaderActionKey | null =
    task.status === "queued"
      ? "start"
      : task.status === "review"
        ? "done"
        : task.status === "done"
          ? "followup"
          : task.status === "failed" || task.status === "stopped"
            ? "retry"
            : null;
  const stopVisible = operates && !phone && ["starting", "running", "needs_input", "waiting"].includes(task.status);
  const closesMerged = Boolean(projects.find(({ id: known }) => known === task.project_id)?.close_merged_tasks);
  const menuActions = taskMenuActions({
    task,
    allowed,
    primaryKey,
    stopVisible,
    rubricOpen,
    actionsDisabled,
    onAction: runAction,
    canHandBack: operates && canHandBack,
    onHandback: () => openHandback(task.parent_id ?? "", [task.id]),
    keepsOpen: task.merge_follow?.keep_open,
    onKeepOpen:
      operates && closesMerged && task.status !== "done"
        ? () => void changeKeepOpen(task, !task.merge_follow?.keep_open, setTask)
        : undefined,
    canSwitch,
    onSwitch: canSwitch ? () => setSwitchOpen(true) : undefined,
    canMove: operates && canMoveTask(task, moveRunners),
    onMove: () => setMoveOpen(true),
    inHost,
    herdrSession,
    onCopyHerdr: () => void openInHerdr(),
    onEdit: operates ? () => setEditOpen(true) : undefined,
    onReport: reportProblem ? () => reportProblem(task.id) : undefined,
    canDelete: operates && canDelete,
    onDelete: deletion.ask,
  });

  const primaryAllowed = primaryKey !== null && allowed[primaryKey];
  const primary: ReactNode =
    primaryKey && primaryAllowed ? (
      <PrimaryAction
        actionKey={primaryKey}
        task={task}
        busy={busyAction === primaryKey}
        disabled={actionsDisabled}
        rubricOpen={rubricOpen}
        rubricSigned={rubricSigned}
        rubricTotal={rubricTotal}
        checksPending={checkAttention.length > 0}
        bar={phone}
        onRun={() => runAction(primaryKey)}
      />
    ) : null;

  const scrollToTop = () => {
    const root = scrollRef.current;
    if (!root) return;
    root.querySelector<HTMLElement>(".task-header__title")?.focus({ preventScroll: true });
    root.scrollTo({ top: 0, behavior: prefersReducedMotion() ? "auto" : "smooth" });
  };

  // What an agent or a merge did with the task: pinned above the composer, or
  // on a phone the last thing in the conversation, so it scrolls with it.
  const settledNotes = (
    <>
      <AgentFinishNote finish={task.agent_finish} />
      <MergeNote task={task} follows={closesMerged} onChanged={operates ? setTask : undefined} />
    </>
  );

  const changesTracked = Boolean(runWorktree || task.run?.base_tree);

  const railPanels = (
    <>
      <SecretRequestsPanel requests={task.secret_requests} onChanged={refresh} />
      {task.question ? null : <ChecksPanel task={task} onUpdated={setTask} sendRoute={reviewRoute} />}
      {runWorktree ? (
        <WorktreePanel
          task={task}
          runWorktree={runWorktree}
          taskBranch={taskBranch}
          prURL={prURL}
          prURLProvider={prURLProvider}
          runBranch={runBranch}
          mergeBase={mergeBase}
          canMaintainWorktree={canMaintainWorktree}
          canCleanup={canCleanup}
          canOpenPR={canOpenPR}
          gitReviewOn={gitReviewOn}
          railProvider={railProvider}
          onMerge={() => confirm.ask({ kind: "merge" })}
          onCleanup={() => confirm.ask({ kind: "cleanup", force: false })}
          onOpenRequest={openPRDialog}
        />
      ) : null}

      {sharedBranch && taskBranch && !task.question ? (
        <SharedBranchPanel
          task={task}
          sharedBranch={sharedBranch}
          taskBranch={taskBranch}
          prURL={prURL}
          canMergeShared={canMergeShared}
          canOpenPR={canOpenPR}
          gitReviewOn={gitReviewOn}
          railProvider={railProvider}
          onMerge={() => confirm.ask({ kind: "merge" })}
          onOpenRequest={openPRDialog}
        />
      ) : null}

      {taskArtifacts.length ? <ArtifactsPanel artifacts={taskArtifacts} /> : null}
      {task.image_refs?.length ? <ImagesPanel images={task.image_refs} /> : null}
      {task.artifact_refs?.length ? <ReferencedPanel refs={task.artifact_refs} /> : null}
      {task.subtasks?.length ? (
        <SubtasksPanel
          task={task}
          subtasks={task.subtasks}
          relationTitle={relationTitle}
          onHandback={openHandback}
        />
      ) : null}
      <RunPanel task={task} />
      {task.sandbox_state === "outside" ? <OutsideSandboxPanel exception={task.sandbox_exception} /> : null}
      {task.run?.sandbox ? <SandboxPanel recipe={task.run.sandbox} questions={task.sandbox_questions} /> : null}
      <TimelinePanel timeline={timeline} />
      {proposedLearnings.length ? (
        <LearningsPanel learnings={proposedLearnings} onChanged={refreshLearnings} />
      ) : null}
      {task.parent_id || task.depends_on || task.children?.length ? (
        <RelatedPanel
          task={task}
          relationTitle={relationTitle}
          canHandBack={canHandBack}
          onHandback={openHandback}
        />
      ) : null}
      <TaskInfoPanel
        task={task}
        messageCount={messages.length}
        runWorktree={runWorktree}
        rubricSigned={rubricSigned}
        rubricTotal={rubricTotal}
        schedule={taskSchedule}
        trigger={taskTrigger}
      />
    </>
  );

  return (
    <section className="page page--task" data-status={task.status} ref={pageRef}>
      <div className="detail-body" data-tab={tab}>
        <div
          className="detail-main"
          data-terminal={terminalOpen ? "true" : undefined}
          data-collapsed={collapsed ? "true" : undefined}
        >
          {phone ? (
            <TaskPhoneTitle task={task} />
          ) : (
            <TaskActionBar
              task={task}
              messages={messages}
              collapsed={collapsed}
              onTitleClick={scrollToTop}
              terminalOpen={terminalOpen}
              onToggleTerminal={toggleTerminal}
              terminalButtonRef={terminalButtonRef}
              stopVisible={stopVisible}
              stopBusy={busyAction === "stop"}
              actionsDisabled={actionsDisabled}
              onStop={() => void runTaskAction("stop")}
              menuActions={menuActions}
              primary={primary}
            />
          )}

          <div className="detail-scroll conversation__scroll" ref={scrollRef}>
            <TaskHeader
              task={task}
              error={error}
              onRetry={refresh}
              sentinelRef={sentinelRef}
              usageLimited={usageLimited}
              phone={phone}
              onSwitch={canSwitch ? () => setSwitchOpen(true) : undefined}
            />

            {phone ? null : (
              <TaskBar
                wide={wide}
                tab={tab}
                onTabChange={setTab}
                messageCount={messages.length}
                changesTracked={changesTracked}
              />
            )}

            <div
              className="detail-panel detail-panel--conversation"
              id="panel-conversation"
              role="tabpanel"
              aria-labelledby="tab-conversation"
              hidden={tab !== "conversation"}
            >
              {tab === "conversation" ? (
                <MarkdownCodeTextContext.Provider value={true}>
                <Conversation
                  task={task}
                  messages={messages}
                  loading={conversationLoading}
                  error={conversationError}
                  onRetry={refreshConversation}
                  agentKind={task.agent_kind}
                  focusSeq={focusSeq}
                  scrollRef={scrollRef}
                />
                </MarkdownCodeTextContext.Provider>
              ) : null}
              {phone && tab === "conversation" ? settledNotes : null}
            </div>
            <div
              className="detail-panel detail-panel--changes"
              id="panel-changes"
              role="tabpanel"
              aria-labelledby="tab-changes"
              hidden={tab !== "changes"}
            >
              {tab === "changes" ? (
                <TaskChanges key={`${task.id}-${diffNonce}`} task={task} review={operates ? reviewRoute : undefined} />
              ) : null}
            </div>
            {wide ? null : (
              <div
                className="detail-panel detail-panel--details"
                id="panel-details"
                role="tabpanel"
                aria-labelledby="tab-details"
                hidden={tab !== "details"}
              >
                {tab === "details" ? (
                  <div className="detail-details">
                    {phone ? <TaskMetaLine task={task} /> : null}
                    {phone && task.rubric?.length ? <RubricReview task={task} onUpdated={setTask} /> : null}
                    {railPanels}
                  </div>
                ) : null}
              </div>
            )}
          </div>

          <TerminalDrawer
            taskId={id}
            open={terminalOpen}
            onClose={closeTerminal}
            pollMs={pollMs}
          />

          {tab === "conversation" ? (
            <div
              className="task-dock"
              data-tour="reply"
              data-held={task.status === "needs_input" ? "true" : undefined}
            >
              <FirstTaskGuide
                taskId={task.id}
                status={task.status}
                agent={agentLabel(task.agent_kind)}
                worktree={Boolean(runWorktree)}
              />
              {phone ? null : settledNotes}
              {!wide && !phone && task.rubric?.length ? (
                <RubricReview task={task} onUpdated={setTask} variant="bar" />
              ) : null}
              <KeptCommitsNote task={task} operates={operates} onChanged={setTask} />
              <SandboxAsk questions={pendingQuestions(task, operates)} onChanged={refresh} />
              {admin ? <SecretConsent requests={task.secret_requests} onChanged={refresh} /> : null}
              {!operates ? (
                <p className="read-only-note" role="note">
                  <Icon name="user" size={13} />
                  {task.status === "needs_input"
                    ? t("taskDetail.readOnly.waiting", { agent: agentLabel(task.agent_kind) })
                    : t("taskDetail.readOnly.note")}
                </p>
              ) : task.status === "needs_input" && !spendPaused ? (
                <ApprovalBar
                  dialog={task.dialog}
                  fallbackText={question}
                  agentName={agentLabel(task.agent_kind)}
                  busy={busyAction !== null}
                  onAnswer={handleAnswer}
                  onSendKeys={handleRawKeys}
                  onCapture={handleCapture}
                  agentVersion={task.run?.agent_version}
                  agentCompat={task.run?.agent_compat}
                  onOpenTerminal={terminalOpen ? undefined : toggleTerminal}
                  ruleScope={
                    admin && task.project_id
                      ? {
                          projectId: task.project_id,
                          workdir: task.run?.worktree_path || task.repo_path,
                          taskTitle: task.title,
                          onSaved: refresh,
                        }
                      : undefined
                  }
                />
              ) : (
                <>
                  {spendPaused && task.spend ? <SpendPausedNotice spend={task.spend} /> : null}
                  {phone ? null : <BackgroundJobs jobs={task.background} status={task.status} />}
                  <OpenQuestions
                    key={task.id}
                    messages={messages}
                    runId={task.run?.id}
                    status={task.status}
                    agentName={agentLabel(task.agent_kind)}
                    onSend={(text) => handleSend(text, [], [])}
                  />
                  <Composer
                    taskId={task.id}
                    status={task.status}
                    agentKind={task.agent_kind}
                    projectId={task.project_id}
                    onSend={handleSend}
                  />
                </>
              )}
            </div>
          ) : null}
        </div>

        {wide ? (
          <aside className="detail-rail" aria-label={t("taskDetail.rail.label")}>
            {task.rubric?.length ? <RubricReview task={task} onUpdated={setTask} /> : null}
            {railPanels}
          </aside>
        ) : null}
      </div>

      {phone ? (
        <TaskPhoneBar
          task={task}
          messages={messages}
          tab={tab}
          onTabChange={setTab}
          changesTracked={changesTracked}
          terminal={terminalAction}
          menuActions={menuActions}
          primary={primary}
        />
      ) : null}

      {confirm.confirmState !== null ? (
        <WorktreeConfirmDialog
          confirm={confirm}
          id={id}
          onDone={() => {
            setDiffNonce((value) => value + 1);
            refetchTaskBranch();
            refresh();
          }}
          task={task}
          taskBranch={taskBranch}
          runBranch={runBranch}
          mergeBase={mergeBase}
          commitsOnBase={commitsOnBase}
          mergeCheckout={mergeCheckout}
          runWorktree={runWorktree}
        />
      ) : null}

      {startAnyway !== null ? (
        <StartAnywayDialog
          explanation={startAnyway}
          busy={busyAction === "start"}
          onDismiss={() => setStartAnyway(null)}
          onStart={() => void confirmStartAnyway()}
        />
      ) : null}

      <MarkDoneDialogs
        task={task}
        step={doneStep}
        onStep={setDoneStep}
        busy={busyAction === "done"}
        onDone={() => void runTaskAction("done")}
        onForceDone={() => void confirmForceDone()}
      />

      {pr.open ? (
        <PullRequestDialog
          pr={pr}
          id={id}
          task={task}
          target={prTarget}
          runBranch={runBranch}
          prURL={prURL}
          prURLProvider={prURLProvider}
          taskBranch={taskBranch}
          onOpened={refresh}
        />
      ) : null}

      {operates && editOpen ? (
        <EditTaskDialog
          open
          task={task}
          onClose={() => setEditOpen(false)}
          onSaved={(updated) => {
            setEditOpen(false);
            setTask(updated);
            toast.success(
              task.status === "queued" ? t("taskDetail.toast.updated") : t("taskDetail.toast.renamed"),
            );
          }}
        />
      ) : null}

      {deletion.open ? <DeleteTaskDialog state={deletion} task={task} /> : null}

      {operates && moveOpen ? (
        <MoveTaskDialog
          open
          task={task}
          onClose={() => setMoveOpen(false)}
          onMoved={(moved) => {
            setMoveOpen(false);
            setTask(moved);
            // A new machine is a new run: its checkout, diff and conversation.
            setDiffNonce((value) => value + 1);
            refreshConversation();
          }}
        />
      ) : null}

      {operates && switchOpen ? (
        <SwitchTaskDialog
          open
          task={task}
          onClose={() => setSwitchOpen(false)}
          onSwitched={(switched) => {
            setSwitchOpen(false);
            setTask(switched);
            // A new subscription is a new run: its checkout, diff and conversation.
            setDiffNonce((value) => value + 1);
            refreshConversation();
          }}
        />
      ) : null}

      {operates && handback !== null ? (
        <HandbackDialog
          open
          parentId={handback.parentId}
          subtaskIds={handback.subtaskIds}
          onClose={() => setHandback(null)}
          onSent={onHandbackSent}
          onFollowup={onHandbackFollowup}
        />
      ) : null}

      {followup.open ? <FollowupDialog followup={followup} id={id} task={task} /> : null}
    </section>
  );
}
