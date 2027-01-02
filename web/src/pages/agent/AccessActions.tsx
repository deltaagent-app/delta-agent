import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { permissionModeLabel, permissionModeSummary, useProjectSandboxed } from "../../components/PermissionModeField";
import { t } from "../../i18n";
import type { AgentAction, AgentAutonomy, AgentLimits, PermissionMode } from "../../lib/api";
import { RULE_SHAPES } from "../../lib/dialogRules";
import { formatCost, formatNumber, formatPercent } from "../../lib/format";
import { Link } from "../../lib/router";
import { levelLabel } from "./AgentAutonomy";
import type { ActionWords } from "./IssueChange";

/*
 * The cards that decide what agents do without asking: how far an agent goes
 * (change_agent_rules), what the tasks of a project may do
 * (change_project_permissions) and the rules that answer permission dialogs
 * (change_dialog_rule). The server is in
 * internal/orchestrator/thread_agent_rules_action.go,
 * thread_project_permissions_action.go and thread_dialog_rule_action.go.
 *
 * Each value stands with what it replaces, then what follows from it. All but
 * the reason is what the server found: what an agent does alone comes as keys
 * the server worked out with the rules its actions go by, and only the words
 * are here.
 */

const ACCESS_ACTIONS = ["change_agent_rules", "change_project_permissions", "change_dialog_rule"];

export const isAccessAction = ({ name }: { name: string }) => ACCESS_ACTIONS.includes(name);

type Fields = Record<string, unknown>;

interface Row {
  key: string;
  label: string;
  from: ReactNode;
  to: ReactNode;
}

const fieldsOf = (value: unknown): Fields | undefined => (value && typeof value === "object" && !Array.isArray(value) ? (value as Fields) : undefined);
const textOf = (value: unknown) => (typeof value === "string" ? value : "");
const keysOf = (value: unknown) => (Array.isArray(value) ? value.filter((key): key is string => typeof key === "string") : []);
const onOff = (value: unknown) => t("accessAction.switch", { value: value ? "on" : "off" });

/** The words of the three actions; undefined for any other. */
export function accessActionWords(action: AgentAction): ActionWords | undefined {
  if (!isAccessAction(action)) return undefined;
  const kind = kindOf(action);
  const { title } = action;
  return {
    ask: t("accessAction.ask", { kind, title }),
    accept: t("accessAction.accept"),
    running: t("accessAction.running", { kind, title }),
    failed: t("accessAction.failed", { kind, title }),
    rejected: t("accessAction.rejected", { kind, title }),
  };
}

function kindOf({ name, input }: AgentAction): string {
  if (name === "change_agent_rules") return "agent";
  if (name === "change_project_permissions") return "permissions";
  return !fieldsOf(input.from) ? "ruleAdded" : !fieldsOf(input.to) ? "ruleRemoved" : "rule";
}

/* ── How far an agent goes ───────────────────────────────────────────── */

/** One thing an agent does without asking (aloneItems on the server). */
function aloneText(key: string): string {
  switch (key) {
    case "issues":
      return t("agentRules.alone.issues");
    case "tasks":
      return t("agentRules.alone.tasks");
    case "tracker":
      return t("agentRules.alone.tracker");
    case "second_task":
      return t("agentRules.alone.second_task");
    case "new_project":
      return t("agentRules.alone.new_project");
    case "stop_all":
      return t("agentRules.alone.stop_all");
    case "finish":
      return t("agentRules.alone.finish");
    case "close_task":
      return t("agentRules.alone.close_task");
    case "close_issue":
      return t("agentRules.alone.close_issue");
    case "push":
      return t("agentRules.alone.push");
    case "pull":
      return t("agentRules.alone.pull");
    case "go_on":
      return t("agentRules.alone.go_on");
    default:
      return key;
  }
}

