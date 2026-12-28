import { useEffect, useState, type ReactNode } from "react";
import {
  getPullRequestStatus,
  type PullRequestReviewer,
  type PullRequestStatus,
  type TaskMerge,
} from "../lib/api";
import { pageHost } from "../lib/agentChat";
import { formatDateTime, formatList, formatNumber } from "../lib/format";
import { providerOfRequestURL, usesForgeAPI } from "../lib/requestProvider";
import { t } from "../i18n";
import { CheckLamp } from "./ChecksPanel";
import { Icon } from "./Icon";

// The compact status of a pull or merge request (state, review, comments,
// CI), shared by the Pull requests page and the task page's PR link.

/**
 * What the human can do about a status the provider's CLI could not read:
 * on the remote runner that read it, or where Platform runs.
 */
export function errorFix(status: PullRequestStatus): string {
  const where = { where: status.runner ? "runner" : "here", runner: status.runner ?? "" };
  switch (status.error_code) {
    case "gh_missing":
      return t("requestSignals.fix.ghMissing", where);
    case "gh_unauthenticated":
      return t("requestSignals.fix.ghUnauthenticated", where);
    case "glab_missing":
      return t("requestSignals.fix.glabMissing", where);
    case "glab_unauthenticated":
      return t("requestSignals.fix.glabUnauthenticated", where);
    case "az_missing":
      return t("requestSignals.fix.azMissing", where);
    case "az_unauthenticated":
      return t("requestSignals.fix.azUnauthenticated", where);
    case "sign_in_no_answer":
      return t("requestSignals.fix.signInNoAnswer", { ...where, host: pageHost(status.url) });
    case "unsupported":
      return t("requestSignals.fix.unsupported");
    default:
      return "";
  }
}

function MergedFlag(): ReactNode {
  return (
    <span className="branch-flag">
      <Icon name="merge" size={12} />
      {t("requestSignals.state.merged")}
    </span>
  );
}

export function StateFlag({
  status,
}: {
  status: PullRequestStatus;
}): ReactNode {
  if (status.state === "merged") return <MergedFlag />;
  if (status.state === "closed") {
    return (
      <span className="branch-flag">
        <Icon name="close" size={12} />
        {t("requestSignals.state.closed")}
      </span>
    );
  }
  return status.draft ? <span className="branch-flag">{t("requestSignals.state.draft")}</span> : null;
}

function reviewerList(
  reviewers: PullRequestReviewer[] | undefined,
  state: PullRequestReviewer["state"],
): string {
  const names = (reviewers ?? [])
    .filter((reviewer) => reviewer.state === state)
    .map((reviewer) => reviewer.name);
  return formatList(names);
}

