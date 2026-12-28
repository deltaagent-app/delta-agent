import type { ReactNode } from "react";
import type { Task } from "../../lib/api";
import { isOpenSubtask } from "../../lib/subtasks";
import { nextDoneStep, type DoneStep } from "../../lib/taskDone";
import { checksNeedingAttention } from "../../components/ChecksPanel";
import { rubricProgress } from "../../components/RubricReview";
import { BackgroundDoneDialog, ChecksDoneDialog, ForceDoneDialog, SubtasksDoneDialog } from "./ConfirmDialogs";

const openSubtasks = (task: Task) => (task.subtasks ?? []).filter((sub) => isOpenSubtask(sub.status));

/** What marking the task done asks next, once `after` was confirmed; null when nothing is left to ask. */
export function askBeforeDone(task: Task, after?: DoneStep): DoneStep | null {
  return nextDoneStep(
    {
      background: task.background?.length ?? 0,
      subtasks: openSubtasks(task).length,
      rubric: rubricProgress(task).open,
      checks: checksNeedingAttention(task).length,
    },
    after,
  );
}

/** The question Mark done is at, for the task's page and its card in an Agent chat. */
export function MarkDoneDialogs({ task, step, onStep, busy, onDone, onForceDone }: {
  task: Task;
  /** The question shown; null while there is none. */
  step: DoneStep | null;
  onStep: (step: DoneStep | null) => void;
  busy: boolean;
  onDone: () => void;
  /** Marks it done with criteria open; closes the question itself once that worked. */
  onForceDone: () => void;
}): ReactNode {
  const dismiss = () => onStep(null);
  const confirm = () => {
    const next = askBeforeDone(task, step ?? undefined);
    onStep(next);
    if (!next) onDone();
  };
  const shared = { open: true, busy, onDismiss: dismiss, onConfirm: confirm };
  switch (step) {
    case "background":
      return <BackgroundDoneDialog {...shared} jobs={task.background ?? []} />;
    case "subtasks":
      return <SubtasksDoneDialog {...shared} openSubtasks={openSubtasks(task)} />;
    case "rubric": {
      const { signed, total } = rubricProgress(task);
      return (
        <ForceDoneDialog
          {...shared}
          onConfirm={onForceDone}
          task={task}
          rubricSigned={signed}
          rubricTotal={total}
          checkAttention={checksNeedingAttention(task)}
        />
      );
    }
    case "checks":
      return <ChecksDoneDialog {...shared} checkAttention={checksNeedingAttention(task)} />;
    default:
      return null;
  }
}
