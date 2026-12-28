import type { PreferenceBlock } from "./api";
import { t } from "../i18n";
import { agentAccountRefLabel } from "./agentAccounts";

/* How a picker words a person's own block: it marks the option and, once
   picked, says so. A person may still pick it. */

export function markedLabel(label: string, block: PreferenceBlock | undefined): string {
  return block ? t("modelPreferences.pick.marked", { label }) : label;
}

/** What a block on a model names: the subscription that pays for it, or the model. */
export function blockedName(model: string, block: PreferenceBlock | undefined): string {
  return block?.subscription ? agentAccountRefLabel(block.subscription) : model;
}

/** The notice under a picker whose choice is blocked; undefined when it is not. */
export function blockedNotice(name: string, block: PreferenceBlock | undefined): string | undefined {
  return block && t("modelPreferences.pick.notice", { name, scope: block.scope });
}
