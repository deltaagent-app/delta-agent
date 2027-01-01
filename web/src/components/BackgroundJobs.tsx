import type { ReactNode } from "react";
import type { BackgroundJob, TaskStatus } from "../lib/api";
import { t } from "../i18n";
import { backgroundKindLabel, formatDateTime, formatRelative } from "../lib/format";
import { usePhone } from "../hooks/usePhone";
import { ClockText } from "./Ago";
import { Icon } from "./Icon";

/**
 * The work an agent left running: background shells, monitors and async
 * subagents, read from its native transcript. It sits above the composer
 * while the run has any. On a waiting task it is the reason the task is not
 * in review; closing the task (Stop or Mark done) ends this work with the
 * agent. On a phone it starts as its one head line, so the conversation keeps
 * the screen.
 */
export function BackgroundJobs({
  jobs,
  status,
}: {
  jobs: BackgroundJob[] | undefined;
  status: TaskStatus;
}): ReactNode {
  const phone = usePhone();
  if (!jobs?.length) return null;
  const waiting = status === "waiting";
  const count = jobs.length;
  return (
    <details className="background-jobs" open={!phone} data-waiting={waiting ? "true" : undefined}>
      <summary className="background-jobs__head">
        <span
          className="lamp background-jobs__lamp"
          data-status="waiting"
          data-lit="true"
          aria-hidden="true"
        />
        <span className="background-jobs__title">
          {waiting
            ? t("backgroundJobs.title.waiting", { count })
            : t("backgroundJobs.title.running", { count })}
        </span>
        <span className="background-jobs__hint">
          {waiting ? t("backgroundJobs.hint.waiting") : t("backgroundJobs.hint.running")}
        </span>
        <Icon name="chevron-down" size={14} className="background-jobs__chevron" />
      </summary>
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
    </details>
  );
}
