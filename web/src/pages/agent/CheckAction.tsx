import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { formatDurationSeconds } from "../../lib/format";
import { Becomes, Row, type ActionWords } from "./IssueChange";

/*
 * What an agent wants a project to check: a new or changed check, and a
 * rubric (internal/orchestrator/thread_check_actions.go). A check is a command
 * that Delta Agent runs, so its card shows that command whole, and the one it
 * replaces. input.shown is the server's: accepting makes exactly its `after`.
 * Running the checks of a task is in TaskAction.tsx.
 */

interface CheckFacts {
  name: string;
  command: string;
  timeout_seconds: number;
  enabled: boolean;
  run_on_review: boolean;
}

interface Criterion {
  text: string;
  /** The check that gives evidence for it. */
  check_id?: string;
  check?: string;
}

interface RubricFacts {
  name: string;
  description?: string;
  criteria?: Criterion[];
  archived?: boolean;
}

interface Shown<Facts> {
  /** As it is; absent for a new one. */
  before?: Facts;
  after: Facts;
}

const shownOf = <Facts,>({ input }: AgentAction) => input.shown as Shown<Facts> | undefined;

export const isCheckAction = ({ name }: AgentAction) => name === "propose_check" || name === "save_rubric";

/** Its texts belong to a project that the reader cannot open now. */
export const checkActionHidden = (action: AgentAction) => isCheckAction(action) && !action.project?.name && !action.title;

/** What to call an action on checks and rubrics; undefined for another kind. */
export function checkActionWords(action: AgentAction): ActionWords | undefined {
  if (!isCheckAction(action)) return undefined;
  const { name, title } = action;
  const change = shownOf(action)?.before ? "change" : "new";
  if (name === "propose_check") {
    return {
      ask: t("agentAction.proposeCheck.ask", { change }),
      accept: t("agentAction.proposeCheck.accept", { change }),
      running: t("agentAction.proposeCheck.running", { title }),
      failed: t("agentAction.proposeCheck.failed", { title }),
      rejected: t("agentAction.proposeCheck.rejected", { title }),
    };
  }
  return {
    ask: t("agentAction.saveRubric.ask", { change }),
    accept: t("agentAction.saveRubric.accept", { change }),
    running: t("agentAction.saveRubric.running", { title }),
    failed: t("agentAction.saveRubric.failed", { title }),
    rejected: t("agentAction.saveRubric.rejected", { title }),
  };
}

/** A command whole and as it is: what someone approves never hides behind a scroll bar. */
function Command({ label, children, old = false }: { label: string; children: string; old?: boolean }): ReactNode {
  return (
    <div className="agent-check__command" data-old={old || undefined}>
      <p className="agent-check__label">{label}</p>
      <pre><code>{children}</code></pre>
    </div>
  );
}

const onOff = (on: boolean) => (on ? t("agentAction.proposeCheck.on") : t("agentAction.proposeCheck.off"));
const runsWhen = (byItself: boolean) => (byItself ? t("agentAction.proposeCheck.onReview") : t("agentAction.proposeCheck.byHand"));

function CheckBody({ action }: { action: AgentAction }): ReactNode {
  const shown = shownOf<CheckFacts>(action);
  if (!shown) return <p className="agent-file__shared-title">{action.title}</p>;
  const { before, after } = shown;
  /** What a field holds now, when that changes. */
  const was = (field: keyof CheckFacts, show: (facts: CheckFacts) => string) => (before && before[field] !== after[field] ? show(before) : undefined);
  const other = before && before.command !== after.command;
  return (
    <>
      <p className="agent-file__shared-title"><Becomes now={was("name", ({ name }) => name)}>{after.name}</Becomes></p>
      {other ? <Command label={t("agentAction.proposeCheck.commandNow")} old>{before.command}</Command> : null}
      <Command label={other ? t("agentAction.proposeCheck.commandNext") : before ? t("agentAction.proposeCheck.commandSame") : t("agentAction.proposeCheck.command")}>{after.command}</Command>
      <dl className="agent-action__input agent-change__fields">
        <Row label={t("agentAction.proposeCheck.runs")}>
          <Becomes now={was("run_on_review", (facts) => runsWhen(facts.run_on_review))}>{runsWhen(after.run_on_review)}</Becomes>
        </Row>
        <Row label={t("agentAction.proposeCheck.limit")}>
          <Becomes now={was("timeout_seconds", (facts) => formatDurationSeconds(facts.timeout_seconds))}>{formatDurationSeconds(after.timeout_seconds)}</Becomes>
        </Row>
        <Row label={t("agentAction.proposeCheck.state")}>
          <Becomes now={was("enabled", (facts) => onOff(facts.enabled))}>{onOff(after.enabled)}</Becomes>
        </Row>
      </dl>
    </>
  );
}

