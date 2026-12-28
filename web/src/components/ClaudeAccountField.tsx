import { PlainButton } from "../lib/astryx";
import type { ReactNode, Ref } from "react";
import { type ClaudeAccount, type KeptSettings, type Template } from "../lib/api";
import { t, tRich } from "../i18n";
import { Icon } from "./Icon";
import { Selector } from "@astryxdesign/core/Selector";
import { ErrorText } from "./ErrorText";
import { runsOnClaudeAccount } from "../lib/claudeAgent";
import { planBlock } from "../lib/modelPreferences";
import { blockedNotice, markedLabel } from "../lib/preferenceBlocks";
import { usePreferenceBlocks } from "../hooks/usePreferenceBlocks";

export { runsOnClaudeAccount };

/** The implicit ~/.claude account's id. Tasks store it as an empty field. */
const DEFAULT_ACCOUNT_ID = "default";

/** "" for a task's default account ("default" included), else the trimmed id. */
export function claudeAccountId(id: string | undefined | null): string {
  const value = (id ?? "").trim();
  return value === DEFAULT_ACCOUNT_ID ? "" : value;
}

/** A template's pin: null leaves it unpinned; "default" is a real pin. */
export function claudeAccountPin(id: string | undefined | null): string | null {
  const value = (id ?? "").trim();
  return value || null;
}

/**
 * What an account id means against the installed accounts. "missing" is an id
 * the server no longer knows: a template or kept settings naming it refuse
 * new tasks. "unknown" is an id while the list is still loading or failed, which
 * must never be shown as Default.
 */
export type ClaudeAccountStatus =
  | { state: "default"; account?: ClaudeAccount }
  | { state: "known"; account: ClaudeAccount }
  | { state: "missing"; id: string }
  | { state: "unknown"; id: string };

/** A template has one more state: no pin, so resolution continues. */
export type ClaudeAccountDefaultStatus =
  | { state: "inherit" }
  | ClaudeAccountStatus;

export function claudeAccountStatus(
  id: string | undefined | null,
  accounts: ClaudeAccount[] | undefined,
): ClaudeAccountStatus {
  const value = claudeAccountId(id);
  if (!value) return { state: "default", account: accounts?.find((account) => account.default) };
  if (!accounts) return { state: "unknown", id: value };
  const account = accounts.find((candidate) => !candidate.default && candidate.id === value);
  return account ? { state: "known", account } : { state: "missing", id: value };
}

export function claudeAccountDefaultStatus(
  id: string | undefined | null,
  accounts: ClaudeAccount[] | undefined,
): ClaudeAccountDefaultStatus {
  const pin = claudeAccountPin(id);
  return pin ? claudeAccountStatus(pin, accounts) : { state: "inherit" };
}

/**
 * A Claude account's name. The implicit ~/.claude account is named by the
 * panel, so it translates; the server calls it "Default".
 */
export function claudeAccountName(account: { id: string; label: string }): string {
  return account.id === "default" ? t("claudeAccountField.label.default") : account.label;
}

/** Short label for summaries: "Default", "Work", or the id with a state. */
export function claudeAccountLabel(status: ClaudeAccountStatus): string {
  switch (status.state) {
    case "default":
      return t("claudeAccountField.label.default");
    case "known":
      return status.account.label;
    case "missing":
      return t("claudeAccountField.label.missing", { id: status.id });
    case "unknown":
      return status.id;
  }
}

/** Where an inherited account comes from. */
export interface LayerAccount {
  /** "" when no same-kind layer names an account: the default account. */
  id: string;
  source?: { kind: "template" | "kept"; name: string };
}

/**
 * The Claude account a template or kept settings supply for kind on model. Mirrors
 * the server: only a task on a Claude account takes one, only a layer whose
 * agent_kind is the task's kind counts, the template is asked first, and a
 * layer without an account defers to the next.
 */
