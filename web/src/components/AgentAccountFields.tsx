import type { ReactNode, Ref } from "react";
import {
  type AgentAccount,
  type AgentInfo,
} from "../lib/api";
import {
  agentAccountKey,
  agentAccountLabel,
  agentAccountRef,
  agentAccountRefLabel,
  findAgentAccount,
  parseAgentAccountKey,
  platformsForAccount,
  visibleAgentAccounts,
  type AgentAccountRef,
} from "../lib/agentAccounts";
import { agentLabel } from "../lib/format";
import { planBlock } from "../lib/modelPreferences";
import { blockedNotice, markedLabel } from "../lib/preferenceBlocks";
import { usePreferenceBlocks } from "../hooks/usePreferenceBlocks";
import { t, tRich } from "../i18n";
import { PlainButton } from "../lib/astryx";
import { Icon } from "./Icon";
import { ErrorText } from "./ErrorText";
import { Selector } from "@astryxdesign/core/Selector";

/**
 * The account and platform pickers of a task. The account is the
 * subscription or login a person chooses; the platform is a per-task
 * override of the account's default platform from Settings. Accounts with no
 * installed compatible platform are hidden, while a selected account that
 * disappeared stays visible with a warning.
 */
export function AgentAccountFields({
  accounts,
  agents,
  account,
  platform,
  onAccountChange,
  onPlatformChange,
  disabled,
  optional,
  loadError,
  onRetry,
  accountRef,
  fieldError,
  accountLabel,
  platformLabel,
  labelHidden = false,
  platformInclude = [],
  hint,
  missingNote,
  className,
  projectId,
}: {
  /** GET /api/agent-accounts; undefined while loading or after a failure. */
  accounts: AgentAccount[] | undefined;
  /** The configured agents with their installed flags. */
  agents: AgentInfo[];
  account: AgentAccountRef;
  platform: string;
  onAccountChange: (next: AgentAccountRef) => void;
  onPlatformChange: (kind: string) => void;
  disabled?: boolean;
  optional?: boolean;
  loadError?: unknown;
  onRetry?: () => void;
  accountRef?: Ref<HTMLButtonElement>;
  /** Validation message from the form's submit. */
  fieldError?: string;
  accountLabel?: string;
  platformLabel?: string;
  labelHidden?: boolean;
  /** Platform(s) to keep in the options even when uninstalled or disabled. */
  platformInclude?: string[];
  /** Hint under the pickers. */
  hint?: ReactNode;
  /** What a missing account means here, after it is named as gone. */
  missingNote?: ReactNode;
  className?: string;
  /** Project of the task, which the person's blocks may be for. */
  projectId?: string;
}): ReactNode {
  const blocks = usePreferenceBlocks(projectId);
  const ref = agentAccountRef(account.kind, account.account);
  const selectedAccount = accounts ? findAgentAccount(accounts, ref) : undefined;
  const missing = Boolean(accounts && ref.kind && !selectedAccount);
  const visible = accounts ? visibleAgentAccounts(accounts, agents, platformInclude) : [];
  const listed =
    selectedAccount && !visible.some((item) => agentAccountKey(agentAccountRef(item.kind, item.account)) === agentAccountKey(ref))
      ? [...visible, selectedAccount]
      : visible;
  const options = listed.map((item) => ({
    value: agentAccountKey(agentAccountRef(item.kind, item.account)),
    label: markedLabel(agentAccountLabel(item), planBlock(blocks, item)),
  }));
  if (accounts === undefined && ref.kind) {
    options.push({ value: agentAccountKey(ref), label: agentAccountRefLabel(ref) });
  }
  if (missing) {
    options.push({
      value: agentAccountKey(ref),
      label: t("agentAccountFields.option.missing", { label: agentAccountRefLabel(ref) }),
    });
  }
  const accountValue = ref.kind ? agentAccountKey(ref) : "";
  const platformKinds = platformsForAccount(selectedAccount, ref, agents, platformInclude);
  if (ref.kind && platform && !platformKinds.includes(platform)) platformKinds.push(platform);
  const platformName = (kind: string) =>
    agents.find((agent) => agent.kind === kind)?.label || agentLabel(kind);
  const accountFieldLabel = accountLabel ?? t("agentAccountFields.account.label");
  const platformFieldLabel = platformLabel ?? t("agentAccountFields.platform.label");
  const missingLabel = missing ? agentAccountRefLabel(ref) : "";
  const notice = selectedAccount && blockedNotice(agentAccountLabel(selectedAccount), planBlock(blocks, ref));

  return (
    <div className={`agent-account-fields ${className ?? ""}`.trim()}>
      <div className="form-grid">
        <Selector
          ref={accountRef}
          label={accountFieldLabel}
          isLabelHidden={labelHidden}
          isOptional={optional}
          value={accountValue}
          placeholder={t("agentAccountFields.account.placeholder")}
          isLoading={accounts === undefined && !loadError}
          onChange={(next) => {
            const parsed = parseAgentAccountKey(next);
            if (parsed) onAccountChange(parsed);
          }}
          isDisabled={disabled || accounts === undefined}
          status={
            fieldError
              ? { type: "error", message: fieldError }
              : missing
                ? { type: "warning" }
                : notice
                  ? { type: "warning", message: notice }
                  : undefined
          }
          options={options}
        />
        <Selector
          label={platformFieldLabel}
          isLabelHidden={labelHidden}
          value={platform}
          placeholder={t("agentAccountFields.platform.placeholder")}
          onChange={(next) => onPlatformChange(next)}
          isDisabled={disabled || !ref.kind || platformKinds.length === 0}
          options={platformKinds.map((kind) => ({ value: kind, label: platformName(kind) }))}
        />
      </div>
      {missing ? (
        <p className="field-warning claude-account-field__missing" role="status">
          <Icon name="warning" size={13} />
          <span>
            {tRich("agentAccountFields.missing", {
              name: <span className="mono">{missingLabel}</span>,
              note: missingNote ?? t("agentAccountFields.missing.note"),
            })}
          </span>
        </p>
      ) : hint ? (
        <p className="form-hint">{hint}</p>
      ) : null}
      {loadError ? (
        <div className="field-inline-error" role="status">
          <span className="error-sentence">
            {tRich("agentAccountFields.error.load", { error: <ErrorText error={loadError} /> })}
          </span>
          {onRetry ? (
            <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
