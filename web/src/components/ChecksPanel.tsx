import { useRoleRestriction } from "../lib/viewer";
import { useId, useState, type ReactNode } from "react";
import {
  checkFailing,
  checkPending,
  errorMessage,
  runTaskChecks,
  type CheckRun,
  type CheckRunStatus,
  type Task,
  type TaskStatus,
} from "../lib/api";
import { toast } from "../hooks/useToasts";
import { formatNumber, formatList, formatRelative } from "../lib/format";
import { t, tRich } from "../i18n";
import { Icon } from "./Icon";
import { Link } from "../lib/router";
import { useModules } from "../lib/modules";
import type { ReviewRoute } from "./TaskChanges";
import { Button } from "@astryxdesign/core/Button";

/** Statuses in which the server runs a task's checks on request. */
const RUNNABLE: TaskStatus[] = ["review", "waiting", "stopped", "failed"];

/** The longest output tail "Send failure to agent" puts in the message. */
const SEND_TAIL_CHARS = 6_000;

/**
 * The lamp for a check result, in the task-state aspects: queued hollow grey,
 * running lit green, passed hollow green (finished and clear, like done),
 * failing lit red, cancelled unlit.
 */
export function CheckLamp({ status }: { status: CheckRunStatus }): ReactNode {
  const aspect =
    status === "queued"
      ? { status: "queued", hollow: true }
      : status === "running"
        ? { status: "running", lit: true }
        : status === "passed"
          ? { status: "done", hollow: true }
          : checkFailing(status)
            ? { status: "failed", lit: true }
            : { status: undefined };
  return (
    <span
      className="lamp check-lamp"
      data-status={aspect.status}
      data-lit={aspect.lit ? "true" : undefined}
      data-hollow={aspect.hollow ? "true" : undefined}
      aria-hidden="true"
    />
  );
}

/**
 * A check run's status for a message that words it inside a sentence: a
 * keyword its select branches on, the exit code, and the label for any other
 * value (see rubricReview.confirm.note).
 */
export function checkStatusValues(run: CheckRun): { check: string; code: number | string; checkText: string } {
  const check =
    run.status === "failed" && run.exit_code !== undefined
      ? "failedExit"
      : run.status === "error" && run.reason === "interrupted"
        ? "interrupted"
        : run.status;
  return { check, code: run.exit_code ?? "", checkText: checkStatusLabel(run) };
}

export function checkStatusLabel(run: CheckRun): string {
  switch (run.status) {
    case "queued":
      return t("checksPanel.status.queued");
    case "running":
      return t("checksPanel.status.running");
    case "passed":
      return t("checksPanel.status.passed");
    case "failed":
      return run.exit_code !== undefined
        ? t("checksPanel.status.failedExit", { code: run.exit_code })
        : t("checksPanel.status.failed");
    case "timeout":
      return t("checksPanel.status.timeout");
    case "error":
      return run.reason === "interrupted"
        ? t("checksPanel.status.interrupted")
        : t("checksPanel.status.error");
    case "cancelled":
      return t("checksPanel.status.cancelled");
  }
}

export function formatCheckDuration(ms: number | undefined): string {
  if (ms === undefined) return "";
  if (ms < 1_000) return t("checksPanel.duration.ms", { value: formatNumber(ms) });
  if (ms < 60_000) {
    const digits = ms < 10_000 ? 1 : 0;
    return t("checksPanel.duration.s", {
      value: formatNumber(ms / 1_000, { minimumFractionDigits: digits, maximumFractionDigits: digits }),
    });
  }
  const minutes = Math.floor(ms / 60_000);
  const seconds = Math.round((ms % 60_000) / 1_000);
  return seconds
    ? t("checksPanel.duration.ms2", { minutes: formatNumber(minutes), seconds: formatNumber(seconds) })
    : t("checksPanel.duration.m", { minutes: formatNumber(minutes) });
}

/** Checks a human should look at before marking done: failing or not finished. */
export function checksNeedingAttention(task: Task): CheckRun[] {
  return (task.checks ?? []).filter(
    (run) => checkFailing(run.status) || checkPending(run.status),
  );
}

/** One sentence for a done confirmation: "lint failed; verify is running". */
export function describeCheckAttention(runs: CheckRun[]): string {
  return formatList(
    runs.map((run) => {
      const name = run.name;
      if (checkPending(run.status)) {
        return run.status === "queued"
          ? t("checksPanel.attention.queued", { name })
          : t("checksPanel.attention.running", { name });
      }
      return run.status === "timeout"
        ? t("checksPanel.attention.timeout", { name })
        : run.status === "error"
          ? t("checksPanel.attention.error", { name })
          : t("checksPanel.attention.failed", { name });
    }),
    { type: "unit", style: "long" },
  );
}

