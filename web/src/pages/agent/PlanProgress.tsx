import { useEffect, useId, useRef, useState, type ReactNode, type RefObject } from "react";
import { Button } from "@astryxdesign/core/Button";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { IssueLamp } from "../../components/IssueMarks";
import { t } from "../../i18n";
import { planProgress } from "../../lib/agentPlans";
import { ApiError, setThreadPlanStarts, type AgentPlan, type PlanIssue, type PlanWait } from "../../lib/api";
import { formatList } from "../../lib/format";
import { issueStatusLabel } from "../../lib/issues";
import { SettledAction } from "./AgentActions";
import { WorkIssueLink } from "./ProposalDrafts";

/*
 * An approved plan: its issues as they are in Work now, what each waits for
 * when their work starts by itself, and the switch for that. The reasons are
 * the server's (model.PlanWait…, PlanHold…).
 */

/** Why an item does not start yet. */
function waitText({ why, issues = [], text = "" }: PlanWait): string {
  const names = { issues: formatList(issues.map(({ identifier, title }) => identifier || t("agentPlan.quoted", { title }))), count: issues.length };
  switch (why) {
    case "blocked":
      return t("agentPlan.wait.blocked", names);
    case "issue_open":
      return t("agentPlan.wait.issueOpen", names);
    case "unmerged":
      return t("agentPlan.wait.unmerged", names);
    case "uncommitted":
      return t("agentPlan.wait.uncommitted", names);
    case "unknown":
      return t("agentPlan.wait.unknown", names);
    case "cancelled":
      return t("agentPlan.wait.cancelled", names);
    case "gone":
      return t("agentPlan.wait.gone", names);
    case "parked":
      return t("agentPlan.wait.parked");
    case "task":
      return t("agentPlan.wait.task");
    case "many_tasks":
      return t("agentPlan.wait.room");
    case "tasks_today":
      return t("agentPlan.wait.tasksToday");
    case "spent_today":
      return t("agentPlan.wait.spentToday");
    case "usage":
      return t("agentPlan.wait.usage", { text });
    case "failed":
      return t("agentPlan.wait.failed", { text });
    default:
      return text || t("agentPlan.wait.other");
  }
}

/** The waits that only the person can end. */
const NEEDS_PERSON: readonly string[] = ["cancelled", "gone", "issue_open", "parked", "task", "uncommitted", "failed"];

/** Why nothing of the plan starts. */
function holdText({ why, text }: PlanWait): string {
  switch (why) {
    case "paused":
      return t("agentPlan.hold.paused");
    case "agent_paused":
      return t("agentPlan.hold.agentPaused");
    case "thread":
      return t("agentPlan.hold.thread");
    case "account":
      return t("agentPlan.hold.account");
    case "agent":
      return t("agentPlan.hold.agent");
    case "project":
      return t("agentPlan.hold.project");
    case "link":
      return t("agentPlan.hold.link");
    case "level":
      return t("agentPlan.hold.level");
    case "archived":
      return t("agentPlan.hold.archived");
    case "module":
      return t("agentPlan.hold.module");
    case "parent":
      return t("agentPlan.hold.parent");
    default:
      return text || t("agentPlan.wait.other");
  }
}

/** A title that takes the focus when the button that led to it is gone. */
export function useTakesFocus(on: boolean): RefObject<HTMLHeadingElement | null> {
  const title = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (on && (!document.activeElement || document.activeElement === document.body)) title.current?.focus();
  }, []); // only as it appears
  return title;
}

export function CreatedPlan({ threadId, plan, writable, rejectOnly, onPlan, onChanged, approved }: {
  threadId: string;
  plan: AgentPlan;
  writable: boolean;
  rejectOnly: boolean;
  onPlan: (plan: AgentPlan) => void;
  onChanged: () => void;
  approved: boolean;
}): ReactNode {
  const titleId = useId();
  const title = useTakesFocus(approved);
  const { parent, items, project } = plan;
  return (
    <section className="agent-file agent-plan" aria-labelledby={titleId}>
      <div className="agent-action__head">
        <h3 className="agent-file__title" id={titleId} tabIndex={-1} ref={title}>{t("agentPlan.title")}</h3>
        <span className="agent-action__project">
          <Icon name="folder" size={12} />
          <span>{project?.name}</span>
        </span>
        <span className="agent-filed__state">{t("agentPlan.progress", planProgress(plan))}</span>
      </div>
      <IssueLine issue={parent} project={project?.id ?? ""} />
      <ol className="agent-plan__items">
        {items.map((item, index) => (
          <li key={item.id} className="agent-plan__item">
            <IssueLine issue={item} project={project?.id ?? ""} number={index + 1} />
            {item.wait || item.start ? (
              <div className="agent-plan__more">
                {item.wait ? (
                  <p className="agent-filed__item">
                    {NEEDS_PERSON.includes(item.wait.why)
                      ? <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
                      : <Icon name="clock" size={12} />}
                    <span className="agent-action__line">{waitText(item.wait)}</span>
                  </p>
                ) : null}
                {/* One that failed is told by the wait, with what can be done. */}
                {item.start && !(item.start.state === "failed" && item.wait) ? (
                  <SettledAction threadId={threadId} action={item.start} writable={writable} onChanged={onChanged} />
                ) : null}
              </div>
            ) : null}
          </li>
        ))}
      </ol>
      <Starts threadId={threadId} plan={plan} stoppable={writable} startable={writable && !rejectOnly} onPlan={onPlan} onChanged={onChanged} />
    </section>
  );
}

