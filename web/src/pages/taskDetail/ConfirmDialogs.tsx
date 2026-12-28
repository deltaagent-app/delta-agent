import { useState, type ReactNode } from "react";
import {
  deleteTask,
  errorMessage,
  type BackgroundJob,
  type CheckRun,
  type SubtaskSummary,
  type Task,
} from "../../lib/api";
import { toast } from "../../hooks/useToasts";
import { useNavigate } from "../../lib/router";
import { backgroundKindLabel, formatNumber, oneLine, shortId, statusLabel } from "../../lib/format";
import { t } from "../../i18n";
import { CheckLamp, checkStatusLabel } from "../../components/ChecksPanel";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { Dialog } from "../../components/Dialog";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";

/*
 * The questions Start and Mark done ask before they go ahead, and Delete's.
 * Each closes on its own button (onDismiss) or, unless busy, on escape.
 */

/** Starting a task whose account is out of plan usage. */
export function StartAnywayDialog({
  explanation,
  busy,
  onDismiss,
  onStart,
}: {
  /** Why the account is out of usage; null while the dialog is closed. */
  explanation: string | null;
  busy: boolean;
  onDismiss: () => void;
  onStart: () => void;
}): ReactNode {
  return (
    <Dialog
      open={explanation !== null}
      onClose={() => {
        if (!busy) onDismiss();
      }}
      title={t("taskDetail.startAnyway.title")}
      width={520}
      footer={
        <>
          <Button
            label={t("taskDetail.confirm.keepWaiting")}
            isDisabled={busy}
            onClick={onDismiss}
            data-autofocus
          />
          <Button
            label={busy ? t("common.starting") : t("taskDetail.startAnyway.confirm")}
            isDisabled={busy}
            onClick={onStart}
          />
        </>
      }
    >
      <VStack gap={3}>
        <p className="confirm-note">{explanation}</p>
        <p className="confirm-note">{t("taskDetail.startAnyway.note")}</p>
      </VStack>
    </Dialog>
  );
}

/** Mark done with definition-of-done criteria still open. */
export function ForceDoneDialog({
  open,
  busy,
  onDismiss,
  onConfirm,
  task,
  rubricSigned,
  rubricTotal,
  checkAttention,
}: {
  open: boolean;
  busy: boolean;
  onDismiss: () => void;
  onConfirm: () => void;
  task: Task;
  rubricSigned: number;
  rubricTotal: number;
  checkAttention: CheckRun[];
}): ReactNode {
  const openCriteria = (task.rubric ?? []).filter(
    (_criterion, position) =>
      !task.rubric_checks?.some((check) => check.position === position && check.state === "pass"),
  );
  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onDismiss();
      }}
      title={t("taskDetail.forceDone.title")}
      width={520}
      footer={
        <>
          <Button
            label={t("taskDetail.confirm.backToReview")}
            isDisabled={busy}
            onClick={onDismiss}
            data-autofocus
          />
          <Button
            label={busy ? t("taskDetail.action.done.busy") : t("taskDetail.confirm.markDoneAnyway")}
            isDisabled={busy}
            onClick={onConfirm}
          />
        </>
      }
    >
      <VStack gap={3}>
        <p className="confirm-note">
          {t("taskDetail.forceDone.note", {
            signed: formatNumber(rubricSigned),
            total: formatNumber(rubricTotal),
          })}
        </p>
        {openCriteria.length ? (
          <ul className="force-done__open" aria-label={t("taskDetail.forceDone.openCriteria")}>
            {openCriteria.map((criterion, index) => (
              <li key={index}>{criterion}</li>
            ))}
          </ul>
        ) : null}
        {checkAttention.length ? (
          <>
            <p className="confirm-note">
              {t("taskDetail.forceDone.checks", { count: checkAttention.length })}
            </p>
            <ul className="force-done__open force-done__checks" aria-label={t("taskDetail.checks.notPassed")}>
              {checkAttention.map((run) => (
                <li key={run.check_id}>
                  <CheckLamp status={run.status} />{" "}
                  {t("taskDetail.checks.item", { name: run.name, status: checkStatusLabel(run) })}
                </li>
              ))}
            </ul>
          </>
        ) : null}
      </VStack>
    </Dialog>
  );
}

/** Mark done while a project check fails or is still running. */
export function ChecksDoneDialog({
  open,
  busy,
  onDismiss,
  onConfirm,
  checkAttention,
}: {
  open: boolean;
  busy: boolean;
  onDismiss: () => void;
  onConfirm: () => void;
  checkAttention: CheckRun[];
}): ReactNode {
  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onDismiss();
      }}
      title={
        checkAttention.some((run) => run.status === "queued" || run.status === "running")
          ? t("taskDetail.checksDone.titleRunning")
          : t("taskDetail.checksDone.titleFailing")
      }
      width={520}
      footer={
        <>
          <Button
            label={t("taskDetail.confirm.backToReview")}
            isDisabled={busy}
            onClick={onDismiss}
            data-autofocus
          />
          <Button
            label={t("taskDetail.confirm.markDoneAnyway")}
            isDisabled={busy}
            onClick={onConfirm}
          />
        </>
      }
    >
      <VStack gap={3}>
        <p className="confirm-note">{t("taskDetail.checksDone.note")}</p>
        <ul className="force-done__open force-done__checks" aria-label={t("taskDetail.checks.notPassed")}>
          {checkAttention.map((run) => (
            <li key={run.check_id}>
              <CheckLamp status={run.status} />{" "}
                  {t("taskDetail.checks.item", { name: run.name, status: checkStatusLabel(run) })}
            </li>
          ))}
        </ul>
      </VStack>
    </Dialog>
  );
}

