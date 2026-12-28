import type { ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Icon } from "../../components/Icon";
import { heldReason } from "../../components/MergeNote";
import { RequestStatusLine, useRequestStatus } from "../../components/RequestSignals";
import type { MenuAction } from "../../components/SaveAsMenu";
import { useClock } from "../../hooks/useClock";
import { t } from "../../i18n";
import type { PullRequestStatus, RequestProvider, Task, TaskBranch } from "../../lib/api";
import { moduleOn } from "../../lib/modules";
import { useProject } from "../../lib/project";
import { loadRequestProvider, providerOfRequestURL, requestDestination } from "../../lib/requestProvider";
import type { taskMerge } from "../../lib/taskDone";
import { afterMerge, openableOn, requestStep, requestURL, type AfterMerge, type RequestStep } from "../../lib/taskRequest";
import { usePullRequestTarget } from "../taskDetail/hooks";
import { PullRequestDialog, usePullRequestDialog } from "../taskDetail/PullRequestDialog";
import { RequestLink } from "./PushAction";
import { useTaskCards } from "./TaskCard";

/*
 * The pull or merge request of a finished task, as its card in the chat leads
 * with it: open one, review it on the Git host, and after the merge what the
 * agent makes of the task. Which of them it is, lib/taskRequest.ts decides. The
 * request itself is opened by the dialog and the endpoint of the task's page,
 * the merge is noticed by the server (request_merges.go), and the agent closes
 * the task under its own permission (thread_close_action.go).
 */

export interface TaskRequestState {
  step: RequestStep;
  url: string | undefined;
  /** What the link and the buttons call it: a pull or a merge request. */
  provider: RequestProvider | undefined;
  status: PullRequestStatus | undefined;
  /** Whether a push can go out from here. */
  canPush: boolean;
  /** Opens the dialog that pushes the branch, for a new request or for more commits in the open one. */
  show: () => void;
  /** Why the last try got no further: the sign-in to the Git host did not answer. */
  signInProblem: string | null;
  dialog: ReactNode;
}

export function useTaskRequest({ task, merge, taskBranch, branchKnown, operates, onOpened }: {
  task: Task;
  merge: ReturnType<typeof taskMerge>;
  taskBranch: TaskBranch | null;
  branchKnown: boolean;
  operates: boolean;
  onOpened: () => void;
}): TaskRequestState {
  const { projects } = useProject();
  const pr = usePullRequestDialog();
  const url = task.question ? undefined : requestURL(task);
  const status = useRequestStatus({ url, project: task.project_id, merge: task.merge_follow?.merge });
  // The task's own project says whether it works with requests: a thread can
  // reach another one than the selected one.
  const reviews = moduleOn(projects.find(({ id }) => id === task.project_id), "git_review");
  const rests = !task.question && (task.status === "review" || task.status === "done");
  const { target, settled, refetch } = usePullRequestTarget(
    task.id,
    merge.runBranch,
    operates && reviews && rests && Boolean(taskBranch) && (!taskBranch?.branch.merged || merge.uncommitted),
  );
  const openOn = openableOn(target, Boolean(requestDestination(target)), [
    providerOfRequestURL(task.run?.pr_url), loadRequestProvider(task.repo_path), target?.detected,
  ]);
  const step = requestStep({
    task, merge, branch: taskBranch?.branch, branchKnown, targetKnown: settled, provider: openOn, status,
  });
  // Only an open request is one the dialog adds commits to.
  const updates = step.kind === "review" ? task.run?.pr_url : undefined;
  const provider = providerOfRequestURL(url) ?? openOn;
  return {
    step, url, provider, status, canPush: Boolean(openOn),
    show: () => {
      refetch(true);
      pr.show({ title: task.title, body: task.prompt, provider: openOn ?? provider ?? "github" });
    },
    signInProblem: pr.open ? null : pr.signInProblem,
    dialog: pr.open ? (
      <PullRequestDialog
        pr={pr}
        id={task.id}
        task={task}
        target={target}
        runBranch={merge.runBranch}
        prURL={updates}
        prURLProvider={providerOfRequestURL(updates)}
        taskBranch={taskBranch}
        onOpened={onOpened}
      />
    ) : null,
  };
}

