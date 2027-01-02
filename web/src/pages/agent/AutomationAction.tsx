import type { ReactNode } from "react";
import { permissionModeLabel, usePermissionModes, useProjectSandboxed } from "../../components/PermissionModeField";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { agentLabel, formatDurationSeconds, formatRunTime, formatRunTimeIn, scheduleCadenceLabel, scheduleZoneNote } from "../../lib/format";
import { Link } from "../../lib/router";
import { Becomes, Row, type ActionWords } from "./IssueChange";
import { Difference } from "./LibraryAction";

/*
 * What an agent does with schedules and triggers: create or change one, run,
 * pause and resume it (internal/orchestrator/thread_automation_actions.go).
 * The server wrote down when it runs, what it starts and with which options
 * (`input.shown`): the card shows that, and asks again when it is something
 * else by the time the person accepts.
 */

/** When an automation runs and with which options; what is absent is off or empty. */
export interface AutomationFacts {
  repeats?: "interval" | "calendar";
  interval_minutes?: number;
  times?: string[];
  weekdays?: string[];
  timezone?: string;
  missed_run?: string;
  action?: "task" | "issue";
  skip_while_active?: boolean;
  min_interval_seconds?: number;
  template?: string;
  agent_kind?: string;
  agent_model?: string;
  agent_effort?: string;
  permission_mode?: string;
  worktree?: boolean;
  /** The archived agent whose settings it keeps. */
  keeps?: string;
  /** Where it works, when that is not the project's folder. */
  folder?: string;
}

export interface AutomationShown {
  type: "schedule" | "trigger";
  /** As they are now; absent for a new one. What an edit makes of them is in the input. */
  name?: string;
  prompt?: string;
  paused?: boolean;
  now?: AutomationFacts;
  next: AutomationFacts;
}

const NAMES = ["save_schedule", "save_trigger", "run_automation", "pause_automation", "resume_automation"];

export const isAutomationAction = ({ name }: AgentAction) => NAMES.includes(name);

/** Its texts belong to a project that the reader cannot open now. */
export const automationActionHidden = (action: AgentAction) => isAutomationAction(action) && !action.project?.name;

const shownOf = ({ input }: AgentAction) => input.shown as AutomationShown | undefined;
const text = (value: unknown) => (typeof value === "string" ? value : "");

const typeOf = (action: AgentAction) => shownOf(action)?.type ?? (action.name === "save_trigger" ? "trigger" : "schedule");

const verbOf = ({ name, input }: AgentAction) =>
  name === "run_automation" ? "run" : name === "pause_automation" ? "pause" : name === "resume_automation" ? "resume" : input.id ? "edit" : "create";

/** What to call an action on a schedule or trigger; undefined for another kind. */
export function automationActionWords(action: AgentAction): ActionWords | undefined {
  if (!isAutomationAction(action)) return undefined;
  const values = { type: typeOf(action), verb: verbOf(action) };
  const { title } = action;
  return {
    ask: t("agentAction.automation.ask", values),
    accept: t("agentAction.automation.accept", values),
    running: t("agentAction.automation.running", { ...values, title }),
    failed: t("agentAction.automation.failed", { ...values, title }),
    rejected: t("agentAction.automation.rejected", { ...values, title }),
  };
}

/** In place of a change in a project out of the person's reach. */
export function HiddenAutomation(): ReactNode {
  return (
    <p className="agent-filed__item">
      <span className="lamp" data-status="stopped" aria-hidden="true" />
      <span className="agent-action__line">{t("agentAction.automation.hidden")}</span>
    </p>
  );
}

const yesNo = (value: boolean | undefined) => (value ? t("agentAction.automation.yes") : t("agentAction.automation.no"));

/** When it runs. A calendar always names its zone: the card is what the person agrees to. */
function when(facts: AutomationFacts): string {
  if (!facts.repeats) return t("agentAction.automation.onCall");
  const cadence = scheduleCadenceLabel({ kind: facts.repeats, interval_minutes: facts.interval_minutes ?? 0, times: facts.times, weekdays: facts.weekdays });
  return facts.repeats === "calendar" && facts.timezone ? t("agentAction.automation.inZone", { cadence, zone: facts.timezone }) : cadence;
}

const agentOf = ({ agent_kind = "", agent_model, agent_effort }: AutomationFacts) =>
  agent_kind ? [agentLabel(agent_kind), agent_model, agent_effort].filter(Boolean).join(" · ") : "";

/** The next runs in the reader's zone, and on the schedule's own clock when that is another. */
function NextRuns({ runs, facts }: { runs: readonly string[]; facts: AutomationFacts }): ReactNode {
  const zone = scheduleZoneNote({ kind: facts.repeats, timezone: facts.timezone });
  return (
    <ul className="agent-automation__runs">
      {runs.map((run) => (
        <li key={run}>
          <time dateTime={run}>{formatRunTime(run)}</time>
          {zone ? <span className="agent-automation__zone"> {t("agentAction.automation.runInZone", { time: formatRunTimeIn(run, zone), zone })}</span> : null}
        </li>
      ))}
    </ul>
  );
}