/** Review, comments and CI side by side, each as a labelled cell. */
export function Signals({ status }: { status: PullRequestStatus }): ReactNode {
  const pending = reviewerList(status.reviewers, "pending");
  const approvedBy = reviewerList(status.reviewers, "approved");
  const changesBy = reviewerList(status.reviewers, "changes_requested");
  const allReviewers = (status.reviewers ?? [])
    .map((reviewer) =>
      t("requestSignals.reviewer", {
        name: reviewer.name,
        state: reviewer.state,
        required: reviewer.required ? "yes" : "no",
      }),
    )
    .join("\n");

  let review: ReactNode;
  switch (status.review) {
    case "approved":
      review = (
        <>
          <Value
            mark={
              <span
                className="lamp"
                data-status="done"
                data-hollow="true"
                aria-hidden="true"
              />
            }
          >
            {t("requestSignals.review.approved")}
          </Value>
          {approvedBy ? (
            <span className="pr-signal__detail">{t("requestSignals.review.by", { names: approvedBy })}</span>
          ) : null}
        </>
      );
      break;
    case "changes_requested":
      review = (
        <>
          <Value
            mark={
              <Icon name="warning" size={13} className="pr-signal__caution" />
            }
          >
            {t("requestSignals.review.changes")}
          </Value>
          {changesBy ? (
            <span className="pr-signal__detail">{t("requestSignals.review.by", { names: changesBy })}</span>
          ) : null}
        </>
      );
      break;
    case "review_required":
      review = (
        <>
          <Value
            mark={
              <span
                className="lamp"
                data-status="queued"
                data-hollow="true"
                aria-hidden="true"
              />
            }
          >
            {t("requestSignals.review.waiting")}
          </Value>
          {pending ? (
            <span className="pr-signal__detail">{t("requestSignals.review.from", { names: pending })}</span>
          ) : null}
        </>
      );
      break;
    default:
      review = (
        <>
          <Value mark={<span className="lamp" aria-hidden="true" />}>
            <span className="pr-signal__muted">{t("requestSignals.review.none")}</span>
          </Value>
        </>
      );
  }

  const ciLabel =
    status.ci === "success"
      ? t("requestSignals.ci.passed")
      : status.ci === "failure"
        ? t("requestSignals.ci.failed")
        : status.ci === "pending"
          ? t("requestSignals.ci.running")
          : t("requestSignals.ci.none");
  const ciLamp =
    status.ci === "success" ? (
      <CheckLamp status="passed" />
    ) : status.ci === "failure" ? (
      <CheckLamp status="failed" />
    ) : status.ci === "pending" ? (
      <CheckLamp status="running" />
    ) : (
      <span className="lamp" aria-hidden="true" />
    );

  return (
    <dl className="pr-signals">
      <div
        className="pr-signal"
        data-signal="review"
        title={allReviewers || undefined}
      >
        <dt>{t("requestSignals.label.review")}</dt>
        <dd>{review}</dd>
      </div>
      <div className="pr-signal" data-signal="comments">
        <dt>{t("requestSignals.label.comments")}</dt>
        <dd>
          <Icon name="comment" size={13} />
          {status.comments ? (
            <span className="tabular">{formatNumber(status.comments)}</span>
          ) : (
            <span className="pr-signal__muted">{t("requestSignals.comments.none")}</span>
          )}
          {status.unresolved ? (
            <span className="pr-signal__flag">
              <Icon name="warning" size={12} className="pr-signal__caution" />
              {t("requestSignals.comments.unresolved", { count: status.unresolved })}
            </span>
          ) : status.comments && status.unresolved === 0 ? (
            <span className="pr-signal__detail">{t("requestSignals.comments.resolved")}</span>
          ) : null}
        </dd>
      </div>
      <div className="pr-signal" data-signal="ci">
        <dt>{t("requestSignals.label.ci")}</dt>
        <dd>
          <Value mark={ciLamp}>
            {status.ci_url ? (
              <a
                className="pr-signal__link"
                href={status.ci_url}
                target="_blank"
                rel="noreferrer noopener"
              >
                {ciLabel}
              </a>
            ) : status.ci === "none" ? (
              <span className="pr-signal__muted">{ciLabel}</span>
            ) : (
              ciLabel
            )}
          </Value>
        </dd>
      </div>
      {status.conflicts ? (
        <div className="pr-signal" data-signal="conflicts">
          <dt>{t("requestSignals.label.merge")}</dt>
          <dd>
            <Value
              mark={
                <Icon name="warning" size={13} className="pr-signal__caution" />
              }
            >
              {status.target_branch
                ? t("requestSignals.conflicts", { target: status.target_branch })
                : t("requestSignals.conflictsTarget")}
            </Value>
          </dd>
        </div>
      ) : status.blocked ? (
        <div className="pr-signal" data-signal="blocked" title={t("requestSignals.blockedHint")}>
          <dt>{t("requestSignals.label.merge")}</dt>
          <dd>
            <Value mark={<Icon name="warning" size={13} className="pr-signal__caution" />}>{t("requestSignals.blocked")}</Value>
          </dd>
        </div>
      ) : null}
    </dl>
  );
}

