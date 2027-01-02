import { useEffect, useState, type ReactNode } from "react";
import {
  agentSupportsEffort,
  agentSupportsModel,
  errorMessage,
  getAgentModels,
  type AgentInfo,
  type AgentModelFamily,
  type AgentModels,
  type UsagePlan,
} from "../lib/api";
import { TextInput } from "../lib/astryx";
import { usePreferenceBlocks } from "../hooks/usePreferenceBlocks";
import { t } from "../i18n";
import { formatList } from "../lib/format";
import { modelMatchesRule, type AccountModelRule } from "../lib/agentAccounts";
import { parseFamilyChoice } from "../lib/modelChoice";
import { splitByPlan } from "../lib/modelMenu";
import { modelBlock, planKey } from "../lib/modelPreferences";
import { blockedName, blockedNotice, markedLabel } from "../lib/preferenceBlocks";
import { Selector } from "@astryxdesign/core/Selector";

export interface AgentModelValue {
  model: string;
  effort: string;
}

/** What each built-in offers; shown under the model picker. */
function modelHintFor(kind: string): string {
  switch (kind) {
    case "claude":
      return t("agentModelFields.hint.claude");
    case "codex":
      return t("agentModelFields.hint.codex");
    case "opencode":
      return t("agentModelFields.hint.opencode");
    case "agy":
      return t("agentModelFields.hint.agy");
    default:
      return t("agentModelFields.hint.other");
  }
}

/** Fallback hints for the free-text input used when discovery fails. */
function modelInputHintFor(kind: string, rule?: AccountModelRule): string {
  if (rule?.requiredPrefix) {
    return t("agentModelFields.inputHint.prefix", { model: `${rule.requiredPrefix}/<model>` });
  }
  switch (kind) {
    case "claude":
      return t("agentModelFields.inputHint.claude", { model: "<model>" });
    case "codex":
      return t("agentModelFields.inputHint.codex", { model: "<model>" });
    case "opencode":
      return t("agentModelFields.inputHint.opencode", { model: "<model>" });
    case "agy":
      return t("agentModelFields.inputHint.agy");
    default:
      return t("agentModelFields.inputHint.other");
  }
}

/** "GLM-5.3 · opencode-go/glm-5.3", or the bare id when it is its own label. */
function modelOptionLabel(option: { id: string; label?: string }): string {
  return option.label && option.label !== option.id ? `${option.label} · ${option.id}` : option.id;
}

/** "Opus, newest (5.6)", with the provider behind it when it has one. */
function familyOptionLabel(family: AgentModelFamily): string {
  return t("agentModelFields.family.option", {
    family: family.label,
    version: family.version,
    provider: parseFamilyChoice(family.choice)?.provider || "none",
  });
}

type ModelsState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; key: string; data: AgentModels }
  | { status: "error"; message: string };

/**
 * The hint under the effort select. "Default" must say what the agent will
 * really run at: Claude Code picks per model (modelSettings, else the model's
 * own default), not one account-wide level.
 */
function effortHint(
  kind: string,
  effort: string,
  matched: { id: string; efforts?: string[] } | undefined,
  data: AgentModels | null,
): string {
  // OpenCode Go's model in Claude Code: its levels are the model's own.
  const onProvider = matched?.id.startsWith("opencode-go/") ?? false;
  if (kind === "claude") {
    if (effort) return t("agentModelFields.effort.claudeSet", { effort });
    if (onProvider) return t("agentModelFields.effort.providerDefault");
    const set = Object.entries(data?.model_efforts ?? {})
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([id, level]) => `${id} ${level}`);
    return set.length
      ? t("agentModelFields.effort.claudeDefaultSet", { levels: formatList(set) })
      : t("agentModelFields.effort.claudeDefault");
  }
  if (matched?.efforts?.length) return t("agentModelFields.effort.supported", { model: matched.id });
  if (kind === "opencode") return t("agentModelFields.effort.opencode");
  return t("agentModelFields.effort.generic");
}

/**
 * Model + effort pickers for one agent kind. The model is a select over
 * GET /api/agents/{kind}/models: the families first, each with the version it
 * means now, then every version as a pin. Models another subscription pays
 * for come last, under that plan's name. It falls back to free text only when
 * the list cannot be loaded or is empty, as a custom agent's is. The effort select offers the levels of the chosen
 * model, or of the version a family means now, when it is listed, else the
 * kind's general levels. Empty values mean "the
 * agent CLI's own default". Renders nothing for an agent without the model
 * capability.
 */