export function layerAccountDefault(
  kind: string,
  template: Template | undefined,
  kept: KeptSettings | undefined,
  model?: string,
): LayerAccount {
  if (!runsOnClaudeAccount(kind, model)) return { id: "" };
  if (template?.agent_kind === kind) {
    const id = claudeAccountPin(template.agent_account);
    if (id) return { id, source: { kind: "template", name: template.name } };
  }
  if (kept?.agent_kind === kind) {
    const id = claudeAccountPin(kept.agent_account);
    if (id) return { id, source: { kind: "kept", name: kept.name } };
  }
  return { id: "" };
}

/**
 * Where an inherited account comes from, as the values a message selects on:
 * {sourceKind} template or kept, {sourceName} its name. The message words it
 * ("the template “Nightly”", "the settings kept from Reviewer") inside its
 * sentence.
 */
export function layerSourceValues(source: NonNullable<LayerAccount["source"]> | undefined): {
  sourceKind: string;
  sourceName: string;
} {
  return { sourceKind: source?.kind ?? "", sourceName: source?.name ?? "" };
}

/**
 * Whether a Claude account select earns its place: the task runs on a Claude
 * account, and there is a second account to choose or a value (possibly a
 * removed account) that must stay visible.
 */
export function showClaudeAccountSelect(
  kind: string,
  value: string,
  accounts: ClaudeAccount[] | undefined,
  model?: string,
): boolean {
  if (!runsOnClaudeAccount(kind, model)) return false;
  return Boolean(claudeAccountId(value)) || Boolean(accounts?.some((account) => !account.default));
}

/**
 * Select over the default account plus the additional Claude accounts. Task
 * editors use "" for Default; the template editor sets allowInherit and uses
 * "" for no pin, "default" for an explicit Default pin. A stored id the server
 * no longer knows stays selected as "missing" with a warning, never silently
 * shown as Default; one that cannot be checked yet (list loading or failed)
 * stays selected under its id.
 */
