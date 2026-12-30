import { useState, type ReactNode } from "react";
import { Selector } from "@astryxdesign/core/Selector";
import {
  errorMessage,
  listAgentBilling,
  setAgentBilling,
  type AgentBilling,
  type BillingMode,
} from "../lib/api";
import { t } from "../i18n";
import { claudeAccountName } from "./ClaudeAccountField";
import { useApi } from "../hooks/useApi";
import { useServerEvents } from "../lib/serverEvents";
import { PlainButton } from "../lib/astryx";
import { AgentBadge } from "./AgentBadge";
import { Skeleton } from "./Skeleton";

/** Where Settings shows the billing modes; spend controls link here. */
export const SETTINGS_BILLING = "/settings#billing";

function billingOptions() {
  return [
    {
      value: "subscription",
      label: t("agentBillingSettings.option.subscription.label"),
      description: t("agentBillingSettings.option.subscription.description"),
    },
    {
      value: "api_key",
      label: t("agentBillingSettings.option.apiKey.label"),
      description: t("agentBillingSettings.option.apiKey.description"),
    },
  ];
}

export function accountKey(account: Pick<AgentBilling, "kind" | "account">): string {
  return `${account.kind}:${account.account}`;
}

/** A plan's name: a Claude account says it is Claude's. */
export function planLabel(account: AgentBilling): string {
  return account.kind === "claude"
    ? `Claude · ${claudeAccountName({ id: account.account, label: account.label })}`
    : account.label;
}

function BillingRow({
  account,
  onSaved,
}: {
  account: AgentBilling;
  onSaved: (saved: AgentBilling) => void;
}): ReactNode {
  const [error, setError] = useState<string | null>(null);
  const label = planLabel(account);
  return (
    <div className="settings-row">
      <dt>
        <AgentBadge kind={account.kind} label={label} />
      </dt>
      <dd className="settings-row__stack settings-billing__row">
        <Selector
          label={t("agentBillingSettings.row.label", { account: label })}
          isLabelHidden
          size="sm"
          value={account.billing || undefined}
          placeholder={t("agentBillingSettings.row.placeholder")}
          options={billingOptions()}
          onChange={() => setError(null)}
          changeAction={async (value) => {
            try {
              onSaved(
                await setAgentBilling({
                  kind: account.kind,
                  account: account.account,
                  billing: value as BillingMode,
                }),
              );
            } catch (saveError) {
              setError(errorMessage(saveError));
            }
          }}
          status={error ? { type: "error", message: error } : undefined}
        />
        {account.plan ? (
          <span className="tag-chip" title={t("agentBillingSettings.row.planTitle")}>
            {t("agentBillingSettings.row.plan", { plan: account.plan })}
          </span>
        ) : null}
      </dd>
    </div>
  );
}

/**
 * How each agent account is billed. Spend limits (budgets and the task limit)
 * count only API-key work; an account with no mode counts like an API key.
 */
export function AgentBillingSettings({ refreshKey }: { refreshKey: string }): ReactNode {
  const billing = useApi((signal) => listAgentBilling(signal), [refreshKey]);
  const { refresh, setData } = billing;
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") refresh();
  });
  const accounts = billing.data?.accounts ?? [];

  return (
    <div id="billing" className="settings-anchor">
      <h3 className="settings-subhead" id="settings-billing">
        {t("agentBillingSettings.title")}
      </h3>
      <p className="settings-note">
        {t("agentBillingSettings.note")}
      </p>
      {billing.loading && !billing.data ? (
        <div className="settings-rows settings-rows--loading" aria-hidden="true">
          <Skeleton width="58%" height={12} />
          <Skeleton width="76%" height={11} />
        </div>
      ) : billing.data ? (
        accounts.length ? (
          <dl className="settings-rows">
            {accounts.map((account) => (
              <BillingRow
                key={accountKey(account)}
                account={account}
                onSaved={(saved) =>
                  setData((current) =>
                    current
                      ? {
                          accounts: current.accounts.map((item) =>
                            accountKey(item) === accountKey(saved) ? { ...item, ...saved } : item,
                          ),
                        }
                      : current,
                  )
                }
              />
            ))}
          </dl>
        ) : (
          <p className="settings-empty">{t("agentBillingSettings.empty")}</p>
        )
      ) : (
        <div className="field-inline-error" role="status">
          <span>{t("agentBillingSettings.error.load")}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={refresh} />
        </div>
      )}
    </div>
  );
}
