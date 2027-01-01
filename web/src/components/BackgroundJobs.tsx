import type { ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import type { BackgroundJob, TaskStatus } from "../lib/api";
import { t } from "../i18n";
import { backgroundKindLabel, formatDateTime, formatNumber, formatRelative } from "../lib/format";
import { ClockText } from "./Ago";
import { Dialog } from "./Dialog";

function jobsTitle(count: number, status: TaskStatus): string {
  return status === "waiting"
    ? t("backgroundJobs.title.waiting", { count })
    : t("backgroundJobs.title.running", { count });
}

function jobsHint(status: TaskStatus): string {
  return status === "waiting" ? t("backgroundJobs.hint.waiting") : t("backgroundJobs.hint.running");
}

function JobList({ jobs }: { jobs: BackgroundJob[] }): ReactNode {
  return (
    <ul className="background-jobs__list" aria-label={t("backgroundJobs.list.label")}>
      {jobs.map((job) => (
        <li key={`${job.kind}:${job.id}`} className="background-jobs__item">
          <div className="background-jobs__meta">
            <span className="background-jobs__kind">{backgroundKindLabel(job.kind)}</span>
            {job.description ? (
              <span className="background-jobs__desc">{job.description}</span>
            ) : null}
            <span className="background-jobs__since" title={formatDateTime(job.started_at)}>
              <ClockText
                text={(now) => t("backgroundJobs.since", { when: formatRelative(job.started_at, now) })}
              />
            </span>
            <span className="background-jobs__id mono" title={t("backgroundJobs.id.title")}>
              {job.id}
            </span>
          </div>
          {job.command ? (
            <pre className="background-jobs__command mono" aria-label={t("backgroundJobs.command.label")}>
              {job.command}
            </pre>
          ) : job.kind === "agent" || (job.kind === "monitor" && job.description) ? null : (
            <p className="background-jobs__nocmd">{t("backgroundJobs.noCommand")}</p>
          )}
        </li>
      ))}
    </ul>
  );
}

/**
 * Background work in a phone's task bar: a lit lamp and how many jobs run. A
 * tap opens BackgroundJobsDialog.
 */
export function BackgroundJobsButton({
  count,
  status,
  onOpen,
}: {
  count: number;
  status: TaskStatus;
  onOpen: () => void;
}): ReactNode {
  return (
    <Button
      label={jobsTitle(count, status)}
      variant="ghost"
      className="plain-button tabbar__item"
      aria-haspopup="dialog"
      onClick={onOpen}
    >
      <span className="tabbar__icon task-tabbar__jobs">
        <span className="lamp" data-status="waiting" data-lit="true" aria-hidden="true" />
        <span>{formatNumber(count)}</span>
      </span>
      <span className="tabbar__label">{t("backgroundJobs.button")}</span>
    </Button>
  );
}

/** What runs in the background, over the page. */
export function BackgroundJobsDialog({
  jobs,
  status,
  onClose,
}: {
  jobs: BackgroundJob[];
  status: TaskStatus;
  onClose: () => void;
}): ReactNode {
  return (
    <Dialog open title={jobsTitle(jobs.length, status)} description={jobsHint(status)} purpose="info" onClose={onClose}>
      <JobList jobs={jobs} />
    </Dialog>
  );
}

/**
 * The work an agent left running: background shells, monitors and async
 * subagents, read from its native transcript. It sits above the composer
 * while the run has any. On a waiting task it is the reason the task is not
 * in review; closing the task (Stop or Mark done) ends this work with the
 * agent. A phone has BackgroundJobsButton in the task's bar instead.
 */
export function BackgroundJobs({
  jobs,
  status,
}: {
  jobs: BackgroundJob[] | undefined;
  status: TaskStatus;
}): ReactNode {
  if (!jobs?.length) return null;
  const waiting = status === "waiting";
  return (
    <details className="background-jobs" open data-waiting={waiting ? "true" : undefined}>
      <summary className="background-jobs__head">
        <span
          className="lamp background-jobs__lamp"
          data-status="waiting"
          data-lit="true"
          aria-hidden="true"
        />
        <span className="background-jobs__title">
          {jobsTitle(jobs.length, status)}
        </span>
        <span className="background-jobs__hint">
          {jobsHint(status)}
        </span>
      </summary>
      <JobList jobs={jobs} />
    </details>
  );
}
