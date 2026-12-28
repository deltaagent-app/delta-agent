import type { AgentAccount, AgentInfo, KeptSettings, Task, Template } from "./api";
import { runsOnClaudeAccount } from "./claudeAgent";
import { t } from "../i18n";

/**
 * An account as task dialogs pick it: the account family (kind) and the
 * account id inside it. Claude's implicit account is "default"; OpenCode Go
 * and ChatGPT have ""; OpenCode's provider plans use the provider id.
 */
export interface AgentAccountRef {
  kind: string;
  account: string;
}

/** What a selected account and platform accept as a model. */
export interface AccountModelRule {
  /** An empty model is not allowed. */
  required: boolean;
  /** When set, the model must start with this provider prefix. */
  requiredPrefix?: string;
  /** Provider prefixes that belong to another account on this platform. */
  excludePrefixes?: string[];
}

const DEFAULT_CLAUDE_ACCOUNT = "default";

/** Canonical identity of an account: Claude's empty id becomes "default". */
export function agentAccountRef(kind: string, account = ""): AgentAccountRef {
  const k = (kind ?? "").trim();
  let a = (account ?? "").trim();
  if (k === "claude") a = !a || a === DEFAULT_CLAUDE_ACCOUNT ? DEFAULT_CLAUDE_ACCOUNT : a;
  return { kind: k, account: a };
}

/** The account an AgentAccount response describes. */
export function accountRefOf(account: Pick<AgentAccount, "kind" | "account">): AgentAccountRef {
  return agentAccountRef(account.kind, account.account);
}

/** Stable selector value for an account reference. */
export function agentAccountKey(ref: AgentAccountRef): string {
  return `${encodeURIComponent(ref.kind)}:${encodeURIComponent(ref.account)}`;
}

export function parseAgentAccountKey(key: string): AgentAccountRef | null {
  const at = key.indexOf(":");
  if (at < 0) return null;
  try {
    return agentAccountRef(
      decodeURIComponent(key.slice(0, at)),
      decodeURIComponent(key.slice(at + 1)),
    );
  } catch {
    return null;
  }
}

export function sameAgentAccount(
  left: AgentAccountRef | null | undefined,
  right: AgentAccountRef | null | undefined,
): boolean {
  if (!left || !right) return false;
  const a = agentAccountRef(left.kind, left.account);
  const b = agentAccountRef(right.kind, right.account);
  return a.kind === b.kind && a.account === b.account;
}

/** What a task stores in agent_account for the selected account. */
export function taskAgentAccountValue(ref: AgentAccountRef | null | undefined): string {
  if (!ref || ref.kind !== "claude") return "";
  const canonical = agentAccountRef(ref.kind, ref.account);
  return canonical.account === DEFAULT_CLAUDE_ACCOUNT ? "" : canonical.account;
}

/** Whether a model id has a non-empty remainder after `prefix/`. */
export function hasModelPrefix(model: string | undefined | null, prefix: string): boolean {
  const value = (model ?? "").trim();
  const head = `${prefix}/`;
  return value.startsWith(head) && value.length > head.length;
}

/** The default account a configured default platform points at. */
export function defaultAccountRefForKind(kind: string): AgentAccountRef {
  const value = (kind ?? "").trim();
  if (value === "claude") return agentAccountRef("claude", DEFAULT_CLAUDE_ACCOUNT);
  return agentAccountRef(value, "");
}

/** Platforms an account family can run on before configuration filters it. */
export function basePlatformsForRef(ref: AgentAccountRef): string[] {
  switch (ref.kind) {
    case "claude":
      return ["claude", "opencode"];
    case "codex":
      return ["codex", "opencode"];
    case "opencode":
      return ref.account === "mistral" || ref.account === "google"
        ? ["opencode"]
        : ["opencode", "claude", "codex"];
    case "agy":
      return ["agy"];
    default:
      return ref.kind ? [ref.kind] : [];
  }
}

export function findAgentAccount(
  accounts: AgentAccount[] | undefined,
  ref: AgentAccountRef,
): AgentAccount | undefined {
  if (!accounts || !ref.kind) return undefined;
  return accounts.find((account) => sameAgentAccount(accountRefOf(account), ref));
}

/** Whether an account family can run on a platform, before install/config filters. */
export function accountSupportsPlatform(
  account: AgentAccount | undefined,
  ref: AgentAccountRef,
  platform: string,
): boolean {
  if (!platform) return false;
  const allowed = account ? account.agent_kinds : basePlatformsForRef(ref);
  return allowed.includes(platform);
}