/** An issue of the plan as it is now, or that it is no longer there. */
function IssueLine({ issue: { title, issue }, project, number }: { issue: PlanIssue; project: string; number?: number }): ReactNode {
  return (
    <p className="agent-filed__item" data-state={issue ? issue.status : "deleted"}>
      {number ? <span className="agent-plan__number">{number}</span> : null}
      {issue ? (
        <>
          <IssueLamp status={issue.status} />
          <span className="agent-filed__main">
            <WorkIssueLink projectId={project} issue={issue} className="agent-filed__link">
              <span className="agent-filed__id">{issue.identifier}</span>
              <span className="agent-filed__name">{issue.title}</span>
            </WorkIssueLink>
          </span>
          <span className="agent-filed__state">{issueStatusLabel(issue.status)}</span>
        </>
      ) : (
        <>
          <span className="lamp" data-status="stopped" aria-hidden="true" />
          <span className="agent-filed__main"><span className="agent-filed__name">{title}</span></span>
          <span className="agent-filed__state">{t("agentPlan.issueGone")}</span>
        </>
      )}
    </p>
  );
}

/** Whether the work starts by itself, what keeps it from that, and the switch. */
function Starts({ threadId, plan: { id, starts, hold, items, at_once: atOnce = 0 }, stoppable, startable, onPlan, onChanged }: {
  threadId: string;
  plan: AgentPlan;
  stoppable: boolean;
  startable: boolean;
  onPlan: (plan: AgentPlan) => void;
  onChanged: () => void;
}): ReactNode {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const failed = items.some(({ wait }) => wait?.why === "failed");
  // The button that was pressed makes place for the other one, which takes the focus.
  const buttons = useRef<HTMLDivElement>(null);
  const pressed = useRef(false);
  useEffect(() => {
    if (busy || !pressed.current) return;
    pressed.current = false;
    if (!document.activeElement || document.activeElement === document.body) buttons.current?.querySelector("button")?.focus();
  });
  const turn = async (on: boolean) => {
    if (busy) return;
    pressed.current = true;
    setBusy(true);
    setError(null);
    try {
      onPlan(await setThreadPlanStarts(threadId, id, on));
    } catch (failure) {
      if (failure instanceof ApiError && failure.status === 409) onChanged();
      setError(failure);
    }
    setBusy(false);
  };
  if (starts === "done") return <p className="agent-file__hint">{t("agentPlan.starts.done")}</p>;
  const limit = atOnce ? t("agentPlan.starts.limit", { count: atOnce }) : t("agentPlan.start.none");
  const state = starts === "on"
    ? hold ? holdText(hold) : `${t("agentPlan.starts.on")} ${limit}`
    : starts === "stopped" ? t("agentPlan.starts.stopped") : t("agentPlan.starts.off");
  const again = starts === "on" && (failed || hold?.why === "level");
  return (
    <div className="agent-plan__starts">
      <p className="agent-file__hint" role="status">{state}</p>
      <div className="agent-file__buttons" ref={buttons}>
        {starts === "on" ? (
          <>
            {again && startable ? <Button label={failed ? t("agentPlan.starts.again") : t("agentPlan.starts.goOn")} size="sm" variant="secondary" isLoading={busy} onClick={() => void turn(true)} /> : null}
            {stoppable ? <Button label={t("agentPlan.starts.stop")} size="sm" variant="secondary" isDisabled={busy && again} isLoading={busy && !again} onClick={() => void turn(false)} /> : null}
          </>
        ) : startable ? (
          <Button label={starts === "stopped" ? t("agentPlan.starts.goOn") : t("agentPlan.starts.start")} size="sm" variant="secondary" isLoading={busy} onClick={() => void turn(true)} />
        ) : null}
      </div>
      {starts !== "on" && startable ? <p className="agent-file__hint">{t("agentPlan.starts.means")} {limit}</p> : null}
      {error ? <p className="agent-action__error" role="alert"><ErrorText error={error} /></p> : null}
    </div>
  );
}
