import { memo, type ReactNode } from "react";
import type { BakeOffContenderStatus, BakeOffProgress } from "../lib/api";
import { bakeOffHref, bakeOffLamp, bakeOffProgressLine, contenderLabel } from "../lib/bakeOffs";
import { formatDateTime, formatRelative, shortPath, statusLabel } from "../lib/format";
import { Link } from "../lib/router";
import { subtaskLampLit } from "../lib/subtasks";
import { t } from "../i18n";
import { ClockText } from "./Ago";

/*
 * A bake-off outside its comparison page: one row with its state
 * and every contender's lamp, linking to the comparison. The Bake-offs page,
 * the dashboard and Waiting on me share it; the rail has its own short form.
 */

/** A contender's lamp. A deleted one is dark. */
function ContenderLamp({ contender, className }: { contender: BakeOffContenderStatus; className: string }): ReactNode {
  const status = contender.status ?? "stopped";
  return (
    <span
      className={`lamp ${className}`}
      data-status={status}
      data-lit={subtaskLampLit(status)}
      data-hollow={status === "queued" || status === "done"}
      aria-hidden="true"
    />
  );
}

/** One small lamp per contender, in the bake-off's order. Decorative. */
export function ContenderLamps({ contenders }: { contenders: BakeOffContenderStatus[] }): ReactNode {
  return (
    <span className="subtask-lamps" aria-hidden="true">
      {contenders.map((contender) => (
        <ContenderLamp key={contender.task_id} contender={contender} className="subtask-lamps__lamp" />
      ))}
    </span>
  );
}

export interface BakeOffRowData extends BakeOffProgress {
  id: string;
  title: string;
  repo_path: string;
  created_at: string;
  /** Only the Bake-offs page shows the brief. */
  prompt?: string;
  kept_task_id?: string;
  decision?: { decided_at?: string };
  updated_at?: string;
}

export const BakeOffRow = memo(function BakeOffRow({
  bakeOff,
  chip,
  projectName,
  dashboardNav = false,
}: {
  bakeOff: BakeOffRowData;
  /** Beside the state, such as why it waits on the person. */
  chip?: ReactNode;
  /** Shown instead of the repository's path. */
  projectName?: string;
  /** Part of the dashboard's J/K order. */
  dashboardNav?: boolean;
}): ReactNode {
  const lamp = bakeOffLamp(bakeOff.state);
  const brief = bakeOff.prompt?.replace(/\s+/g, " ").trim();
  const decided = bakeOff.state === "kept" || bakeOff.state === "closed";
  const at = decided ? (bakeOff.decision?.decided_at ?? bakeOff.updated_at ?? bakeOff.created_at) : bakeOff.created_at;
  return (
    <Link
      to={bakeOffHref(bakeOff.id)}
      className="run bake-off-run"
      data-status={lamp.status}
      data-dashboard-nav={dashboardNav ? "" : undefined}
    >
      <span
        className="lamp run__lamp"
        data-status={lamp.status}
        data-lit={lamp.lit}
        data-hollow={lamp.hollow}
        aria-hidden="true"
      />
      <span className="run__body">
        <span className="run__title">{bakeOff.title}</span>
        <span className="run__latest bake-off-run__state">
          <span className="bake-off-run__progress">{bakeOffProgressLine(bakeOff)}</span>
          {chip}
        </span>
        {brief ? (
          <span className="run__snippet" title={bakeOff.prompt}>
            {brief}
          </span>
        ) : null}
        <span className="bake-off-run__contenders">
          {bakeOff.contenders.map((contender) => {
            const kept = contender.task_id === bakeOff.kept_task_id;
            return (
              <span key={contender.task_id} className="bake-off-run__contender" data-kept={kept || undefined}>
                <ContenderLamp contender={contender} className="bake-off-run__lamp" />
                <span className="bake-off-run__name">{contenderLabel(contender)}</span>
                {contender.deleted ? null : (
                  <span className="bake-off-run__status">
                    {kept ? t("bakeOffs.contender.kept") : statusLabel(contender.status ?? "")}
                  </span>
                )}
              </span>
            );
          })}
        </span>
      </span>
      <span className="run__time">
        <span className="run__when" title={formatDateTime(at)}>
          <ClockText text={(now) => t("bakeOffs.row.when", { state: bakeOff.state, when: formatRelative(at, now) })} />
        </span>
        <span className={projectName ? "run__repo" : "run__repo mono"} title={bakeOff.repo_path}>
          {projectName ?? shortPath(bakeOff.repo_path)}
        </span>
      </span>
    </Link>
  );
});
