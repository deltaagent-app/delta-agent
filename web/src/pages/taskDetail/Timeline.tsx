import { memo, type ReactNode } from "react";
import type { Message, Runner, Task } from "../../lib/api";
import {
  formatDateTime,
  formatNumber,
  formatResetTime,
  oneLine,
  queueHoldReason,
  withQueueHoldPlace,
} from "../../lib/format";
import { Ago } from "../../components/Ago";
import { failureCode, statusMentions, statusText } from "../../components/MessageBlock";
import { runnerLabel } from "../../components/RunnerField";
import { t } from "../../i18n";
import { chosenModel } from "./ChoiceRow";

type TimelineTone =
  | "created"
  | "queued"
  | "run"
  | "status"
  | "error"
  | "held"
  | "done"
  | "failed"
  | "stopped";

export interface TimelineEntry {
  label: string;
  at: string;
  tone: TimelineTone;
}

/** Each timeline event is a lamp on the run's track. */
const TIMELINE_LAMP: Record<TimelineTone, { status?: string; lit?: boolean; hollow?: boolean }> = {
  created: { status: "queued", hollow: true },
  queued: { status: "queued", hollow: true },
  run: { status: "running", lit: true },
  status: {},
  error: { status: "failed", lit: true },
  held: { status: "needs_input", lit: true },
  done: { status: "done", hollow: true },
  failed: { status: "failed", lit: true },
  stopped: { status: "stopped" },
};

export function timelineFor(
  task: Task,
  messages: Message[],
  /** The runners, to name the one a task runs or is held on. */
  runners: Runner[] | null = null,
): TimelineEntry[] {
  // A failed task's reason lives in the conversation notice; the timeline
  // carries the status only.
  const failedCode = task.status === "failed" ? failureCode(task.error) : "";
  const entries: TimelineEntry[] = [
    { label: t("taskDetail.timeline.created"), at: task.created_at, tone: "created" },
  ];
  if (task.choice) {
    entries.push({
      label: t("taskDetail.timeline.chosen", { chosen: chosenModel(task.choice) }),
      at: task.created_at,
      tone: "created",
    });
  }
  if (task.queue_position) {
    entries.push({
      label: t("taskDetail.timeline.queued", { position: formatNumber(task.queue_position) }),
      at: task.updated_at,
      tone: "queued",
    });
  }
  if (task.status === "queued" && task.queue_hold) {
    const hold = task.queue_hold;
    entries.push({
      label: withQueueHoldPlace(
        t("taskDetail.timeline.held", {
          reason: queueHoldReason(hold),
          time: formatResetTime(hold.resets_at),
        }),
        hold,
        hold.runner ? runnerLabel(runners, hold.runner) : undefined,
      ),
      at: hold.since,
      tone: "queued",
    });
  }
  // The queue placed a pooled task on a runner of its pool (the server's
  // runner.placed event) just before its first run started.
  if (task.runner_pool && task.runner_id && task.run?.attempt === 1) {
    entries.push({
      label: t("taskDetail.timeline.placed", { name: runnerLabel(runners, task.runner_id) }),
      at: task.run.started_at,
      tone: "queued",
    });
  }
  if (task.run) {
    entries.push({
      label: t("taskDetail.timeline.runStarted", { attempt: formatNumber(task.run.attempt) }),
      at: task.run.started_at,
      tone: "run",
    });
  }

  for (const message of messages) {
    if (message.kind === "error" && !failedCode) {
      entries.push({ label: oneLine(message.content, 78), at: message.created_at, tone: "error" });
    } else if (message.kind === "status" && !statusMentions(message, failedCode)) {
      // A status line Platform wrote is worded in the panel's language.
      entries.push({ label: oneLine(statusText(message), 78), at: message.created_at, tone: "status" });
    }
  }

  if (task.status === "needs_input") {
    entries.push({ label: t("taskDetail.timeline.needsInput"), at: task.updated_at, tone: "held" });
  }

  if (task.finished_at) {
    entries.push({
      label:
        task.status === "done"
          ? t("taskDetail.timeline.done")
          : task.status === "failed"
            ? t("taskDetail.timeline.failed")
            : t("taskDetail.timeline.stopped"),
      at: task.finished_at,
      tone: task.status === "done" ? "done" : task.status === "failed" ? "failed" : "stopped",
    });
  }

  const seen = new Set<string>();
  return entries
    .filter((entry) => {
      const key = `${entry.at}-${entry.label}`;
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    })
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at))
    .slice(-8);
}

/** The last steps of the task; each time reads the clock on its own. */
export const TimelinePanel = memo(function TimelinePanel({
  timeline,
}: {
  timeline: TimelineEntry[];
}): ReactNode {
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">{t("taskDetail.timeline.title")}</h2>
      {timeline.length ? (
        <ol className="timeline">
          {timeline.map((entry, index) => {
            const lamp = TIMELINE_LAMP[entry.tone];
            const current =
              entry.tone === "held" && index === timeline.length - 1;
            return (
              <li className="timeline__item" key={`${entry.at}-${index}`} data-tone={entry.tone}>
                <span
                  className="lamp timeline__dot"
                  data-status={lamp.status}
                  data-lit={lamp.lit ? "true" : undefined}
                  data-hollow={lamp.hollow ? "true" : undefined}
                  data-flash={current ? "true" : undefined}
                  aria-hidden="true"
                />
                <span className="timeline__label" title={entry.label}>
                  {entry.label}
                </span>
                <time
                  className="timeline__time"
                  dateTime={entry.at}
                  title={formatDateTime(entry.at)}
                >
                  <Ago iso={entry.at} />
                </time>
              </li>
            );
          })}
        </ol>
      ) : (
        <p className="rail-panel__empty">{t("taskDetail.timeline.empty")}</p>
      )}
    </section>
  );
});