/**
 * The Claude config account AgentModelFields queries for a task on platform:
 * only a Claude platform on a Claude account has one, and a missing account is
 * not looked up.
 */
export function claudeModelAccountFor(
  platform: string,
  ref: AgentAccountRef,
  missing: boolean,
): string | undefined {
  if (platform !== "claude" || ref.kind !== "claude" || missing) return undefined;
  const canonical = agentAccountRef(ref.kind, ref.account);
  return canonical.account === DEFAULT_CLAUDE_ACCOUNT ? "" : canonical.account;
}

/**
 * Platforms an account can run on now: enabled platforms that are installed,
 * plus any caller-requested ones (such as an existing task's uninstalled
 * platform, which must stay selectable while editing).
 */
export function platformsForAccount(
  account: AgentAccount | undefined,
  ref: AgentAccountRef,
  agents: AgentInfo[],
  includePlatforms: string[] = [],
): string[] {
  const installed = new Set(agents.filter((agent) => agent.installed).map((agent) => agent.kind));
  const allowed = account ? account.agent_kinds : basePlatformsForRef(ref);
  const out: string[] = [];
  for (const kind of allowed) {
    if ((installed.has(kind) || includePlatforms.includes(kind)) && !out.includes(kind)) out.push(kind);
  }
  for (const kind of includePlatforms) {
    if (kind && !out.includes(kind)) out.push(kind);
  }
  return out;
}

/** The account's chosen platform, or its default/first available platform. */
export function resolvePlatformForAccount(
  account: AgentAccount | undefined,
  ref: AgentAccountRef,
  agents: AgentInfo[],
  preferred?: string,
  includePlatforms: string[] = [],
): string {
  const platforms = platformsForAccount(account, ref, agents, includePlatforms);
  if (preferred && platforms.includes(preferred)) return preferred;
  const fallback = account?.default_agent_kind;
  if (fallback && platforms.includes(fallback)) return fallback;
  return platforms[0] ?? "";
}

/** Accounts that have at least one installed compatible platform. */
export function visibleAgentAccounts(
  accounts: AgentAccount[],
  agents: AgentInfo[],
  includePlatforms: string[] = [],
): AgentAccount[] {
  return accounts.filter(
    (account) =>
      platformsForAccount(account, accountRefOf(account), agents, includePlatforms).length > 0,
  );
}

/**
 * The starting account for a new task: settings.default_agent's account when
 * it is available, else the first account with an installed platform.
 */
export function defaultAccountForKind(
  defaultAgentKind: string | undefined,
  accounts: AgentAccount[],
  agents: AgentInfo[],
): AgentAccountRef | null {
  const visible = visibleAgentAccounts(accounts, agents);
  const wanted = defaultAccountRefForKind(defaultAgentKind ?? "");
  if (wanted.kind) {
    const match = visible.find((account) => sameAgentAccount(accountRefOf(account), wanted));
    if (match) return accountRefOf(match);
  }
  return visible[0] ? accountRefOf(visible[0]) : null;
}

export function agentAccountLabel(account: Pick<AgentAccount, "kind" | "account" | "label">): string {
  if (account.kind === "claude") {
    const name = account.account === "default" ? t("claudeAccountField.label.default") : account.label;
    return t("agentAccountFields.option.claude", { name });
  }
  return account.label?.trim() || account.account || account.kind;
}

export function agentAccountRefLabel(ref: AgentAccountRef): string {
  const canonical = agentAccountRef(ref.kind, ref.account);
  if (canonical.kind === "claude") {
    const name =
      canonical.account === DEFAULT_CLAUDE_ACCOUNT
        ? t("claudeAccountField.label.default")
        : canonical.account;
    return t("agentAccountFields.option.claude", { name });
  }
  return canonical.account || canonical.kind;
}

/** The platform a template asks for, when it is installed. */
export function layerPlatform(template: Template | undefined, agents: AgentInfo[]): string {
  const kind = template?.agent_kind?.trim() ?? "";
  return kind && agents.some((agent) => agent.installed && agent.kind === kind) ? kind : "";
}

/** Model and effort a template or kept settings supply for a platform, template first. */
export function layerModelDefaults(
  platform: string,
  template: Template | undefined,
  kept: KeptSettings | undefined,
): { model: string; effort: string } {
  const layers = [template, kept].filter(
    (layer): layer is Template | KeptSettings => Boolean(layer && platform && layer.agent_kind === platform),
  );
  return {
    model: layers.map((layer) => layer.agent_model?.trim() ?? "").find(Boolean) ?? "",
    effort: layers.map((layer) => layer.agent_effort?.trim() ?? "").find(Boolean) ?? "",
  };
}