/** A signal's mark (lamp or caution icon) and label, kept on one line so a
 * narrow cell wraps the label beside its mark, never below it. */
function Value({
  mark,
  children,
}: {
  mark: ReactNode;
  children: ReactNode;
}): ReactNode {
  return (
    <span className="pr-signal__value">
      {mark}
      <span className="pr-signal__label">{children}</span>
    </span>
  );
}

/** The server reuses a status this long; asking sooner never runs the CLI. */
const STATUS_POLL_MS = 2 * 60_000;

/** Every place that shows a request takes what one of them reads, so a card and
 * the bar beside the chat never offer different things for the same one. */
const readers = new Set<(status: PullRequestStatus, project: string | undefined) => void>();

/**
 * What the Git host says of one recorded request, read through the server's
 * status cache (never refresh=1), so a request the Pull requests page just read
 * costs no CLI call. Undefined until a status arrives, once Delta Agent noticed
 * the merge, or when the URL is not one the project recorded (a request found
 * only on the branch).
 */
export function useRequestStatus({ url, project, merge }: {
  url: string | undefined;
  /** The project of its task, where that can be another than the selected one. */
  project?: string;
  /** The merge Delta Agent noticed for the task: it needs no read. */
  merge?: TaskMerge;
}): PullRequestStatus | undefined {
  const noticed = Boolean(url) && merge?.url === url;
  const [status, setStatus] = useState<PullRequestStatus | undefined>(
    undefined,
  );

  useEffect(() => {
    if (!url || noticed || usesForgeAPI(providerOfRequestURL(url))) return;
    const controller = new AbortController();
    setStatus((prev) => (prev?.url === url ? prev : undefined));
    const take = (next: PullRequestStatus, of: string | undefined) => {
      if (next.url === url && of === project) setStatus(next);
    };
    readers.add(take);
    const read = () => {
      if (document.hidden) return;
      getPullRequestStatus(url, false, controller.signal, project)
        .then((next) => {
          if (!controller.signal.aborted) readers.forEach((give) => give(next, project));
        })
        // A request the project did not record, or a failed read, shows no
        // status: the link beside it still works.
        .catch(() => undefined);
    };
    read();
    const timer = window.setInterval(read, STATUS_POLL_MS);
    const onVisible = () => {
      if (!document.hidden) read();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      readers.delete(take);
      controller.abort();
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [url, project, noticed]);

  return !noticed && status?.url === url ? status : undefined;
}

/** The state of one recorded request, read by itself. */
export function RequestStatusStrip({ url, project, merge }: {
  url: string;
  project?: string;
  merge?: TaskMerge;
}): ReactNode {
  const status = useRequestStatus({ url, project, merge });
  return <RequestStatusLine status={status} merge={merge?.url === url ? merge : undefined} />;
}

/** The same from a status that was read already; nothing without one. */
export function RequestStatusLine({ status, merge }: {
  status: PullRequestStatus | undefined;
  /** The merge Delta Agent noticed: it shows without a read. */
  merge?: TaskMerge;
}): ReactNode {
  if (merge) {
    return (
      <div className="request-status" title={formatDateTime(merge.merged_at)}>
        <MergedFlag />
      </div>
    );
  }
  if (!status) return null;
  const checked = status.checked_at
    ? t("requestSignals.checked", { when: formatDateTime(status.checked_at) })
    : undefined;
  if (status.error) {
    const fix = errorFix(status);
    return (
      <p
        className="request-status request-status--error"
        role="status"
        title={status.error}
      >
        <Icon name="warning" size={12} />
        <span>{fix || t("requestSignals.unreadable")}</span>
      </p>
    );
  }
  const closed = status.state === "merged" || status.state === "closed";
  return (
    <div className="request-status" title={checked}>
      {closed || status.draft ? <StateFlag status={status} /> : null}
      {closed ? null : <Signals status={status} />}
    </div>
  );
}
