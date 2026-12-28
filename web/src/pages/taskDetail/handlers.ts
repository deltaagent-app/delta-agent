import type { Dispatch, SetStateAction } from "react";
import {
  answerTask,
  captureScreen,
  errorCode,
  errorMessage,
  markTaskDone,
  retryTask,
  sendTaskKeys,
  sendTaskMessage,
  startTask,
  stopTask,
  type ArtifactRef,
  type HandbackResult,
  type Task,
} from "../../lib/api";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { describeChoice, dialogAnswer, type DialogChoice } from "../../components/ApprovalBar";
import { stashHandbackFollowup } from "../../components/HandbackDialog";
import type { TaskAction } from "./actions";
import type { FollowupDialogState } from "./FollowupDialog";

/*
 * What the page's buttons do. Plain functions built per render from the
 * page's state, so they read the task as it is now.
 */

/** Start, stop, retry and mark done; answering the agent; sending it a message. */
export function taskActionHandlers({
  id,
  task,
  busyAction,
  setBusyAction,
  setTask,
  refresh,
  refreshConversation,
  setDiffNonce,
  onOpenCriteria,
  onForcedDone,
  setStartAnyway,
}: {
  id: string;
  task: Task;
  busyAction: string | null;
  setBusyAction: (action: string | null) => void;
  setTask: (task: Task) => void;
  refresh: () => void;
  refreshConversation: () => void;
  setDiffNonce: Dispatch<SetStateAction<number>>;
  /** Marking it done was refused: criteria are open. */
  onOpenCriteria: () => void;
  /** It was marked done with criteria open. */
  onForcedDone: () => void;
  setStartAnyway: (explanation: string | null) => void;
}) {
  const runTaskAction = async (action: TaskAction) => {
    if (busyAction) return;
    setBusyAction(action);
    try {
      let updated: Task;
      let message: string;
      if (action === "stop") {
        updated = await stopTask(id);
        message = t("taskDetail.toast.stopped");
      } else if (action === "retry") {
        updated = await retryTask(id);
        message = t("taskDetail.toast.retried");
      } else if (action === "done") {
        updated = await markTaskDone(id);
        message = t("taskDetail.toast.done");
      } else {
        updated = await startTask(id);
        message = t("taskDetail.toast.started");
      }
      setTask(updated);
      toast.success(message);
      setDiffNonce((value) => value + 1);
      refreshConversation();
    } catch (actionError) {
      // The button already asks when criteria are open; this catches a check
      // undone in another tab since the page last loaded.
      if (action === "done" && errorCode(actionError) === "rubric_incomplete") {
        onOpenCriteria();
        refresh();
        return;
      }
      // The queue found the account exhausted since the page loaded.
      if (action === "start" && errorCode(actionError) === "usage_exhausted") {
        setStartAnyway(errorMessage(actionError));
        refresh();
        return;
      }
      toast.error(errorMessage(actionError));
    } finally {
      setBusyAction(null);
    }
  };

  const confirmStartAnyway = async () => {
    if (busyAction) return;
    setBusyAction("start");
    try {
      const updated = await startTask(id, { force: true });
      setTask(updated);
      setStartAnyway(null);
      toast.success(t("taskDetail.toast.startedAnyway"));
      setDiffNonce((value) => value + 1);
      refreshConversation();
    } catch (actionError) {
      toast.error(errorMessage(actionError));
    } finally {
      setBusyAction(null);
    }
  };

  const confirmForceDone = async () => {
    if (busyAction) return;
    setBusyAction("done");
    try {
      const updated = await markTaskDone(id, true);
      setTask(updated);
      onForcedDone();
      toast.success(t("taskDetail.toast.doneWithOpen"));
      refreshConversation();
    } catch (actionError) {
      toast.error(errorMessage(actionError));
    } finally {
      setBusyAction(null);
    }
  };

  const handleAnswer = async (choice: DialogChoice) => {
    const dialog = task.dialog;
    if (busyAction || !dialog) return;
    setBusyAction("answer");
    try {
      const updated = await answerTask(id, dialogAnswer(dialog, choice));
      setTask(updated);
      toast.success(
        updated.dialog && updated.dialog.id !== dialog.id
          ? t("taskDetail.toast.answeredMore", { choice: describeChoice(dialog, choice) })
          : t("taskDetail.toast.answered", { choice: describeChoice(dialog, choice) }),
      );
      refreshConversation();
    } catch (actionError) {
      if (errorCode(actionError) === "dialog_changed") {
        toast.error(t("taskDetail.toast.dialogChanged"));
        refresh();
      } else {
        toast.error(errorMessage(actionError));
        refresh();
      }
    } finally {
      setBusyAction(null);
    }
  };

  const handleRawKeys = async (keys: string[]) => {
    if (busyAction) return;
    setBusyAction("keys");
    try {
      const updated = await sendTaskKeys(id, keys);
      setTask(updated);
      toast.success(t("taskDetail.toast.keysSent", { keys: keys.join(" ") }));
      refreshConversation();
    } catch (actionError) {
      toast.error(errorMessage(actionError));
    } finally {
      setBusyAction(null);
    }
  };

  // Saves the agent's screen as a file for a bug report about a dialog
  // Platform could not read. The server masks the project's secrets and
  // records the capture on the timeline.
  const handleCapture = async () => {
    try {
      const capture = await captureScreen(id);
      const stamp = capture.captured_at.replace(/[:.]/g, "-");
      const url = URL.createObjectURL(
        new Blob([JSON.stringify(capture, null, 2) + "\n"], { type: "application/json" }),
      );
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = `platform-screen-${capture.agent_kind}-${stamp}.json`;
      anchor.rel = "noopener";
      anchor.click();
      window.setTimeout(() => URL.revokeObjectURL(url), 1000);
      toast.success(t("taskDetail.toast.screenCaptured"));
    } catch (captureError) {
      toast.error(errorMessage(captureError));
    }
  };

  const handleSend = async (
    text: string,
    artifactIds: string[],
    imageIds: string[],
  ): Promise<boolean> => {
    try {
      const updated = await sendTaskMessage(id, text, artifactIds, imageIds);
      setTask(updated);
      toast.success(t("taskDetail.toast.messageSent"));
      refreshConversation();
      return true;
    } catch (actionError) {
      toast.error(errorMessage(actionError));
      return false;
    }
  };

  return {
    runTaskAction,
    confirmStartAnyway,
    confirmForceDone,
    handleAnswer,
    handleRawKeys,
    handleCapture,
    handleSend,
  };
}

