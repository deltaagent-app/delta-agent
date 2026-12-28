import type { ReactNode } from "react";
import type { QueueHold } from "../lib/api";
import {
  formatResetTime,
  queueHoldDetail,
  queueHoldLabel,
  withQueueHoldPlace,
} from "../lib/format";
import { useClock } from "../hooks/useClock";
import { t } from "../i18n";
import { Icon } from "./Icon";
import { runnerLabel, useRunners } from "./RunnerField";

type HoldChipProps = {
  hold: QueueHold;
  compact?: boolean;
};

/**
 * A queued task the queue holds back. A hold on a remote runner names the
 * runner, or every runner of the task's pool. Its text reads the shared
 * clock (a passed reset, a reset no longer today) and renders only when
 * that text changes.
 */
export function QueueHoldChip(props: HoldChipProps): ReactNode {
  // Only a hold that names a runner needs the runners' names.
  return props.hold.runner ? <RunnerHoldChip {...props} /> : <HoldChip {...props} />;
}

function RunnerHoldChip(props: HoldChipProps): ReactNode {
  const runners = useRunners();
  return <HoldChip {...props} runnerName={runnerLabel(runners, props.hold.runner ?? "")} />;
}

function HoldChip({
  hold,
  compact = false,
  runnerName,
}: HoldChipProps & { runnerName?: string }): ReactNode {
  const label = useClock((now) => withQueueHoldPlace(queueHoldLabel(hold, now), hold, runnerName));
  const resetTime = useClock((now) => (hold.resets_at ? formatResetTime(hold.resets_at, now) : ""));
  const short = hold.reason === "usage_exhausted"
    ? (resetTime ? t("queueHoldChip.reset", { time: resetTime }) : t("queueHoldChip.outOfUsage"))
    : label;
  return (
    <span className="hold-chip" title={queueHoldDetail(hold, runnerName)} aria-label={label}>
      <Icon name="clock" size={12} />
      <span className="hold-chip__label">{compact ? short : label}</span>
    </span>
  );
}