/** Mark done while background shells, monitors or agents still run. */
export function BackgroundDoneDialog({
  open,
  busy,
  onDismiss,
  onConfirm,
  jobs,
}: {
  open: boolean;
  busy: boolean;
  onDismiss: () => void;
  onConfirm: () => void;
  jobs: BackgroundJob[];
}): ReactNode {
  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onDismiss();
      }}
      title={t("taskDetail.backgroundDone.title")}
      width={560}
      footer={
        <>
          <Button
            label={t("taskDetail.backgroundDone.keep")}
            isDisabled={busy}
            onClick={onDismiss}
            data-autofocus
          />
          <Button
            label={t("taskDetail.backgroundDone.confirm")}
            isDisabled={busy}
            onClick={onConfirm}
          />
        </>
      }
    >
      <VStack gap={3}>
        <p className="confirm-note">{t("taskDetail.backgroundDone.note", { count: jobs.length })}</p>
        <ul
          className="force-done__open background-done__list"
          aria-label={t("taskDetail.backgroundDone.jobs")}
        >
          {jobs.map((job) => (
            <li key={`${job.kind}:${job.id}`}>
              <span className="background-jobs__kind">{backgroundKindLabel(job.kind)}</span>{" "}
              {job.command ? (
                <code className="mono">{oneLine(job.command, 120)}</code>
              ) : (
                job.description || job.id
              )}
            </li>
          ))}
        </ul>
      </VStack>
    </Dialog>
  );
}

/** Mark done while a subtask it delegated is still open. */
export function SubtasksDoneDialog({
  open,
  busy,
  onDismiss,
  onConfirm,
  openSubtasks,
}: {
  open: boolean;
  busy: boolean;
  onDismiss: () => void;
  onConfirm: () => void;
  openSubtasks: SubtaskSummary[];
}): ReactNode {
  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onDismiss();
      }}
      title={t("taskDetail.subtasksDone.title", { count: openSubtasks.length })}
      width={560}
      footer={
        <>
          <Button
            label={t("taskDetail.confirm.keepWaiting")}
            isDisabled={busy}
            onClick={onDismiss}
            data-autofocus
          />
          <Button
            label={t("taskDetail.confirm.markDoneAnyway")}
            isDisabled={busy}
            onClick={onConfirm}
          />
        </>
      }
    >
      <VStack gap={3}>
        <p className="confirm-note">
          {t("taskDetail.subtasksDone.note", { count: openSubtasks.length })}
        </p>
        <ul className="force-done__open" aria-label={t("taskDetail.subtasksDone.list")}>
          {openSubtasks.map((sub) => (
            <li key={sub.id}>
              {sub.title} · {statusLabel(sub.status)}
            </li>
          ))}
        </ul>
      </VStack>
    </Dialog>
  );
}

/** The delete confirmation's own state. */
export function useDeleteTaskDialog() {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  /** Opens the dialog with no error from an earlier try. */
  const ask = () => {
    setError(null);
    setOpen(true);
  };
  return { open, setOpen, busy, setBusy, error, setError, ask };
}

export type DeleteTaskDialogState = ReturnType<typeof useDeleteTaskDialog>;

/** Delete a queued or finished task; its artifacts stay. */
export function DeleteTaskDialog({
  state,
  task,
}: {
  state: DeleteTaskDialogState;
  task: Task;
}): ReactNode {
  const navigate = useNavigate();
  const { open, setOpen, busy, setBusy, error, setError } = state;

  const confirmDeleteTask = async () => {
    setBusy(true);
    setError(null);
    try {
      await deleteTask(task.id);
      setOpen(false);
      toast.success(t("taskDetail.delete.deleted", { id: shortId(task.id) }));
      navigate("/tasks");
    } catch (deleteFailure) {
      setError(errorMessage(deleteFailure));
    } finally {
      setBusy(false);
    }
  };

  return (
    <ConfirmDialog
      open={open}
      title={t("taskDetail.delete.title", { id: shortId(task.id) })}
      description={t("taskDetail.delete.description", { title: task.title })}
      confirmLabel={t("taskDetail.menu.delete")}
      busyLabel={t("common.deleting")}
      tone="danger"
      busy={busy}
      error={error}
      onConfirm={() => void confirmDeleteTask()}
      onClose={() => {
        if (!busy) setOpen(false);
      }}
    >
      <dl className="confirm-facts">
        <div>
          <dt>{t("taskDetail.delete.removed")}</dt>
          <dd>
            {task.status === "queued"
              ? t("taskDetail.delete.removedQueued")
              : t("taskDetail.delete.removedRun")}
          </dd>
        </div>
        <div>
          <dt>{t("taskDetail.delete.kept")}</dt>
          <dd>
            {t("taskDetail.delete.keptValue", {
              issue: task.issue?.identifier ?? "",
              hasIssue: task.issue ? "yes" : "no",
              branch: task.run?.branch ?? "",
              hasBranch: task.run?.branch ? "yes" : "no",
            })}
          </dd>
        </div>
      </dl>
    </ConfirmDialog>
  );
}