/** The request with its state on the Git host, and what is next with it. */
export function TaskRequest({ task, request, after }: {
  task: Task;
  request: TaskRequestState;
  after: AfterMerge | undefined;
}): ReactNode {
  const { url, step, status } = request;
  if (!url) return null;
  const provider = request.provider ?? "";
  const merge = task.merge_follow?.merge;
  return (
    <>
      <div className="agent-task__request">
        <RequestLink url={url} />
        <RequestStatusLine status={status} merge={merge?.url === url ? merge : undefined} />
      </div>
      {step.kind === "review" && step.approved ? <p className="agent-task__note">{t("agentTask.request.approved")}</p> : null}
      {step.kind === "open" && step.earlier ? (
        <p className="agent-task__note">
          {step.earlier === "closed" ? t("agentTask.request.closed", { provider }) : t("agentTask.request.since", { provider })}
        </p>
      ) : null}
      {after && task.status === "review" ? <Merged task={task} state={after} /> : null}
    </>
  );
}

function mergedText(state: AfterMerge): string {
  switch (state) {
    case "kept":
      return t("agentTask.merged.kept");
    case "checking":
      return t("agentTask.merged.checking");
    case "proposed":
      return t("agentTask.merged.proposed");
    case "left":
      return t("agentTask.merged.left");
    case "failed":
      return t("agentTask.merged.failed");
    case "held":
      return t("agentTask.merged.held");
    default:
      return t("agentTask.merged.unasked");
  }
}

/** Where the agent is with a task whose request was merged; undefined for one that was not. */
export function useAfterMerge(task: Task, request: TaskRequestState): AfterMerge | undefined {
  const { checks, held } = useTaskCards();
  return useClock((now) => (request.step.kind !== "merged" ? undefined : afterMerge({
    follow: task.merge_follow,
    mergedAt: task.merge_follow?.merge?.merged_at ?? request.status?.merged_at,
    check: checks[task.id],
    held,
    now,
  })));
}

/** Its work is merged and it is still open: the agent looks at it, or why it stays open. */
function Merged({ task, state }: { task: Task; state: AfterMerge }): ReactNode {
  const { checks, showTurn } = useTaskCards();
  const follow = task.merge_follow;
  const check = checks[task.id];
  return (
    <>
      <div className="agent-task__line">
        <p className="agent-task__note" role="status">{mergedText(state)}</p>
        {check && (state === "left" || state === "proposed") ? (
          <Button
            label={state === "left" ? t("agentTask.merged.left.show") : t("agentTask.merged.proposed.show")}
            size="sm"
            variant="ghost"
            onClick={() => showTurn(check.turn)}
          />
        ) : null}
      </div>
      {/* The project marks tasks done after their merge, and this one is not: the server says why. */}
      {follow?.held && !follow.keep_open ? <p className="agent-task__note">{heldReason(follow)}</p> : null}
    </>
  );
}

/** The one button a finished task leads with; null where it does not go by a request. */
export function RequestButton({ task, request, isDisabled, onCommit }: {
  task: Task;
  request: TaskRequestState;
  isDisabled: boolean;
  /** Asks the task's agent to commit; absent once it hears nobody. */
  onCommit?: () => void;
}): ReactNode {
  const { step, url, show } = request;
  const provider = request.provider ?? "";
  // A done task leaves nothing the person has to do first.
  const variant = task.status === "review" ? "primary" : "secondary";
  switch (step.kind) {
    case "open":
      return (
        <Button
          label={t("agentTask.request.open", { provider })}
          size="sm"
          variant={variant}
          icon={<Icon name="branch" size={13} />}
          isDisabled={isDisabled}
          aria-haspopup="dialog"
          onClick={show}
        />
      );
    case "review":
      return url && /^https?:\/\//i.test(url) ? (
        <Button
          label={t("agentTask.request.review", { provider })}
          size="sm"
          variant={variant}
          icon={<Icon name="external" size={13} />}
          href={url}
          target="_blank"
          rel="noreferrer noopener"
        />
      ) : null;
    case "commit":
      return onCommit ? <Button label={t("agentTask.commit")} size="sm" variant={variant} isDisabled={isDisabled} onClick={onCommit} /> : null;
    default:
      return null;
  }
}

/** Sends what the open request does not have yet, or opens a next one after the merge. */
export function pushMore({ step, provider = "github", canPush, show }: TaskRequestState): MenuAction | null {
  if (!canPush) return null;
  if (step.kind === "review" && step.update === "maybe") {
    return { key: "update", label: t("taskDetail.request.update", { provider }), hint: t("agentTask.request.update.hint"), icon: "branch", onSelect: show };
  }
  if (step.kind === "merged" && step.differs) {
    return { key: "update", label: t("agentTask.request.open", { provider }), hint: t("agentTask.request.differs.hint"), icon: "branch", onSelect: show };
  }
  return null;
}