/**
 * Fills a model and effort that no template or kept settings name from the
 * account's default, as the server does: only on the account's default
 * platform, and the effort only together with the account's own model.
 */
function withAccountModel(
  platform: string,
  account: AgentAccount | undefined,
  layers: { model: string; effort: string },
): { model: string; effort: string } {
  if (!account || account.default_agent_kind !== platform) return layers;
  const accountModel = account.default_model ?? "";
  const model = layers.model || accountModel;
  const effort = layers.effort || (model === accountModel ? (account.default_effort ?? "") : "");
  return { model, effort };
}

/**
 * The model and effort a new task starts with on an account and platform:
 * the template's, the kept settings', then the account's default. Empty when the
 * account does not accept the result.
 */
export function startingModel(
  platform: string,
  ref: AgentAccountRef,
  account: AgentAccount | undefined,
  template: Template | undefined,
  kept: KeptSettings | undefined,
): { model: string; effort: string } {
  const rule = accountModelRule(platform, ref);
  const layers = layerModelDefaults(platform, template, kept);
  const usable = !layers.model || modelMatchesRule(rule, layers.model);
  const start = withAccountModel(platform, account, usable ? layers : { model: "", effort: "" });
  return modelMatchesRule(rule, start.model) ? start : { model: "", effort: "" };
}

/**
 * The model and effort a switch of task to an account starts with: the
 * account's default, else the task's own on the same agent. The server judges
 * the account's usage on the same model (switchModel in task_switch.go).
 */
export function switchStartingModel(
  platform: string,
  ref: AgentAccountRef,
  account: AgentAccount | undefined,
  task: Pick<Task, "agent_kind" | "agent_model" | "agent_effort">,
): { model: string; effort: string } {
  const start = startingModel(platform, ref, account, undefined, undefined);
  const model = task.agent_model ?? "";
  if (start.model || platform !== task.agent_kind || !modelMatchesRule(accountModelRule(platform, ref), model)) {
    return start;
  }
  return { model, effort: start.effort || (task.agent_effort ?? "") };
}

/**
 * startingModel for a schedule or trigger, which picks no account: its runs
 * use the one the template or its kept settings lead to.
 */
export function automationStartingModel(
  platform: string,
  accounts: AgentAccount[] | undefined,
  template: Template | undefined,
  kept: KeptSettings | undefined,
): { model: string; effort: string } {
  const layers = layerModelDefaults(platform, template, kept);
  const { account } = layerAccountSelection(platform, template, kept, layers.model);
  return withAccountModel(platform, findAgentAccount(accounts, account), layers);
}

export interface LayerAccountPin {
  id: string;
  source?: { kind: "template" | "kept"; name: string };
}

/**
 * The Claude account a template or kept settings pin for platform/model. Mirrors
 * the server: only a task on a Claude account takes a pin, the layer must be
 * for the same platform, the template is asked first, and an empty pin defers.
 */
export function layerAccountPin(
  platform: string,
  template: Template | undefined,
  kept: KeptSettings | undefined,
  model?: string,
): LayerAccountPin {
  if (!runsOnClaudeAccount(platform, model)) return { id: "" };
  for (const layer of [template, kept]) {
    if (!layer || layer.agent_kind !== platform) continue;
    const id = (layer.agent_account ?? "").trim();
    if (id) {
      return {
        id,
        source: { kind: layer === template ? "template" : "kept", name: layer.name },
      };
    }
  }
  return { id: "" };
}

/** Which account supplies a model on a platform, before hand overrides. */
export function inferAgentAccount(
  platform: string,
  model: string,
  claudePin?: string,
): AgentAccountRef {
  const p = (platform ?? "").trim();
  const pin = (claudePin ?? "").trim();
  if (p === "claude") {
    if (hasModelPrefix(model, "opencode-go")) return agentAccountRef("opencode", "");
    return agentAccountRef("claude", pin && pin !== DEFAULT_CLAUDE_ACCOUNT ? pin : DEFAULT_CLAUDE_ACCOUNT);
  }
  if (p === "codex") {
    if (hasModelPrefix(model, "opencode-go")) return agentAccountRef("opencode", "");
    return agentAccountRef("codex", "");
  }
  if (p === "opencode") {
    if (hasModelPrefix(model, "opencode-go")) return agentAccountRef("opencode", "");
    if (hasModelPrefix(model, "mistral")) return agentAccountRef("opencode", "mistral");
    if (hasModelPrefix(model, "google")) return agentAccountRef("opencode", "google");
    if (hasModelPrefix(model, "openai")) return agentAccountRef("codex", "");
    if (hasModelPrefix(model, "claude-agent")) {
      return agentAccountRef("claude", pin || DEFAULT_CLAUDE_ACCOUNT);
    }
    return agentAccountRef("opencode", "");
  }
  if (p === "agy") return agentAccountRef("agy", "");
  return agentAccountRef(p, "");
}