export function ClaudeAccountField({
  value,
  accounts,
  loadError,
  onRetry,
  onChange,
  disabled,
  optional,
  allowInherit = false,
  srLabel = t("claudeAccountField.label"),
  hint,
  missingNote,
  fieldError,
  selectRef,
}: {
  /** Task: "" is Default. Layer with allowInherit: null/"" is no pin. */
  value: string | null | undefined;
  /** undefined while the list is loading or after it failed. */
  accounts: ClaudeAccount[] | undefined;
  loadError?: unknown;
  onRetry?: () => void;
  onChange: (next: string) => void;
  disabled?: boolean;
  optional?: boolean;
  /** Add a no-pin choice and store the explicit Default pin as "default". */
  allowInherit?: boolean;
  srLabel?: string;
  /** Replaces the default hint for a known, default or inherited account. */
  hint?: ReactNode;
  /** What a removed account means here, after "<id> no longer exists." */
  missingNote: ReactNode;
  /** Validation message from the form's submit. */
  fieldError?: string;
  selectRef?: Ref<HTMLButtonElement>;
}): ReactNode {
  const status: ClaudeAccountDefaultStatus = allowInherit
    ? claudeAccountDefaultStatus(value, accounts)
    : claudeAccountStatus(value, accounts);
  const defaultAccount = accounts?.find((account) => account.default);
  const extra = (accounts ?? []).filter((account) => !account.default);
  const current = allowInherit ? claudeAccountPin(value) ?? "" : claudeAccountId(value);
  // Templates belong to no one project's work: what the person
  // blocked for all of theirs is marked.
  const blocks = usePreferenceBlocks();
  const blockOf = (account: string) => planBlock(blocks, { kind: "claude", account });
  const notice =
    status.state === "default" || status.state === "known"
      ? blockedNotice(t("agentAccountFields.option.claude", { name: claudeAccountLabel(status) }), blockOf(claudeAccountId(value)))
      : undefined;

  return (
    <div className="form-field claude-account-field" data-state={status.state}>
      <Selector
        ref={selectRef}
        label={t("claudeAccountField.label")}
        aria-label={srLabel}
        isOptional={optional}
        value={current}
        onChange={(next) => onChange(next)}
        isDisabled={disabled}
        status={
          fieldError
            ? { type: "error", message: fieldError }
            : status.state === "missing"
              ? { type: "warning" }
              : notice
                ? { type: "warning", message: notice }
                : undefined
        }
        options={[
          ...(allowInherit ? [{ value: "", label: t("claudeAccountField.option.inherit") }] : []),
          {
            value: allowInherit ? DEFAULT_ACCOUNT_ID : "",
            label: markedLabel(
              defaultAccount
                ? t("claudeAccountField.option.defaultDir", { dir: defaultAccount.config_dir })
                : t("claudeAccountField.option.default"),
              blockOf(""),
            ),
          },
          ...(status.state === "missing"
            ? [{ value: status.id, label: t("claudeAccountField.option.missing", { id: status.id }) }]
            : []),
          ...(status.state === "unknown" ? [{ value: status.id, label: status.id }] : []),
          ...extra.map((account) => {
            const configLess = !account.config_dir.trim();
            const values = { label: account.label, dir: account.config_dir };
            return {
              value: account.id,
              label: markedLabel(
                account.signed_in
                  ? configLess
                    ? t("claudeAccountField.option.accountConfigLess", values)
                    : t("claudeAccountField.option.account", values)
                  : configLess
                    ? t("claudeAccountField.option.accountConfigLessSignedOut", values)
                    : t("claudeAccountField.option.accountSignedOut", values),
                blockOf(account.id),
              ),
            };
          }),
        ]}
      />
      {status.state === "missing" ? (
        <p className="field-warning claude-account-field__missing" role="status">
          <Icon name="warning" size={13} />
          <span>
            {tRich("claudeAccountField.missing", {
              id: <span className="mono">{status.id}</span>,
              note: missingNote,
            })}
          </span>
        </p>
      ) : (
        <p className="form-hint">
          {hint ??
            (status.state === "known"
              ? status.account.config_dir.trim()
                ? t("claudeAccountField.hint.known", { dir: status.account.config_dir })
                : t("claudeAccountField.hint.configLess")
              : status.state === "unknown"
                ? t("claudeAccountField.hint.unknown")
                : status.state === "inherit"
                  ? t("claudeAccountField.hint.inherit")
                  : t("claudeAccountField.hint.default"))}
        </p>
      )}
      {loadError ? (
        <div className="field-inline-error" role="status">
          <span className="error-sentence">
            {tRich("claudeAccountField.error.load", { error: <ErrorText error={loadError} /> })}
          </span>
          {onRetry ? (
            <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

/**
 * Read-only line for schedules and triggers, which have no account of their
 * own: each run takes the template's account, then the kept settings'.
 */
export function InheritedClaudeAccount({
  kind,
  template,
  kept,
  accounts,
  runs,
}: {
  /** The kind the run resolves to. */
  kind: string;
  template: Template | undefined;
  kept: KeptSettings | undefined;
  accounts: ClaudeAccount[] | undefined;
  /** Who uses the account: a schedule's runs or a trigger's tasks. */
  runs: "scheduled" | "triggered";
}): ReactNode {
  if (kind !== "claude") return null;
  const layer = layerAccountDefault(kind, template, kept);
  const extra = (accounts ?? []).filter((account) => !account.default);
  if (!layer.source) {
    if (!extra.length) return null;
    return (
      <p className="form-hint claude-account-note">
        {t("claudeAccountField.inherited.default", { runs })}
      </p>
    );
  }
  const status = claudeAccountStatus(layer.id, accounts);
  const from = layerSourceValues(layer.source);
  if (status.state === "missing") {
    return (
      <p className="field-warning claude-account-field__missing" role="status">
        <Icon name="warning" size={13} />
        <span>
          {tRich("claudeAccountField.inherited.missing", {
            id: <span className="mono">{status.id}</span>,
            ...from,
            runs,
          })}
        </span>
      </p>
    );
  }
  return (
    <p className="form-hint claude-account-note">
      {tRich("claudeAccountField.inherited.account", {
        runs,
        account: <strong>{claudeAccountLabel(status)}</strong>,
        ...from,
      })}
    </p>
  );
}
