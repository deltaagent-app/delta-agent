import { t } from "../i18n";
import type { SandboxChange, SandboxState } from "./api";
import { agentLabel, formatList } from "./format";
import type { ChangeGroupKind } from "./sandboxPlan";

/* The words for a project that goes to the sandbox or to the host. The
 * server sends codes (internal/model/sandbox_move.go); one of a newer server
 * is shown as it is. */

export function groupTitle(kind: ChangeGroupKind): string {
  switch (kind) {
    case "project":
      return t("sandboxMove.group.project");
    case "template":
      return t("sandboxMove.group.templates");
    case "profile":
      return t("sandboxMove.group.profiles");
    case "schedule":
      return t("sandboxMove.group.schedules");
    case "trigger":
      return t("sandboxMove.group.triggers");
    case "rule":
      return t("sandboxMove.group.rules");
    case "settled":
      return t("sandboxMove.group.settled");
  }
}

/** What a row is called; the project's own defaults have no name. */
export function changeName(change: SandboxChange): string {
  switch (change.kind) {
    case "project_default":
      return t("sandboxMove.name.default");
    case "project_unattended":
      return t("sandboxMove.name.unattended");
    case "agent_notice":
      return t("sandboxMove.warning.label");
    case "folder_trust":
      return t("sandboxMove.trust.label", { agent: agentLabel(change.agent ?? ""), path: change.name ?? "" });
  }
  return change.name || change.id || "";
}

/** What changes, in plain words; of a move that was made, a choice is no longer asked. */
export function effectText(change: SandboxChange, made = false): string {
  const host = change.host ?? "";
  const tools = formatList((change.tools ?? []).map(({ tool }) => tool));
  switch (change.effect) {
    case "own_rules":
      if (!change.choose) return t("sandboxMove.effect.ownRules");
      return made ? t("sandboxMove.effect.ownRulesChosen") : t("sandboxMove.effect.ownRulesChoose");
    case "commands":
      return t("sandboxMove.effect.commands");
    case "no_questions":
      return t("sandboxMove.effect.noQuestions");
    case "unattended":
      return t("sandboxMove.effect.unattended");
    case "no_machine":
      return t("sandboxMove.effect.noMachine");
    case "inherits":
      return t("sandboxMove.effect.inherits");
    case "host_added":
      return t("sandboxMove.effect.hostAdded", { host });
    case "host_listed":
      return t("sandboxMove.effect.hostListed", { host });
    case "host_private":
      return t("sandboxMove.effect.hostPrivate", { host });
    case "host_invalid":
      return t("sandboxMove.effect.hostInvalid");
    case "host_full":
      return t("sandboxMove.effect.hostFull", { host });
    case "rule_stops":
      return t("sandboxMove.effect.ruleStops");
    case "tool_allowed":
      return t("sandboxMove.effect.toolAllowed", { tools });
    case "tool_decided":
      return t("sandboxMove.effect.toolDecided");
    case "tool_unknown":
      return t("sandboxMove.effect.toolUnknown");
    case "tool_stops":
      return t("sandboxMove.effect.toolStops");
    case "rule_off":
      return t("sandboxMove.effect.ruleOff");
    case "restored":
      return t("sandboxMove.effect.restored");
    case "edited_since":
      return t("sandboxMove.effect.editedSince");
    case "made_since":
      return t("sandboxMove.effect.madeSince");
    case "custom_agent":
      return t("sandboxMove.effect.customAgent");
    case "host_removed":
      return t("sandboxMove.effect.hostRemoved", { host });
    case "tool_unset":
      return t("sandboxMove.effect.toolUnset", { tools });
    case "rule_works":
      return t("sandboxMove.effect.ruleWorks");
    case "trusted":
      return t("sandboxMove.effect.trusted");
    case "trust_removed":
      return t("sandboxMove.effect.trustRemoved");
    case "accepted":
      return t("sandboxMove.effect.accepted");
    case "stays":
      return t("sandboxMove.effect.stays");
    case "on_host_read_only":
      return t("sandboxMove.effect.onHostReadOnly");
    case "on_host_ask":
      return t("sandboxMove.effect.onHostAsk");
    case "on_host_unattended":
      return t("sandboxMove.effect.onHostUnattended");
    case "on_host_full":
      return t("sandboxMove.effect.onHostFull");
  }
  return change.effect;
}

/** Where new runs of a project work, as a short name. */
export function stateText(state: SandboxState): string {
  return state === "sandbox" ? t("sandboxMove.state.sandbox") : t("sandboxMove.state.host");
}