/** The message "Send failure to agent" composes: name, command and output tail. */
export function checkFailureMessage(run: CheckRun): string {
  let tail = (run.output ?? "").trimEnd();
  let cut = Boolean(run.output_truncated);
  if (tail.length > SEND_TAIL_CHARS) {
    tail = tail.slice(tail.length - SEND_TAIL_CHARS);
    const newline = tail.indexOf("\n");
    if (newline >= 0 && newline < 200) tail = tail.slice(newline + 1);
    cut = true;
  }
  // A fence longer than any backtick run in the output keeps it intact.
  const longest = Math.max(2, ...[...tail.matchAll(/`+/g)].map((match) => match[0].length));
  const fence = "`".repeat(longest + 1);
  const outcome =
    run.status === "timeout"
      ? `timed out${run.reason ? ` (${run.reason})` : ""}`
      : run.status === "error"
        ? `could not run${run.reason ? ` (${run.reason})` : ""}`
        : `failed${run.exit_code !== undefined ? ` with exit code ${run.exit_code}` : ""}`;
  const lines = [
    `The project check "${run.name}" ${outcome}.`,
    "",
    "Command:",
    fence + "sh",
    run.command,
    fence,
  ];
  if (run.dir) lines.push("", `Working directory: ${run.dir}`);
  lines.push(
    "",
    tail
      ? cut
        ? "Last lines of its output:"
        : "Its output:"
      : "It printed nothing.",
  );
  if (tail) lines.push(fence, tail, fence);
  lines.push("", "Please fix what makes it fail. It runs again when your turn settles.");
  return lines.join("\n");
}

function CheckRow({
  run,
  runnable,
  busy,
  sendRoute,
  onRun,
}: {
  run: CheckRun;
  runnable: boolean;
  busy: boolean;
  sendRoute: ReviewRoute;
  onRun: (checkId: string) => void;
}): ReactNode {
  const restriction = useRoleRestriction("operator");
  const [open, setOpen] = useState(false);
  const [sending, setSending] = useState(false);
  const outputId = useId();
  const pending = checkPending(run.status);
  const failing = checkFailing(run.status);
  const duration = formatCheckDuration(run.duration_ms);
  const when = run.finished_at ?? run.started_at ?? run.created_at;
  const hasDetail = Boolean(run.output || run.reason);

  const send = async () => {
    if (sending) return;
    const text = checkFailureMessage(run);
    if (sendRoute.mode === "followup") {
      sendRoute.followup(text);
      return;
    }
    setSending(true);
    try {
      await sendRoute.send(text);
    } finally {
      setSending(false);
    }
  };

  return (
    <li className="check-result" data-status={run.status}>
      <div className="check-result__head">
        <CheckLamp status={run.status} />
        <span className="check-result__name">{run.name}</span>
        <span className="check-result__state" data-failing={failing || undefined}>
          {duration && !pending
            ? t("checksPanel.stateWithDuration", { state: checkStatusLabel(run), duration })
            : checkStatusLabel(run)}
        </span>
      </div>
      <div className="check-result__meta">
        <code className="check-result__command" title={run.command}>
          {run.command}
        </code>
        <span className="check-result__when">
          {t("checksPanel.when", {
            source: run.source === "manual" ? "manual" : "review",
            when: formatRelative(when, Date.now()),
          })}
        </span>
      </div>
      <div className="check-result__actions">
        {hasDetail ? (
          <Button
            label={open ? t("checksPanel.output.hide") : t("checksPanel.output.show")}
            variant="ghost"
            size="sm"
            icon={<Icon name={open ? "chevron-up" : "chevron-down"} size={12} />}
            aria-expanded={open}
            aria-controls={outputId}
            onClick={() => setOpen((value) => !value)}
          />
        ) : null}
        <Button
          label={t("checksPanel.runAgain")}
          variant="ghost"
          size="sm"
          icon={<Icon name="retry" size={12} />}
          tooltip={
            restriction ?? (pending
              ? t("checksPanel.runAgain.pending")
              : runnable
                ? t("checksPanel.runAgain.tooltip", { name: run.name })
                : t("checksPanel.runAgain.notYet"))
          }
          isDisabled={Boolean(restriction) || !runnable || busy || pending}
          onClick={() => onRun(run.check_id)}
        />
        {failing ? (
          <Button
            label={sending ? t("common.sending") : t("checksPanel.send")}
            variant="ghost"
            size="sm"
            icon={<Icon name="send" size={12} />}
            tooltip={
              restriction ?? (sendRoute.mode === "blocked"
                ? sendRoute.reason
                : sendRoute.mode === "followup"
                  ? t("checksPanel.send.followup")
                  : t("checksPanel.send.tooltip"))
            }
            isDisabled={Boolean(restriction) || sendRoute.mode === "blocked" || sending}
            onClick={() => void send()}
          />
        ) : null}
      </div>
      {hasDetail ? (
        <div className="check-result__output" id={outputId} hidden={!open}>
          {run.reason && run.status !== "failed" ? (
            <p className="check-result__reason">{run.reason}</p>
          ) : null}
          {run.output ? (
            <>
              {run.output_truncated ? (
                <p className="check-result__reason">{t("checksPanel.output.truncated")}</p>
              ) : null}
              <pre className="check-result__pre" tabIndex={0} aria-label={t("checksPanel.output.aria", { name: run.name })}>
                {run.output}
              </pre>
            </>
          ) : null}
        </div>
      ) : null}
    </li>
  );
}

/**
 * Project checks for a task: the latest result of each, beside the rubric.
 * A check informs the review and never decides it: it does not move the task,
 * tick a criterion or mark anything done.
 */
export function ChecksPanel({
  task,
  onUpdated,
  sendRoute,
}: {
  task: Task;
  onUpdated: (task: Task) => void;
  sendRoute: ReviewRoute;
}): ReactNode {
  const restriction = useRoleRestriction("operator");
  const [busy, setBusy] = useState(false);
  const titleId = useId();
  const runs = task.checks ?? [];
  const defined = task.checks_defined ?? 0;
  const modules = useModules();
  if (!runs.length && !defined) {
    // A project without checks says so once its turn is up for review, the
    // moment a check would have reported; checks live in the Library.
    if (task.status !== "review" || !modules.on("library")) return null;
    return (
      <section className="rail-panel checks-panel" aria-labelledby={titleId}>
        <h2 className="rail-panel__title" id={titleId}>
          {t("checksPanel.title")}
        </h2>
        <p className="rail-panel__empty">
          {tRich("checksPanel.none", {
            command: <code>make verify</code>,
            link: (chunks) => <Link to="/library?tab=rubrics">{chunks}</Link>,
          })}
        </p>
      </section>
    );
  }

  const runnable = RUNNABLE.includes(task.status);
  const pending = runs.some((run) => checkPending(run.status));
  const failing = runs.filter((run) => checkFailing(run.status)).length;
  const passed = runs.filter((run) => run.status === "passed").length;

  const run = async (checkId?: string) => {
    if (busy) return;
    setBusy(true);
    try {
      onUpdated(await runTaskChecks(task.id, checkId));
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const summary = pending
    ? t("checksPanel.summary.running")
    : runs.length
      ? failing && passed
        ? t("checksPanel.summary.both", { failing, passed })
        : failing
          ? t("checksPanel.summary.failing", { failing })
          : passed
            ? t("checksPanel.summary.passed", { passed })
            : t("checksPanel.summary.noResult")
      : t("checksPanel.summary.notRun");

  return (
    <section className="rail-panel checks-panel" aria-labelledby={titleId}>
      <h2 className="rail-panel__title" id={titleId}>
        {t("checksPanel.title")}
      </h2>
      <div className="checks-panel__bar">
        <p className="checks-panel__summary" data-failing={failing ? "true" : undefined} aria-live="polite">
          {summary}
        </p>
        {defined ? (
          <Button
            label={runs.length ? t("checksPanel.runAllAgain") : t("checksPanel.runChecks")}
            size="sm"
            icon={<Icon name="play" size={12} />}
            tooltip={
              restriction ?? (runnable
                ? t("checksPanel.runChecks.tooltip")
                : t("checksPanel.runAgain.notYet"))
            }
            isDisabled={Boolean(restriction) || !runnable || busy || pending}
            onClick={() => void run()}
          />
        ) : null}
      </div>
      {runs.length ? (
        <ul className="checks-panel__list">
          {runs.map((entry) => (
            <CheckRow
              key={entry.check_id}
              run={entry}
              runnable={runnable}
              busy={busy}
              sendRoute={sendRoute}
              onRun={(checkId) => void run(checkId)}
            />
          ))}
        </ul>
      ) : (
        <p className="rail-panel__empty">
          {runnable ? t("checksPanel.empty.runnable") : t("checksPanel.empty.later")}
        </p>
      )}
    </section>
  );
}
