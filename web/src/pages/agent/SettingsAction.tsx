import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction, ModuleKey } from "../../lib/api";
import { formatCost, formatPercent } from "../../lib/format";
import { moduleLabel } from "../../lib/modules";
import { Link } from "../../lib/router";
import type { ActionWords } from "./IssueChange";

/*
 * The card of change_project_settings and change_spend_limits: each value as
 * it is and as it will be
 * (internal/orchestrator/thread_settings_actions.go).
 */

export const isSettingsAction = ({ name }: AgentAction) => name === "change_project_settings" || name === "change_spend_limits";

interface Change {
  field: string;
  from: unknown;
  to: unknown;
}

const changesOf = (input: Record<string, unknown>) => (Array.isArray(input.changes) ? (input.changes as Change[]) : []);

/** The words of both actions; undefined for any other. */
export function settingsActionWords(action: AgentAction): ActionWords | undefined {
  if (!isSettingsAction(action)) return undefined;
  const limits = action.name === "change_spend_limits";
  // The limits of all projects have no project to name.
  const kind = !limits ? "settings" : action.input.project_id ? "limits" : "all";
  const title = action.title;
  return {
    ask: t("agentAction.settings.ask", { kind, title }),
    accept: t("agentAction.settings.accept"),
    running: t("agentAction.settings.running", { kind, title }),
    failed: t("agentAction.settings.failed", { kind, title }),
    rejected: t("agentAction.settings.rejected", { kind, title }),
  };
}

function fieldLabel(field: string): string {
  if (field.startsWith("modules.")) {
    return t("agentAction.settings.field.module", { module: moduleLabel(field.slice("modules.".length) as ModuleKey) });
  }
  switch (field) {
    case "name":
      return t("common.field.name");
    case "description":
      return t("common.field.description");
    case "archived":
      return t("agentAction.settings.field.archived");
    case "container_image_source":
      return t("agentAction.settings.field.containerSource");
    case "container_image":
      return t("agentAction.settings.field.containerImage");
    case "monthly_limit_cents":
      return t("agentAction.settings.field.monthly");
    case "daily_limit_cents":
      return t("agentAction.settings.field.daily");
    case "automation_daily_limit_cents":
      return t("agentAction.settings.field.automation");
    case "task_limit_cents":
      return t("agentAction.settings.field.task");
    case "alert_percent":
      return t("agentAction.settings.field.alert");
    default:
      return field;
  }
}

function fieldValue(field: string, value: unknown): string {
  if (field.startsWith("modules.")) {
    return t("agentAction.settings.module", { value: value === null ? "follow" : value ? "on" : "off" });
  }
  if (field === "archived") return t("agentAction.settings.archived", { value: value ? "yes" : "no" });
  if (field.endsWith("_cents")) {
    return typeof value === "number" ? formatCost(value / 100) : t("agentAction.settings.noLimit");
  }
  if (field === "alert_percent") {
    return typeof value === "number" ? formatPercent(value) : t("agentAction.settings.noWarning");
  }
  return typeof value === "string" && value ? value : t("agentAction.settings.empty");
}

/** What accepting changes, each value with what it replaces. */
export function AskedSettings({ input }: { input: Record<string, unknown> }): ReactNode {
  return (
    <div className="agent-file__shared-body">
      <dl className="agent-action__input">
        {changesOf(input).map(({ field, from, to }) => (
          <div key={field}>
            <dt>{fieldLabel(field)}</dt>
            <dd>{t("agentAction.settings.change", { from: fieldValue(field, from), to: fieldValue(field, to) })}</dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

/** A change that was made: where to see it, and what it was. */
export function MadeSettings({ action }: { action: AgentAction }): ReactNode {
  const project = typeof action.input.project_id === "string" ? action.input.project_id : "";
  const limits = action.name === "change_spend_limits";
  const kind = !limits ? "settings" : project ? "limits" : "all";
  const to = limits ? "/insights/projects" : "/work";
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="check" size={12} />
        <span className="agent-filed__main">
          <Link to={to} className="agent-filed__link">
            <span className="agent-filed__name">{t("agentAction.settings.done", { kind, title: action.title })}</span>
          </Link>
        </span>
      </p>
      <AskedSettings input={action.input} />
    </>
  );
}