/** Everything the action covers: when, what and with which options. */
function Body({ action }: { action: AgentAction }): ReactNode {
  const { data: modes } = usePermissionModes();
  const sandboxed = useProjectSandboxed(action.project?.id);
  const { input, next_runs: runs = [] } = action;
  const shown = shownOf(action);
  if (!shown) return <p className="agent-file__shared-title">{action.title}</p>;
  const { now, next } = shown;
  const files = next.action === "issue";
  /** One fact, with the value it replaces; left out when it is empty before and after. */
  const row = (label: string, show: (facts: AutomationFacts) => string) => {
    const [before, after] = [now && show(now), show(next)];
    if (!before && !after) return null;
    const none = t("agentAction.none");
    return <Row label={label}>{now && before !== after ? <Becomes now={before || none}>{after || none}</Becomes> : after}</Row>;
  };
  const mode = (value: string | undefined) => (value ? permissionModeLabel(modes, value, sandboxed) : "");
  const prompt = text(input.prompt);
  const renamed = shown.name && shown.name !== action.title;
  return (
    <>
      <p className="agent-file__shared-title">{renamed ? <Becomes now={shown.name}>{action.title}</Becomes> : action.title}</p>
      <dl className="agent-action__input agent-change__fields">
        {row(t("agentAction.automation.when"), when)}
        {runs.length ? <Row label={t("agentAction.automation.nextRuns")}><NextRuns runs={runs} facts={next} /></Row> : null}
        {next.repeats ? row(t("agentAction.automation.missed"), (facts) => (facts.missed_run === "run_once" ? t("agentAction.automation.missed.once") : t("agentAction.automation.missed.skip"))) : null}
        {row(t("agentAction.automation.what"), (facts) => (facts.action === "issue" ? t("agentAction.automation.what.issue") : t("agentAction.automation.what.task")))}
        {row(t("agentAction.automation.template"), (facts) => facts.template ?? "")}
        {row(t("agentAction.automation.agent"), agentOf)}
        {row(t("agentAction.automation.permission"), (facts) => mode(facts.permission_mode))}
        {files ? null : row(t("agentAction.automation.worktree"), (facts) => yesNo(facts.worktree))}
        {row(t("agentAction.automation.folder"), (facts) => facts.folder ?? "")}
        {row(t("agentAction.automation.keeps"), (facts) => facts.keeps ?? "")}
        {next.repeats ? null : row(t("agentAction.automation.skipActive"), (facts) => yesNo(facts.skip_while_active))}
        {next.repeats ? null : row(t("agentAction.automation.minInterval"), (facts) => (facts.min_interval_seconds ? formatDurationSeconds(facts.min_interval_seconds) : ""))}
        {prompt || shown.prompt ? (
          <Row label={t("agentAction.automation.prompt")}>
            {prompt && shown.prompt && prompt !== shown.prompt ? <Difference before={shown.prompt} after={prompt} /> : <div className="agent-automation__prompt">{prompt || shown.prompt}</div>}
          </Row>
        ) : null}
      </dl>
    </>
  );
}

/** What accepting means, besides what the fields say. */
function means(action: AgentAction): string[] {
  const shown = shownOf(action);
  const type = typeOf(action);
  const verb = verbOf(action);
  const lines: string[] = [];
  if (verb === "create" || verb === "resume") lines.push(t("agentAction.automation.means", { type }));
  if (verb === "edit") lines.push(shown?.paused ? t("agentAction.automation.staysPaused") : t("agentAction.automation.means", { type }));
  if (type === "trigger" && verb === "create") lines.push(t("agentAction.automation.secret"));
  return lines;
}

/** Everything the action does: accepting covers exactly this. */
export function AskedAutomation({ action }: { action: AgentAction }): ReactNode {
  return (
    <div className="agent-file__shared-body">
      <Body action={action} />
      {means(action).map((line) => <p key={line} className="agent-file__hint agent-request__means">{line}</p>)}
    </div>
  );
}

/** A change that is done, as one line that opens, with the way to where the person manages it. */
export function MadeAutomation({ action, project }: { action: AgentAction; project: string }): ReactNode {
  const verb = verbOf(action);
  const type = typeOf(action);
  return (
    <>
      <p className="agent-filed__item">
        <span className="lamp" data-status={verb === "pause" ? "stopped" : "done"} aria-hidden="true" />
        <span className="agent-action__line">
          {t("agentAction.automation.done", { type, verb, title: action.title, project })}{" "}
          {type === "trigger" && verb === "create" ? `${t("agentAction.automation.secret")} ` : ""}
          <Link to="/automations">{t("agentAction.automation.open")}</Link>
        </span>
      </p>
      {shownOf(action) ? (
        <details className="agent-change__more agent-change__done">
          <summary>{verb === "pause" || verb === "resume" ? t("agentAction.automation.show", { type }) : t("agentAction.showChange")}</summary>
          <div className="agent-file__shared-body"><Body action={action} /></div>
        </details>
      ) : null}
    </>
  );
}

/** A run whose task or issue the chat shows as any other. */
export const ranAutomation = (action: AgentAction) => action.name === "run_automation";
export const automationFilesIssue = (action: AgentAction) => shownOf(action)?.next.action === "issue";