function agentRows(from: Fields, to: Fields): Row[] {
  const was = (fieldsOf(from.holds) ?? {}) as Required<AgentLimits>;
  const is = (fieldsOf(to.holds) ?? {}) as Required<AgentLimits>;
  const turns = (limits: Required<AgentLimits>) => (limits.turns_unlimited ? t("agentLimits.unlimited") : formatNumber(limits.turns_per_day));
  return [
    { key: "autonomy", label: t("agentAutonomy.label"), from: levelLabel(from.autonomy as AgentAutonomy), to: levelLabel(to.autonomy as AgentAutonomy) },
    { key: "open", label: t("agentLimits.open"), from: formatNumber(was.tasks_before_asking), to: formatNumber(is.tasks_before_asking) },
    { key: "tasks", label: t("agentLimits.tasks"), from: formatNumber(was.tasks_per_day), to: formatNumber(is.tasks_per_day) },
    { key: "spend", label: t("agentLimits.spend"), from: formatCost(was.spend_per_day_cents / 100), to: formatCost(is.spend_per_day_cents / 100) },
    { key: "turns", label: t("agentLimits.turns"), from: turns(was), to: turns(is) },
    { key: "kept", label: t("agentLimits.kept"), from: formatPercent(was.kept_free_percent), to: formatPercent(is.kept_free_percent) },
    { key: "close_tasks", label: t("closeTasks.label"), from: onOff(from.close_tasks), to: onOff(to.close_tasks) },
    { key: "close_issues", label: t("closeIssues.label"), from: onOff(from.close_issues), to: onOff(to.close_issues) },
    { key: "push_branches", label: t("pushBranches.label"), from: onOff(from.push_branches), to: onOff(to.push_branches) },
    { key: "pull_branches", label: t("pullBranches.label"), from: onOff(from.pull_branches), to: onOff(to.pull_branches) },
    { key: "paused", label: t("agentRules.paused"), from: onOff(from.paused), to: onOff(to.paused) },
  ].filter((row) => row.from !== row.to);
}

function Alone({ label, keys }: { label: string; keys: string[] }): ReactNode {
  if (!keys.length) return null;
  return (
    <div>
      <dt>{label}</dt>
      <dd><Lines lines={keys.map(aloneText)} /></dd>
    </div>
  );
}

function AgentEffects({ input, from, to }: { input: Fields; from: Fields; to: Fields }): ReactNode {
  const was = keysOf(from.alone);
  const is = keysOf(to.alone);
  const added = is.filter((key) => !was.includes(key));
  const others = textOf(input.others);
  return (
    <>
      <Alone label={t("agentRules.added")} keys={added} />
      <Alone label={t("agentRules.kept")} keys={is.filter((key) => was.includes(key))} />
      <Alone label={t("agentRules.gone")} keys={was.filter((key) => !is.includes(key))} />
      <Effects lines={[
        to.paused ? t("agentRules.effect.paused") : is.length ? t("agentRules.effect.asks") : t("agentRules.effect.nothing"),
        input.self && !to.paused ? t("agentRules.effect.self") : t("agentRules.effect.when"),
        input.shared ? t("agentRules.effect.shared") : "",
        others ? t("agentRules.effect.others", { level: levelLabel(others as AgentAutonomy) }) : "",
      ]} />
    </>
  );
}

/* ── What the tasks of a project may do ──────────────────────────────── */

function permissionRows(from: Fields, to: Fields, sandboxed = false): Row[] {
  const mode = (value: unknown) => permissionModeLabel(null, textOf(value), sandboxed);
  return [
    { key: "permission_mode", label: t("projectDialog.permissions.label"), from: mode(from.permission_mode), to: mode(to.permission_mode) },
    { key: "unattended_permission_mode", label: t("accessAction.permissions.unattended"), from: mode(from.unattended_permission_mode), to: mode(to.unattended_permission_mode) },
    { key: "close_merged_tasks", label: t("closeMerged.label"), from: onOff(from.close_merged_tasks), to: onOff(to.close_merged_tasks) },
  ].filter((row) => row.from !== row.to);
}

function PermissionEffects({ input, from, to, sandboxed }: { input: Fields; from: Fields; to: Fields; sandboxed: boolean }): ReactNode {
  const summary = (key: string, who: string) => {
    const mode = textOf(to[key]);
    if (mode === textOf(from[key])) return "";
    return t("accessAction.permissions.mode", { who, summary: permissionModeSummary({ id: mode as PermissionMode, summary: mode }, sandboxed) ?? mode });
  };
  const modes = [summary("permission_mode", "people"), summary("unattended_permission_mode", "automations")].filter(Boolean);
  const more = keysOf(input.more).length;
  const less = keysOf(input.less).length;
  return (
    <Effects lines={[
      t("accessAction.permissions.direction", { direction: more && less ? "both" : more ? "more" : "less" }),
      ...modes,
      from.close_merged_tasks === to.close_merged_tasks ? "" : t("accessAction.permissions.merged", { value: to.close_merged_tasks ? "on" : "off" }),
      modes.length ? t("accessAction.permissions.when") : "",
    ]} />
  );
}

/* ── A rule that answers permission dialogs ──────────────────────────── */

const shapeOf = (rule: Fields) => RULE_SHAPES.find(({ value }) => value === `${textOf(rule.kind)}:${textOf(rule.match)}`);