/** The account a template and kept settings resolves to for platform and model. */
export function layerAccountSelection(
  platform: string,
  template: Template | undefined,
  kept: KeptSettings | undefined,
  model: string,
): { account: AgentAccountRef; pin: LayerAccountPin } {
  const pin = layerAccountPin(platform, template, kept, model);
  return {
    account: inferAgentAccount(platform, model, pin.id),
    pin,
  };
}

/** The model prefix and exclusions an account accepts on a platform. */
export function accountModelRule(platform: string, ref: AgentAccountRef): AccountModelRule {
  const kind = ref.kind;
  if (kind === "claude") {
    if (platform === "opencode") return { required: true, requiredPrefix: "claude-agent" };
    if (platform === "claude") return { required: false, excludePrefixes: ["opencode-go"] };
  }
  if (kind === "codex") {
    if (platform === "opencode") return { required: true, requiredPrefix: "openai" };
    if (platform === "codex") return { required: false, excludePrefixes: ["opencode-go"] };
  }
  if (kind === "opencode") {
    if (ref.account === "mistral") return { required: true, requiredPrefix: "mistral" };
    if (ref.account === "google") return { required: true, requiredPrefix: "google" };
    if (!ref.account) return { required: true, requiredPrefix: "opencode-go" };
  }
  return { required: false };
}

export function modelMatchesRule(rule: AccountModelRule, model: string | undefined | null): boolean {
  const value = (model ?? "").trim();
  if (!value) return !rule.required;
  if (rule.requiredPrefix && !hasModelPrefix(value, rule.requiredPrefix)) return false;
  if (rule.excludePrefixes?.some((prefix) => hasModelPrefix(value, prefix))) return false;
  return true;
}

export type ModelRuleProblem = "required" | "invalid" | null;

export function modelRuleProblem(
  rule: AccountModelRule,
  model: string | undefined | null,
): ModelRuleProblem {
  if (modelMatchesRule(rule, model)) return null;
  return (model ?? "").trim() ? "invalid" : "required";
}

/** A person-facing explanation when model does not fit the account/platform rule. */
export function modelRuleProblemMessage(
  rule: AccountModelRule,
  model: string | undefined | null,
): string {
  const problem = modelRuleProblem(rule, model);
  if (!problem) return "";
  if (problem === "required") {
    return rule.requiredPrefix
      ? t("agentAccountFields.error.modelRequiredPrefix", { prefix: `${rule.requiredPrefix}/` })
      : t("agentAccountFields.error.modelRequired");
  }
  return rule.requiredPrefix
    ? t("agentAccountFields.error.modelPrefix", { prefix: `${rule.requiredPrefix}/` })
    : t("agentAccountFields.error.modelExcluded");
}

/**
 * The account a task's work is planned against, mirroring the server's
 * planAccount. Task dialogs use it to open on the account that pays for the
 * stored kind/model/agent_account triple.
 */
export function taskPlanAccount(
  task: Pick<Task, "agent_kind" | "agent_model" | "agent_account">,
): AgentAccountRef {
  const kind = (task.agent_kind ?? "").trim();
  const model = (task.agent_model ?? "").trim();
  if ((kind === "claude" || kind === "codex") && hasModelPrefix(model, "opencode-go")) {
    return agentAccountRef("opencode", "");
  }
  if (kind === "opencode") {
    if (hasModelPrefix(model, "claude-agent")) {
      return agentAccountRef("claude", task.agent_account || DEFAULT_CLAUDE_ACCOUNT);
    }
    if (hasModelPrefix(model, "openai")) return agentAccountRef("codex", "");
    if (hasModelPrefix(model, "mistral")) return agentAccountRef("opencode", "mistral");
    if (hasModelPrefix(model, "google")) return agentAccountRef("opencode", "google");
    return agentAccountRef("opencode", "");
  }
  if (kind === "claude") {
    return agentAccountRef("claude", task.agent_account || DEFAULT_CLAUDE_ACCOUNT);
  }
  if (kind === "codex") return agentAccountRef("codex", "");
  if (kind === "agy") return agentAccountRef("agy", "");
  return agentAccountRef(kind, "");
}
