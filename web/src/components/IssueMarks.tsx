import type { ReactNode } from "react";
import type { IssuePriority, IssueStatus, PersonRef } from "../lib/api";
import { t } from "../i18n";
import { formatList, formatNumber } from "../lib/format";
import { assigneeLabel, isMyAssignee, issueStatusLabel, priorityLabel } from "../lib/issues";
import { useViewer } from "../lib/viewer";

/**
 * The issue workflow on lamps. Triage waits on you (steady yellow, it is a
 * proposal, not a held agent), backlog and deferred are unlit, todo is a hollow grey
 * signal, in progress is green, in review lunar, done a hollow green and
 * cancelled unlit with muted lettering.
 */
export function IssueLamp({
  status,
  className,
}: {
  status: IssueStatus;
  className?: string;
}): ReactNode {
  const lit = status === "triage" || status === "in_progress" || status === "in_review";
  const hollow = status === "todo" || status === "done";
  return (
    <span
      className={`lamp issue-lamp ${className ?? ""}`}
      data-issue={status}
      data-lit={lit}
      data-hollow={hollow}
      aria-hidden="true"
    />
  );
}

export function IssueStatusPill({
  status,
  className,
}: {
  status: IssueStatus;
  className?: string;
}): ReactNode {
  return (
    <span className={`issue-status ${className ?? ""}`} data-issue={status}>
      <IssueLamp status={status} />
      <span className="issue-status__label">{issueStatusLabel(status)}</span>
    </span>
  );
}

/**
 * Where an issue came from, when that is an Agent chat: a neutral word,
 * since colour means state. The private conversation is never linked.
 */
export function IssueOrigin({ source, className }: { source: string; className?: string }): ReactNode {
  if (source !== "agent_thread") return null;
  return (
    <span className={`issue-origin ${className ?? ""}`} title={t("issues.origin.agentThread.title")}>
      {t("issues.origin.agentThread")}
    </span>
  );
}

/**
 * Priority is a mark in lettering colour, never a lamp colour: a filled box
 * with "!" for urgent, three to one bars for high to low, a dash for none.
 */
export function PriorityMark({
  priority,
  withLabel = false,
  className,
}: {
  priority: IssuePriority;
  withLabel?: boolean;
  className?: string;
}): ReactNode {
  const label = priorityLabel(priority);
  const bars = priority === 2 ? 3 : priority === 3 ? 2 : priority === 4 ? 1 : 0;
  return (
    <span
      className={`priority-mark ${className ?? ""}`}
      data-priority={priority}
      title={label}
    >
      <svg
        className="priority-mark__glyph"
        width="14"
        height="14"
        viewBox="0 0 14 14"
        aria-hidden="true"
        focusable="false"
      >
        {priority === 1 ? (
          <path
            fill="currentColor"
            fillRule="evenodd"
            d="M2.5 1h9A1.5 1.5 0 0 1 13 2.5v9a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 1 11.5v-9A1.5 1.5 0 0 1 2.5 1ZM6.2 3.4h1.6v4.8H6.2ZM6.2 9.4h1.6V11H6.2Z"
          />
        ) : priority === 0 ? (
          <rect x="2.5" y="6.25" width="9" height="1.5" rx="0.75" fill="currentColor" opacity="0.7" />
        ) : (
          [0, 1, 2].map((index) => (
            <rect
              key={index}
              x={1.5 + index * 4}
              y={9 - index * 3}
              width="3"
              height={4 + index * 3}
              rx="0.8"
              fill="currentColor"
              opacity={index < bars ? 1 : 0.22}
            />
          ))
        )}
      </svg>
      {withLabel ? (
        <span className="priority-mark__label">{label}</span>
      ) : (
        <span className="sr-only">{t("issueMarks.priority.sr", { priority: label })}</span>
      )}
    </span>
  );
}

/** Plain text tags with a seam border: labels carry no colour. */
export function IssueLabels({
  labels,
  max,
  className,
}: {
  labels: string[];
  max?: number;
  className?: string;
}): ReactNode {
  if (!labels.length) return null;
  const shown = max && labels.length > max ? labels.slice(0, max) : labels;
  const rest = labels.length - shown.length;
  return (
    <span className={`issue-labels ${className ?? ""}`}>
      {shown.map((label) => (
        <span className="issue-label" key={label}>
          {label}
        </span>
      ))}
      {rest > 0 ? (
        <span className="issue-label issue-label--more" title={formatList(labels.slice(shown.length))}>
          +{formatNumber(rest)}
        </span>
      ) : null}
    </span>
  );
}

/** First letters of a person's name, for their assignee mark: "AL". */
function initials(name: string): string {
  const words = name.trim().split(/\s+/).filter(Boolean);
  const letters = words.length > 1 ? [words[0], words[words.length - 1]] : words;
  return letters.map((word) => Array.from(word)[0] ?? "").join("").toUpperCase();
}

/**
 * "You" for the reader, a person's initials, or a hollow ring for nobody. A person is a user account; "You" is the
 * signed-in person's own account, or "me" without accounts.
 */
export function AssigneeMark({
  assignee,
  person,
  withName = false,
  className,
}: {
  assignee: string;
  /** The account a user assignee names. */
  person?: PersonRef;
  withName?: boolean;
  className?: string;
}): ReactNode {
  const viewerId = useViewer().user?.id;
  const name = assigneeLabel(assignee, person, viewerId);
  const mine = isMyAssignee(assignee, viewerId);
  const someone = Boolean(assignee) && !mine;
  const kind = !assignee ? "none" : mine ? "me" : "person";
  return (
    <span className={`assignee-mark ${className ?? ""}`} data-assignee={kind} title={name}>
      {mine ? (
        <span className="assignee-mark__you" aria-hidden="true">
          {t("issueMarks.assignee.you")}
        </span>
      ) : someone ? (
        <span className="assignee-mark__you assignee-mark__person" aria-hidden="true">
          {initials(name)}
        </span>
      ) : (
        <span className="assignee-mark__none" aria-hidden="true" />
      )}
      {withName ? (
        <span className="assignee-mark__name">{name}</span>
      ) : (
        <span className="sr-only">{t("issueMarks.assignee.sr", { name })}</span>
      )}
    </span>
  );
}

/** Sub-issue progress: "2/5", with a tiny track. */
export function SubIssueProgress({
  total,
  closed,
}: {
  total: number;
  closed: number;
}): ReactNode {
  if (!total) return null;
  const progress = t("issueMarks.subProgress", { closed, total });
  return (
    <span
      className="sub-progress tabular"
      title={progress}
      aria-label={progress}
    >
      <span className="sub-progress__track" aria-hidden="true">
        <span
          className="sub-progress__fill"
          style={{ width: `${Math.round((closed / total) * 100)}%` }}
        />
      </span>
      {closed}/{total}
    </span>
  );
}

/** "Blocked" when an open issue still waits on another. */
export function BlockedMarker({ count }: { count?: number }): ReactNode {
  if (!count) return null;
  return (
    <span
      className="blocked-marker"
      title={t("issueMarks.blocked.title", { count })}
    >
      <svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true" focusable="false">
        <circle cx="6" cy="6" r="4.6" fill="none" stroke="currentColor" strokeWidth="1.4" />
        <path d="M2.8 9.2 9.2 2.8" stroke="currentColor" strokeWidth="1.4" />
      </svg>
      {t("issueMarks.blocked.label")}
    </span>
  );
}