/** What happens once the handback dialog sent the outcomes, or made them a follow-up. */
export function handbackHandlers({
  id,
  handback,
  setHandback,
  setTask,
  refresh,
  openFollowup,
  followup,
  navigate,
}: {
  id: string;
  /** The subtasks whose outcome the dialog previews, and the task they go to. */
  handback: { parentId: string; subtaskIds: string[] } | null;
  setHandback: (handback: null) => void;
  setTask: (task: Task) => void;
  refresh: () => void;
  openFollowup: (prompt?: string) => void;
  followup: FollowupDialogState;
  navigate: (to: string) => void;
}) {
  const onHandbackSent = (result: HandbackResult) => {
    const target = handback;
    setHandback(null);
    const count = target?.subtaskIds.length ?? 1;
    const done = result.marked_done?.length ?? 0;
    toast.success(
      t("taskDetail.toast.handbackSent", {
        count,
        target: target?.parentId === id ? "self" : "parent",
        done,
      }),
    );
    for (const message of Object.values(result.done_errors ?? {})) toast.error(message);
    if (target?.parentId === id) setTask(result.parent);
    else void refresh();
  };
  const onHandbackFollowup = (text: string, refs: ArtifactRef[], parentStatus: string) => {
    const target = handback;
    setHandback(null);
    if (!target) return;
    if (target.parentId === id) {
      openFollowup(text);
      followup.setRefs(refs.slice(0, 8));
      followup.setWait(parentStatus === "done");
      return;
    }
    stashHandbackFollowup({ task: target.parentId, prompt: text, refs, parentStatus });
    navigate(`/tasks/${encodeURIComponent(target.parentId)}`);
  };
  return { onHandbackSent, onHandbackFollowup };
}