function Criteria({ criteria }: { criteria: readonly Criterion[] }): ReactNode {
  return (
    <ol className="agent-change__subs">
      {criteria.map((criterion, index) => (
        <li key={index}>
          {criterion.text}
          {criterion.check_id ? (
            <p className="agent-action__facts">
              <span>{criterion.check ? t("agentAction.saveRubric.check", { check: criterion.check }) : t("agentAction.saveRubric.checkGone")}</span>
            </p>
          ) : null}
        </li>
      ))}
    </ol>
  );
}

function RubricBody({ action }: { action: AgentAction }): ReactNode {
  const shown = shownOf<RubricFacts>(action);
  if (!shown) return <p className="agent-file__shared-title">{action.title}</p>;
  const { before, after } = shown;
  const { criteria = [] } = after;
  const changed = before && JSON.stringify(before.criteria ?? []) !== JSON.stringify(criteria);
  const description = after.description ?? "";
  const wasDescription = before?.description ?? "";
  return (
    <>
      <p className="agent-file__shared-title"><Becomes now={before && before.name !== after.name ? before.name : undefined}>{after.name}</Becomes></p>
      {description || (before && wasDescription) ? (
        <p className="agent-action__description">
          <Becomes now={before && wasDescription !== description ? wasDescription || t("agentAction.none") : undefined}>{description || t("agentAction.none")}</Becomes>
        </p>
      ) : null}
      {before && Boolean(before.archived) !== Boolean(after.archived) ? (
        <p className="agent-file__hint">{after.archived ? t("agentAction.saveRubric.archives") : t("agentAction.saveRubric.restores")}</p>
      ) : null}
      <p className="agent-change__subs-title">{t("agentAction.saveRubric.criteria")}</p>
      <Criteria criteria={criteria} />
      {changed ? (
        <details className="agent-change__more agent-change__done">
          <summary>{t("agentAction.saveRubric.criteriaNow")}</summary>
          <Criteria criteria={before.criteria ?? []} />
        </details>
      ) : null}
    </>
  );
}

/** Everything the action asks for: accepting covers exactly this. */
export function AskedCheck({ action }: { action: AgentAction }): ReactNode {
  const check = action.name === "propose_check";
  return (
    <div className="agent-file__shared-body">
      {check ? <CheckBody action={action} /> : <RubricBody action={action} />}
      <p className="agent-file__hint">{check ? t("agentAction.proposeCheck.means") : t("agentAction.saveRubric.means")}</p>
    </div>
  );
}

/** An action whose project the reader cannot open now. */
export function HiddenCheck(): ReactNode {
  return (
    <p className="agent-filed__item">
      <span className="lamp" data-status="stopped" aria-hidden="true" />
      <span className="agent-action__line">{t("agentAction.hiddenProject")}</span>
    </p>
  );
}

/** What was added or changed, as one line that opens. */
export function SavedCheck({ action, project }: { action: AgentAction; project: string }): ReactNode {
  const { name, title } = action;
  const change = shownOf(action)?.before ? "change" : "new";
  const check = name === "propose_check";
  return (
    <>
      <p className="agent-filed__item">
        <Icon name={check ? "terminal" : "checklist"} size={12} />
        <span className="agent-action__line">
          {check ? t("agentAction.proposeCheck.done", { change, title, project }) : t("agentAction.saveRubric.done", { change, title, project })}
        </span>
      </p>
      <details className="agent-change__more agent-change__done">
        <summary>{t("agentAction.showChange")}</summary>
        <div className="agent-file__shared-body">{check ? <CheckBody action={action} /> : <RubricBody action={action} />}</div>
      </details>
    </>
  );
}