function RuleText({ rule }: { rule: Fields | undefined }): ReactNode {
  if (!rule) return t("accessAction.rule.none");
  return (
    <>
      {shapeOf(rule)?.label ?? `${textOf(rule.kind)} ${textOf(rule.match)}`} <code>{textOf(rule.pattern)}</code>
      {rule.enabled ? null : <> {t("accessAction.rule.off")}</>}
    </>
  );
}

function RuleEffects({ title, from, to }: { title: string; from?: Fields; to?: Fields }): ReactNode {
  return (
    <>
      <div>
        <dt>{t("accessAction.rule.reach")}</dt>
        <dd>{t("accessAction.rule.reach.project", { project: title })}</dd>
      </div>
      <Effects lines={to?.enabled ? [
        t("accessAction.rule.answers"),
        shapeOf(to)?.description ?? "",
        t("accessAction.rule.when"),
      ] : [from?.enabled ? t("accessAction.rule.stops") : t("accessAction.rule.silent")]} />
    </>
  );
}

/* ── The card ────────────────────────────────────────────────────────── */

function Lines({ lines }: { lines: string[] }): ReactNode {
  return <ul className="agent-action__effects">{lines.map((line) => <li key={line}>{line}</li>)}</ul>;
}

function Effects({ lines }: { lines: string[] }): ReactNode {
  return (
    <div>
      <dt>{t("agentAction.protected.effects")}</dt>
      <dd><Lines lines={lines.filter(Boolean)} /></dd>
    </div>
  );
}

/** What the change is and what follows from it; `effects` false once it is over. */
export function AskedAccess({ action, effects = true }: { action: AgentAction; effects?: boolean }): ReactNode {
  const { name, input, title } = action;
  const sandboxed = useProjectSandboxed(action.project?.id);
  const from = fieldsOf(input.from);
  const to = fieldsOf(input.to);
  const rule = name === "change_dialog_rule";
  const rows: Row[] = rule ? [] : name === "change_agent_rules" ? agentRows(from ?? {}, to ?? {}) : permissionRows(from ?? {}, to ?? {}, sandboxed);
  const reason = textOf(input.reason);
  return (
    <div className="agent-file__shared-body">
      <dl className="agent-action__input agent-change__fields agent-access">
        {rows.map((row) => (
          <div key={row.key}>
            <dt>{row.label}</dt>
            <dd>{t("agentAction.settings.change", { from: String(row.from), to: String(row.to) })}</dd>
          </div>
        ))}
        {rule ? (
          <>
            <div>
              <dt>{effects ? t("agentAction.protected.now") : t("agentAction.protected.before")}</dt>
              <dd><RuleText rule={from} /></dd>
            </div>
            <div>
              <dt>{t("agentAction.protected.after")}</dt>
              <dd><RuleText rule={to} /></dd>
            </div>
          </>
        ) : null}
        {!effects ? null
          : rule ? <RuleEffects title={title} from={from} to={to} />
            : name === "change_agent_rules" ? <AgentEffects input={input} from={from ?? {}} to={to ?? {}} />
              : <PermissionEffects input={input} from={from ?? {}} to={to ?? {}} sandboxed={sandboxed} />}
        {reason ? (
          <div>
            <dt>{t("agentAction.ownWords")}</dt>
            <dd><q>{reason}</q></dd>
          </div>
        ) : null}
      </dl>
    </div>
  );
}

/** A change that was made: where to see it, and what it was. */
export function MadeAccess({ action }: { action: AgentAction }): ReactNode {
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="check" size={12} />
        <span className="agent-filed__main">
          <Link to={action.name === "change_agent_rules" ? "/agent" : "/work"} className="agent-filed__link">
            <span className="agent-filed__name">{t("accessAction.done", { kind: kindOf(action), title: action.title })}</span>
          </Link>
        </span>
      </p>
      <AskedAccess action={action} effects={false} />
    </>
  );
}

/** What the settings history says of a change: its values, old and new. */
export function accessChangeText(name: string, change: Fields): string[] {
  const from = fieldsOf(change.from);
  const to = fieldsOf(change.to);
  if (name === "change_dialog_rule") {
    const rule = (value?: Fields) => (value ? [shapeOf(value)?.label, textOf(value.pattern), value.enabled ? "" : t("accessAction.rule.off")].filter(Boolean).join(" ") : t("accessAction.rule.none"));
    return [t("agentAction.settings.change", { from: rule(from), to: rule(to) })];
  }
  if (!from || !to) return [];
  // The history keeps the limits as they held.
  const rows = name === "change_agent_rules" ? agentRows({ ...from, holds: from.limits }, { ...to, holds: to.limits }) : permissionRows(from, to);
  return rows.map(({ label, from: was, to: is }) => t("accessAction.history.value", { label, from: String(was), to: String(is) }));
}
