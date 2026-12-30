import { useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import {
  agentSupportsModel,
  errorMessage,
  listAgentAccounts,
  setAgentAccountDefault,
  type AgentAccount,
  type AgentInfo,
  type AgentPlatform,
} from "../lib/api";
import {
  accountModelRule,
  accountRefOf,
  agentAccountLabel,
  claudeModelAccountFor,
  modelRuleProblem,
  modelRuleProblemMessage,
} from "../lib/agentAccounts";
import { agentLabel } from "../lib/format";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { useServerEvents } from "../lib/serverEvents";
import { PlainButton } from "../lib/astryx";
import { AgentBadge } from "./AgentBadge";
import { AgentModelFields, agentModelSummary } from "./AgentModelFields";
import { Skeleton } from "./Skeleton";

function accountKey(account: AgentAccount): string {
  return `${account.kind}:${account.account}`;
}

/** The model and effort an account's new tasks start with, saved together. */
function ModelEditor({
  account,
  agent,
  onSaved,
  onClose,
}: {
  account: AgentAccount;
  agent: AgentInfo;
  onSaved: (saved: AgentAccount) => void;
  onClose: () => void;
}): ReactNode {
  const [value, setValue] = useState({
    model: account.default_model ?? "",
    effort: account.default_effort ?? "",
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const ref = accountRefOf(account);
  const rule = accountModelRule(account.default_agent_kind, ref);

  const save = async (event: FormEvent) => {
    event.preventDefault();
    if (busy) return;
    const model = value.model.trim();
    // Both empty means no default, also where a task itself needs a model.
    if ((model || value.effort) && modelRuleProblem(rule, model)) {
      setError(modelRuleProblemMessage(rule, model));
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      onSaved(
        await setAgentAccountDefault({
          kind: ref.kind,
          account: ref.account,
          default_agent_kind: account.default_agent_kind,
          default_model: model,
          default_effort: value.effort,
        }),
      );
      onClose();
    } catch (saveError) {
      setError(errorMessage(saveError));
      setBusy(false);
    }
  };

  return (
    <form
      className="account-default__editor"
      aria-label={t("agentAccountDefaults.model.form", { account: agentAccountLabel(account) })}
      onSubmit={(event) => void save(event)}
      noValidate
    >
      <AgentModelFields
        paidBy={ref}
        agent={agent}
        account={claudeModelAccountFor(account.default_agent_kind, ref, false)}
        modelRule={{ ...rule, required: false }}
        fieldError={error}
        value={value}
        onChange={(next) => {
          setValue(next);
          setError(undefined);
        }}
        disabled={busy}
      />
      <div className="account-default__actions">
        <Button
          label={busy ? t("common.saving") : t("common.save")}
          type="submit"
          size="sm"
          variant="primary"
          isDisabled={busy}
        />
        <Button
          label={t("common.cancel")}
          size="sm"
          variant="ghost"
          isDisabled={busy}
          onClick={onClose}
        />
      </div>
    </form>
  );
}

function DefaultRow({
  account,
  agent,
  editable,
  restriction,
  platformName,
  onSaved,
}: {
  account: AgentAccount;
  /** The account's default platform, for what its models support. */
  agent: AgentInfo | undefined;
  editable: boolean;
  restriction?: string;
  platformName: (kind: string) => string;
  onSaved: (saved: AgentAccount) => void;
}): ReactNode {
  const [error, setError] = useState<string | null>(null);
  const [editing, setEditing] = useState(false);
  const label = agentAccountLabel(account);
  const single = account.agent_kinds.length <= 1;
  const summary = agentModelSummary(account.default_model, account.default_effort);
  return (
    <div className="settings-row">
      <dt>
        <AgentBadge kind={account.kind} label={label} />
      </dt>
      <dd>
        <div className="settings-row__stack settings-row__stack--wrap">
        <Selector
          label={t("agentAccountDefaults.row.label", { account: label })}
          isLabelHidden
          size="sm"
          value={account.default_agent_kind}
          options={account.agent_kinds.map((kind) => ({
            value: kind,
            label: platformName(kind),
          }))}
          isDisabled={!editable || single}
          disabledMessage={!editable ? restriction : undefined}
          onChange={() => setError(null)}
          changeAction={async (value) => {
            try {
              const saved = await setAgentAccountDefault({
                ...accountRefOf(account),
                default_agent_kind: value,
              });
              setEditing(false);
              onSaved(saved);
            } catch (saveError) {
              setError(errorMessage(saveError));
            }
          }}
          status={error ? { type: "error", message: error } : undefined}
        />
        {agentSupportsModel(agent) ? (
          <>
            <span className={summary ? "mono" : "meta-muted"}>
              {summary || t("agentAccountDefaults.model.none")}
            </span>
            {editable && !editing ? (
              <PlainButton
                label={t("agentAccountDefaults.model.edit", { account: label })}
                className="link-button"
                onClick={() => setEditing(true)}
              >
                {t("common.edit")}
              </PlainButton>
            ) : null}
          </>
        ) : null}
        </div>
        {editing && agent && agentSupportsModel(agent) ? (
          <ModelEditor
            key={account.default_agent_kind}
            account={account}
            agent={agent}
            onSaved={onSaved}
            onClose={() => setEditing(false)}
          />
        ) : null}
      </dd>
    </div>
  );
}

/**
 * Settings › Subscriptions › Advanced › Account defaults. Each account's default
 * platform, model and effort are what a new task on that account starts with;
 * a template or the task itself may override them.
 */
export function AgentAccountDefaults({
  refreshKey,
  editable,
  restriction,
  platforms,
  agents,
}: {
  refreshKey: string;
  editable: boolean;
  restriction?: string;
  /** GET /api/agents platforms, for platform names. */
  platforms?: AgentPlatform[];
  /** GET /api/agents agents, for custom platform names. */
  agents?: AgentInfo[];
}): ReactNode {
  const accountsApi = useApi((signal) => listAgentAccounts(signal), [refreshKey]);
  const { refresh, setData } = accountsApi;
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") refresh();
  });
  const accounts = accountsApi.data?.accounts ?? [];
  const platformName = (kind: string) =>
    platforms?.find((platform) => platform.kind === kind)?.label ??
    agents?.find((agent) => agent.kind === kind)?.label ??
    agentLabel(kind);

  return (
    <div id="account-defaults" className="settings-anchor">
      <h3 className="settings-subhead" id="settings-account-defaults">
        {t("agentAccountDefaults.title")}
      </h3>
      <p className="settings-note">{t("agentAccountDefaults.note")}</p>
      {accountsApi.loading && !accountsApi.data ? (
        <div className="settings-rows settings-rows--loading" aria-hidden="true">
          <Skeleton width="58%" height={12} />
          <Skeleton width="76%" height={11} />
        </div>
      ) : accountsApi.data ? (
        accounts.length ? (
          <dl className="settings-rows">
            {accounts.map((account) => (
              <DefaultRow
                key={accountKey(account)}
                account={account}
                agent={agents?.find((item) => item.kind === account.default_agent_kind)}
                editable={editable}
                restriction={restriction}
                platformName={platformName}
                onSaved={(saved) =>
                  setData((current) =>
                    current
                      ? {
                          accounts: current.accounts.map((item) =>
                            accountKey(item) === accountKey(saved) ? saved : item,
                          ),
                        }
                      : current,
                  )
                }
              />
            ))}
          </dl>
        ) : (
          <p className="settings-empty">{t("agentAccountDefaults.empty")}</p>
        )
      ) : (
        <div className="field-inline-error" role="status">
          <span>{t("agentAccountDefaults.error.load")}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={refresh} />
        </div>
      )}
    </div>
  );
}
