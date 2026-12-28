import { useRoleRestriction } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import { useId, useState, type ReactNode } from "react";
import {
  checkFailing,
  checkPending,
  errorMessage,
  setTaskRubricCheck,
  type CheckRun,
  type Task,
} from "../lib/api";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import { formatRelative, statusLabel } from "../lib/format";
import { CheckLamp, checkStatusValues } from "./ChecksPanel";
import { ConfirmDialog } from "./ConfirmDialog";
import { Icon } from "./Icon";

/** The latest result of the check bound to a criterion, if any. */
function boundCheck(task: Task, position: number): { id: string; run?: CheckRun } | null {
  const id = task.rubric_check_ids?.[position];
  if (!id) return null;
  return { id, run: task.checks?.find((run) => run.check_id === id) };
}

/** "2 of 4 signed off" for a task's definition of done. */
export function rubricProgress(task: Task): { signed: number; total: number; open: number } {
  const total = task.rubric?.length ?? 0;
  const passed = new Set(
    (task.rubric_checks ?? [])
      .filter((check) => check.state === "pass")
      .map((check) => check.position),
  );
  const signed = (task.rubric ?? []).filter((_criterion, index) => passed.has(index)).length;
  return { signed, total, open: total - signed };
}

/**
 * The review checklist. Criteria come from the task's snapshot; each tick is a
 * human verdict stored on the task, never inferred from the agent's own report.
 *
 * panel: the first plate of the task rail (wide windows) or the Details tab.
 * bar: a one-line toggle above the composer (narrow windows), collapsed until
 * the human opens it.
 */
export function RubricReview({
  task,
  onUpdated,
  variant = "panel",
}: {
  task: Task;
  onUpdated: (task: Task) => void;
  variant?: "panel" | "bar";
}): ReactNode {
  const restriction = useRoleRestriction("operator");
  const [busy, setBusy] = useState<number | null>(null);
  const [open, setOpen] = useState(false);
  // Ticking a criterion whose bound check is failing or unfinished asks first.
  const [confirm, setConfirm] = useState<{ position: number; run: CheckRun } | null>(null);
  const bodyId = useId();
  const titleId = useId();
  const criteria = task.rubric ?? [];
  if (!criteria.length) return null;

  const checks = task.rubric_checks ?? [];
  const passed = new Set(
    checks.filter((check) => check.state === "pass").map((check) => check.position),
  );
  const closed = task.status === "done" || task.status === "failed";
  const reviewable =
    task.status === "review" ||
    task.status === "waiting" ||
    task.status === "needs_input" ||
    task.status === "stopped";
  const locked = Boolean(restriction) || closed || !reviewable;
  const { signed, total } = rubricProgress(task);
  const progress = t("rubricReview.progress", { signed, total });

  const toggle = async (position: number, confirmed = false) => {
    if (busy !== null || locked) return;
    const next = passed.has(position) ? "open" : "pass";
    const bound = boundCheck(task, position);
    if (
      next === "pass" &&
      !confirmed &&
      bound?.run &&
      (checkFailing(bound.run.status) || checkPending(bound.run.status))
    ) {
      setConfirm({ position, run: bound.run });
      return;
    }
    setConfirm(null);
    setBusy(position);
    try {
      const updated = await setTaskRubricCheck(task.id, { position, state: next });
      onUpdated(updated);
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
    }
  };

  const list = (
    <ul className="rubric__list">
      {criteria.map((criterion, position) => {
        const check = checks.find((candidate) => candidate.position === position);
        const isPassed = passed.has(position);
        const bound = boundCheck(task, position);
        return (
          <li className="rubric__item" key={position} data-passed={isPassed}>
            <PlainButton
              className="rubric__check"
              role="checkbox"
              aria-checked={isPassed}
              aria-label={criterion}
              isDisabled={locked || busy !== null}
              tooltip={restriction}
              data-passed={isPassed}
              onClick={() => void toggle(position)}
            >
              <span className="rubric__box" aria-hidden="true">
                {isPassed ? <Icon name="check" size={12} /> : null}
              </span>
              <span className="rubric__criterion">{criterion}</span>
            </PlainButton>
            {check?.note ? (
              <span className="rubric__note">{check.note}</span>
            ) : check?.updated_at ? (
              <span className="rubric__note">{formatRelative(check.updated_at, Date.now())}</span>
            ) : null}
            {bound ? (
              <span
                className="rubric__bound"
                data-failing={bound.run && checkFailing(bound.run.status) ? "true" : undefined}
              >
                {bound.run ? (
                  <>
                    <CheckLamp status={bound.run.status} />
                    {t("rubricReview.bound.run", {
                      name: bound.run.name,
                      ...checkStatusValues(bound.run),
                    })}
                  </>
                ) : (
                  t("rubricReview.bound.notRun")
                )}
              </span>
            ) : null}
          </li>
        );
      })}
    </ul>
  );

  const hint = closed ? (
    <p className="rubric__hint">
      {t("rubricReview.hint.closed", { status: task.status, statusText: statusLabel(task.status) })}
    </p>
  ) : !reviewable ? (
    <p className="rubric__hint">{t("rubricReview.hint.locked")}</p>
  ) : signed < total ? (
    <p className="rubric__hint">
      {t("rubricReview.hint.open")}
    </p>
  ) : (
    <p className="rubric__hint rubric__hint--ready">
      {t("rubricReview.hint.ready")}
    </p>
  );

  const confirmDialog = (
    <ConfirmDialog
      open={confirm !== null}
      title={
        confirm && checkPending(confirm.run.status)
          ? t("rubricReview.confirm.pending", { name: confirm.run.name })
          : t("rubricReview.confirm.failing", { name: confirm?.run.name ?? "" })
      }
      confirmLabel={t("rubricReview.confirm.signOff")}
      busyLabel={t("rubricReview.confirm.signingOff")}
      busy={busy !== null}
      onClose={() => setConfirm(null)}
      onConfirm={() => {
        if (confirm) void toggle(confirm.position, true);
      }}
    >
      <p className="confirm-note">
        {confirm ? (
          t("rubricReview.confirm.note", {
            criterion: criteria[confirm.position],
            name: confirm.run.name,
            ...checkStatusValues(confirm.run),
          })
        ) : null}
      </p>
    </ConfirmDialog>
  );

  if (variant === "bar") {
    return (
      <section className="rubric rubric--bar" data-open={open} aria-label={t("rubricReview.title")}>
        <PlainButton
          className="rubric__toggle"
          aria-expanded={open}
          aria-controls={bodyId}
          onClick={() => setOpen((current) => !current)}
        >
          <Icon name="checklist" size={14} className="rubric__toggle-icon" />
          <span className="rubric__toggle-label">{t("rubricReview.title")}</span>
          <span className="rubric__count" data-complete={signed === total || undefined}>
            {progress}
          </span>
          <Icon name="chevron-down" size={13} className="rubric__chevron" />
        </PlainButton>
        <div className="rubric__body" id={bodyId} hidden={!open}>
          {list}
          {hint}
        </div>
        {confirmDialog}
      </section>
    );
  }

  return (
    <section className="rail-panel rubric rubric--panel" aria-labelledby={titleId}>
      <h2 className="rail-panel__title" id={titleId}>
        {t("rubricReview.title")}
      </h2>
      <p className="rubric__count" data-complete={signed === total || undefined}>
        {progress}
      </p>
      {list}
      {hint}
      {confirmDialog}
    </section>
  );
}