export function AgentModelFields({
  agent,
  account,
  projectId,
  runnerId,
  value,
  onChange,
  disabled,
  className,
  modelRule,
  fieldError,
  paidBy,
}: {
  /** The selected agent; undefined hides the fields. */
  agent: AgentInfo | undefined;
  /** Claude account the task runs under ("" = default); its settings set the defaults. */
  account?: string;
  /** Project whose directory sets OpenCode's default model and Claude's project settings, and which the person's blocks may be for. */
  projectId?: string;
  /** Remote runner the task would run on; its agents may offer other models. */
  runnerId?: string;
  value: AgentModelValue;
  onChange: (next: AgentModelValue) => void;
  disabled?: boolean;
  className?: string;
  /** Prefix/exclusion rule from the selected account and platform. */
  modelRule?: AccountModelRule;
  /** Validation message from the form's submit. */
  fieldError?: string;
  /** Subscription picked beside this, whose own block is said there. */
  paidBy?: UsagePlan;
}): ReactNode {
  const kind = agent?.kind ?? "";
  const claudeAccount = kind === "claude" ? (account ?? "") : "";
  const menuProject = projectId ?? "";
  const runner = runnerId ?? "";
  const listKey = `${kind}\u0000${claudeAccount}\u0000${menuProject}\u0000${runner}`;
  const showModel = agentSupportsModel(agent);
  const showEffort = agentSupportsEffort(agent);
  const [state, setState] = useState<ModelsState>({ status: "idle" });

  useEffect(() => {
    if (!kind || (!showModel && !showEffort)) {
      setState({ status: "idle" });
      return;
    }
    let cancelled = false;
    setState({ status: "loading" });
    getAgentModels(kind, claudeAccount, menuProject, runner)
      .then((data) => {
        if (!cancelled) setState({ status: "ready", key: listKey, data });
      })
      .catch((error: unknown) => {
        if (!cancelled) setState({ status: "error", message: errorMessage(error) });
      });
    return () => {
      cancelled = true;
    };
  }, [kind, claudeAccount, menuProject, runner, listKey, showModel, showEffort]);

  // What the person blocked, for a stored model that the list does not mark.
  const typedModel = value.model.trim();
  const listed = state.status === "ready" && state.key === listKey
    ? [...state.data.models.map((option) => option.id), ...(state.data.families ?? []).map((family) => family.choice)]
    : null;
  const blocks = usePreferenceBlocks(menuProject, showModel && Boolean(typedModel && listed && !listed.includes(typedModel)));

  // Ignore a list that belongs to the previous kind, account, project or runner.
  const data = state.status === "ready" && state.key === listKey ? state.data : null;
  const allModels = data?.models ?? [];
  const models = modelRule
    ? allModels.filter((option) => modelMatchesRule(modelRule, option.id))
    : allModels;
  const families = (data?.families ?? []).filter(
    (family) => !modelRule || modelMatchesRule(modelRule, family.choice),
  );
  const required = modelRule?.required === true;
  const typed = typedModel;
  const chosenFamily = parseFamilyChoice(typed);
  const matchedFamily = families.find((family) => family.choice === typed);
  const matchedId = matchedFamily ? matchedFamily.model : typed;
  const matched = matchedId ? models.find((option) => option.id === matchedId) : undefined;
  const effortOptions = matched?.efforts?.length ? matched.efforts : (data?.efforts ?? []);

  // A level that the newly typed or switched model does not offer would be
  // rejected by the CLI, so fall back to its default. An empty list (failed
  // discovery) keeps whatever was chosen.
  useEffect(() => {
    if (!data || !value.effort || !effortOptions.length) return;
    if (!effortOptions.includes(value.effort)) onChange({ ...value, effort: "" });
    // effortOptions is derived from data + value.model.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data, value.model, value.effort]);

  if (!agent || (!showModel && !showEffort)) return null;

  const defaultModel = data?.default_model;
  // A level set in the CLI config (codex's model_reasoning_effort) applies to
  // every model, so it wins over the model's own default.
  const defaultEffort = data?.default_effort || matched?.default_effort;
  // Keep a chosen level visible even when discovery could not confirm it.
  const effortChoices =
    value.effort && !effortOptions.includes(value.effort)
      ? [...effortOptions, value.effort]
      : effortOptions;

  // A select whenever there is a list (or one is on its way); free text only
  // when discovery failed or found nothing after the account's rule, so a
  // model can still be named.
  const useSelect = state.status === "loading" || state.status === "idle" || models.length > 0;
  // A stored model the list no longer offers stays selectable instead of
  // silently switching the task to the default.
  const unlisted = typed && !matched ? typed : "";
  const defaultLabel = required
    ? t("agentModelFields.model.choose")
    : defaultModel
      ? t("agentModelFields.model.defaultNamed", { model: defaultModel })
      : t("agentModelFields.model.cliDefault");
  const emptyOptionLabel = data
    ? defaultLabel
    : t("agentModelFields.model.loading");

  let modelHint: string = useSelect
    ? modelHintFor(kind)
    : modelInputHintFor(kind, modelRule);
  if (state.status === "error") {
    modelHint = t("agentModelFields.error.list", { error: state.message });
  } else if (data?.error) {
    modelHint = t("agentModelFields.error.incomplete", {
      error: data.error,
      type: useSelect ? "no" : "yes",
    });
  } else if (unlisted && allModels.length) {
    modelHint = chosenFamily
      ? t("agentModelFields.family.none", { family: chosenFamily.label })
      : t("agentModelFields.unlisted", { model: unlisted });
  } else if (matchedFamily) {
    modelHint = t("agentModelFields.family.hint", { model: matchedFamily.model });
  }

  const byPlan = splitByPlan([
    ...families.map((family) => ({
      plan: family.plan,
      family: true,
      value: family.choice,
      label: markedLabel(familyOptionLabel(family), family.blocked),
    })),
    ...models.map((option) => ({
      plan: option.plan,
      family: false,
      value: option.id,
      label: markedLabel(modelOptionLabel(option), option.blocked),
    })),
  ]);
  const asOption = ({ value: id, label }: { value: string; label: string }) => ({ value: id, label });
  const newestOptions = byPlan.own.filter((item) => item.family).map(asOption);
  const modelOptions = byPlan.own.filter((item) => !item.family).map(asOption);

  // Blocked is the person's own wish for automatic use; their pick still runs.
  const runs = typed ? matched : models.find((option) => option.id === defaultModel);
  // The subscription comes first, as the server checks it; the model's own mark
  // stays on its option. A picker beside this one may already say it (paidBy).
  const unlistedBlock = unlisted ? modelBlock(blocks, unlisted) : undefined;
  const marked = matchedFamily?.blocked ?? runs?.blocked ?? unlistedBlock;
  // An OpenCode Go model in Claude Code is not paid by the menu's own account.
  const elsewhere = kind === "claude" && matchedId.startsWith("opencode-go/");
  const payer = marked?.subscription ? marked : elsewhere ? undefined : data?.blocked;
  const saidBeside = paidBy && payer?.subscription && planKey(payer.subscription) === planKey(paidBy);
  const block = payer && !saidBeside ? payer : marked?.subscription ? undefined : marked;
  const notice = blockedNotice(blockedName(matchedFamily?.label ?? runs?.label ?? runs?.id ?? (unlisted && modelChoiceLabel(unlisted)), block), block);
  const status = fieldError
    ? { type: "error" as const, message: fieldError }
    : notice
      ? { type: "warning" as const, message: notice }
      : undefined;

  return (
    <div className={`form-grid agent-model-fields ${className ?? ""}`.trim()}>
      {showModel ? (
        useSelect ? (
          <Selector
            label={t("agentModelFields.model.label")}
            description={modelHint}
            isOptional={!required}
            isRequired={required}
            status={status}
            value={value.model}
            onChange={(next) => onChange({ ...value, model: next })}
            isDisabled={disabled || !data}
            options={[
              { value: "", label: emptyOptionLabel },
              ...(unlisted ? [{ value: unlisted, label: markedLabel(modelChoiceLabel(unlisted), unlistedBlock) }] : []),
              ...(newestOptions.length
                ? [
                    {
                      type: "section" as const,
                      title: t("agentModelFields.section.newest"),
                      options: newestOptions,
                    },
                    {
                      type: "section" as const,
                      title: t("agentModelFields.section.pinned"),
                      options: modelOptions,
                    },
                  ]
                : modelOptions),
              ...byPlan.plans.map(({ plan, items }) => ({
                type: "section" as const,
                title: t("agentModelFields.section.plan", { plan }),
                options: items.map(asOption),
              })),
            ]}
          />
        ) : (
          <TextInput
            label={t("agentModelFields.model.label")}
            description={modelHint}
            isOptional={!required}
            isRequired={required}
            status={status}
            controlClassName="input--mono"
            value={value.model}
            onChange={(next) => onChange({ ...value, model: next })}
            placeholder={defaultLabel}
            hasSpellCheck={false}
            autoCapitalize="off"
            autoComplete="off"
            isDisabled={disabled}
            maxLength={160}
          />
        )
      ) : null}

      {showEffort ? (
        <Selector
          label={t("agentModelFields.effort.label")}
          description={effortHint(kind, value.effort, matched, data)}
          isOptional
          value={value.effort}
          onChange={(next) => onChange({ ...value, effort: next })}
          isDisabled={disabled}
          options={[
            { value: "", label: defaultEffort
                ? t("agentModelFields.effort.defaultNamed", { level: defaultEffort })
                : t("agentModelFields.effort.default") },
            ...effortChoices.map((level) => ({ value: level, label: level })),
          ]}
        />
      ) : null}
    </div>
  );
}

/** A stored model choice for people: "Opus (newest)" for a family, else the id or alias. */
export function modelChoiceLabel(model?: string): string {
  const family = parseFamilyChoice(model);
  return family ? t("agentModelFields.family.chosen", { family: family.label }) : (model?.trim() ?? "");
}

/** "Opus (newest) · high", "opus · high", "high", "opus" or "" for compact meta lines. */
export function agentModelSummary(model?: string, effort?: string): string {
  return [modelChoiceLabel(model), effort?.trim()].filter(Boolean).join(" · ");
}
