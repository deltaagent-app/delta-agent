import { useEffect, useId, useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { FieldLabel } from "@astryxdesign/core/Field";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "../lib/astryx";
import {
  errorCode,
  errorMessage,
  getProjectCostStatus,
  getSettings,
  listAgentBilling,
  listClaudeAccounts,
  listProjects,
  setProjectCostPolicy,
  type ProjectCostStatus,
  type ProjectCostUpdate,
} from "../lib/api";
import { agentLabel, formatCost, formatDate, localNumberMarks } from "../lib/format";
import { t, tRich } from "../i18n";
import { centsText, parseCents } from "../lib/money";
import { useApi } from "../hooks/useApi";
import { Link } from "../lib/router";
import { showSetting, useSettingLink } from "../lib/settingLinks";
import { accountKey, planLabel, SETTINGS_BILLING } from "./AgentBillingSettings";
import { claudeAccountName } from "./ClaudeAccountField";
import { SkeletonRows } from "./Skeleton";
import { ErrorText } from "./ErrorText";

interface Option {
  value: string;
  label: string;
}

function Allowlist({
  label,
  options,
  value,
  onChange,
  busy,
}: {
  label: string;
  options: Option[];
  value: string[] | null;
  onChange: (value: string[] | null) => void;
  busy: boolean;
}): ReactNode {
  const available = options.map((option) => option.value);
  const unavailable = value?.filter((item) => !available.includes(item)) ?? [];
  return (
    <div className="cost-policy__allowlist">
      <CheckboxInput
        label={label}
        value={value !== null}
        onChange={(restricted) => onChange(restricted ? available : null)}
        isDisabled={busy}
      />
      {value !== null ? (
        <CheckboxList label={t("projectCost.allow")} value={value} onChange={onChange} isDisabled={busy}>
          {options.map((option) => <CheckboxListItem key={option.value} {...option} />)}
          {unavailable.map((item) => (
            <CheckboxListItem key={item} value={item} label={t("projectCost.unavailable", { name: item })} />
          ))}
        </CheckboxList>
      ) : null}
    </div>
  );
}

/** The plans whose extra usage the project's tasks may spend; none by default. */
function ExtraUsage({
  plans,
  value,
  onChange,
  busy,
}: {
  plans: Option[];
  value: string[];
  onChange: (value: string[]) => void;
  busy: boolean;
}): ReactNode {
  const unavailable = value.filter((item) => !plans.some((plan) => plan.value === item));
  return (
    <CheckboxList
      label={t("projectCost.extraUsage")}
      description={t("projectCost.extraUsageHint")}
      value={value}
      onChange={onChange}
      isDisabled={busy}
    >
      {plans.map((plan) => <CheckboxListItem key={plan.value} {...plan} />)}
      {unavailable.map((item) => (
        <CheckboxListItem key={item} value={item} label={t("projectCost.unavailable", { name: item })} />
      ))}
    </CheckboxList>
  );
}

interface PolicyDraft {
  revision: number;
  limit: string;
  taskLimit: string;
  allowedKinds: string[] | null;
  allowedAccounts: string[] | null;
  /** accountKey of each plan. */
  extraUsage: string[];
}

function PolicyForm({
  status,
  kinds,
  accounts,
  plans,
  onSaved,
  refresh,
}: {
  status: ProjectCostStatus;
  kinds: Option[];
  accounts: Option[];
  plans: Option[];
  onSaved: (update: ProjectCostUpdate) => void;
  refresh: () => void;
}): ReactNode {
  const restrictionsId = useId();
  const [draft, setDraft] = useState<PolicyDraft | null>(null);
  const [busy, setBusy] = useState(false);
  const [savedRevision, setSavedRevision] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [conflict, setConflict] = useState(false);

  const marks = localNumberMarks();
  const current = draft ?? {
    revision: status.revision,
    limit: centsText(status.monthly_limit_cents, marks),
    taskLimit: centsText(status.task_limit_cents, marks),
    allowedKinds: status.allowed_agent_kinds,
    allowedAccounts: status.allowed_claude_accounts,
    extraUsage: (status.extra_usage ?? []).map(accountKey),
  };
  const { limit, taskLimit, allowedKinds, allowedAccounts, extraUsage } = current;
  const stale = draft !== null && draft.revision !== status.revision;

  function edit(changes: Partial<Omit<PolicyDraft, "revision">>) {
    setDraft({ ...current, ...changes });
    setSavedRevision(null);
    setError(null);
  }

  const reset = formatDate(status.resets_at, { dateStyle: "medium", timeZone: "UTC" });
  const midnight = formatDate(Date.UTC(2024, 0, 1), { hour: "2-digit", minute: "2-digit", timeZone: "UTC" });

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy || stale || conflict || draft === null) return;
    const cents = parseCents(limit, marks);
    const taskCents = parseCents(taskLimit, marks);
    if (cents === undefined || taskCents === undefined) {
      setError(t("projectCost.error.amount"));
      return;
    }
    if (taskCents === 0) {
      setError(t("projectCost.error.taskMinimum", { minimum: formatCost(0.01) }));
      return;
    }
    setBusy(true);
    setSavedRevision(null);
    setError(null);
    try {
      const update = {
        revision: draft.revision,
        monthly_limit_cents: cents,
        task_limit_cents: taskCents,
        allowed_agent_kinds: allowedKinds,
        allowed_claude_accounts: allowedAccounts,
        extra_usage: extraUsage.map((key) => {
          const split = key.indexOf(":");
          return { kind: key.slice(0, split), account: key.slice(split + 1) };
        }),
      };
      await setProjectCostPolicy(status.project_id, update);
      const saved = { ...update, revision: update.revision + 1 };
      onSaved(saved);
      setDraft(null);
      setSavedRevision(saved.revision);
    } catch (saveError) {
      if (errorCode(saveError) === "project_cost_policy_changed") {
        setConflict(true);
        refresh();
      } else {
        setError(errorMessage(saveError));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="cost-policy__groups" onSubmit={(event) => void submit(event)}>
      <p className="cost-policy__spend">
        {tRich("projectCost.spent", {
          spent: (text) => <strong className="mono">{text}</strong>,
          amount: formatCost(status.spent_usd),
        })}
        <span>{t("projectCost.resets", { date: reset, time: midnight })}</span>
        {status.subscription_usd > 0 ? (
          <span>
            {tRich("projectCost.subscriptionNotCounted", {
              amount: <span className="mono">{formatCost(status.subscription_usd)}</span>,
            })}
          </span>
        ) : null}
      </p>
      <div className="cost-policy__form field-row">
        <TextInput
          label={t("projectCost.field.monthly")}
          description={t("projectCost.field.monthlyHint")}
          value={limit}
          onChange={(value) => edit({ limit: value })}
          isDisabled={busy}
        />
        <TextInput
          label={t("projectCost.field.task")}
          description={t("projectCost.field.taskHint")}
          value={taskLimit}
          onChange={(value) => edit({ taskLimit: value })}
          isDisabled={busy}
        />
      </div>
      <div className="cost-policy__restrictions" role="group" aria-labelledby={restrictionsId}>
        <FieldLabel label={t("projectCost.restrictions")} inputID="" labelID={restrictionsId} isGroupLabel />
        <div className="setting-anchor" data-setting="allowed_agent_kinds">
          <Allowlist label={t("projectCost.restrictKinds")} options={kinds} value={allowedKinds}
            onChange={(value) => edit({ allowedKinds: value })} busy={busy} />
        </div>
        <div className="setting-anchor" data-setting="allowed_claude_accounts">
          <Allowlist label={t("projectCost.restrictAccounts")} options={accounts} value={allowedAccounts}
            onChange={(value) => edit({ allowedAccounts: value })} busy={busy} />
        </div>
      </div>
      <div className="setting-anchor" data-setting="extra_usage">
        <ExtraUsage plans={plans} value={extraUsage}
          onChange={(value) => edit({ extraUsage: value })} busy={busy} />
      </div>
      <div className="cost-policy__actions">
        <Button
          type="submit"
          variant="primary"
          label={busy ? t("common.saving") : t("projectCost.save")}
          isDisabled={busy || draft === null || stale || conflict}
        />
        {savedRevision === status.revision ? <span role="status">{t("projectCost.saved")}</span> : null}
        {error ? <span className="form-error-banner" role="alert"><ErrorText message={error} /></span> : null}
        {stale || conflict ? (
          <span className="form-error-banner" role="alert">
            {stale ? t("projectCost.changedElsewhere") : t("projectCost.changedRefreshing")}
          </span>
        ) : null}
        {stale ? (
          <Button size="sm" label={t("common.discardAndLoadLatest")} isDisabled={busy} onClick={() => {
            setDraft(null);
            setConflict(false);
            setError(null);
          }} />
        ) : null}
      </div>
    </form>
  );
}

export function ProjectCostControls({ refreshKey }: { refreshKey: number }): ReactNode {
  // A link to one of these settings chooses its project and shows the field.
  const { link, done } = useSettingLink();
  const [selectedId, setSelectedId] = useState(link?.project ?? "");
  const projects = useApi((signal) => listProjects(false, signal), []);
  const settings = useApi(getSettings, []);
  const accounts = useApi(listClaudeAccounts, []);
  const plans = useApi(listAgentBilling, []);
  const options = (projects.data?.projects ?? [])
    .filter((project) => !project.archived)
    .map((project) => ({ value: project.id, label: project.name }));
  const projectId = options.some((option) => option.value === selectedId)
    ? selectedId
    : options[0]?.value ?? "";
  const policy = useApi(
    (signal) => getProjectCostStatus(projectId, signal),
    [refreshKey],
    { enabled: projectId !== "", scope: projectId, pollMs: 60_000 },
  );
  const error = projects.error ?? settings.error ?? accounts.error ?? plans.error ?? policy.error;
  const loading = projects.loading || settings.loading || accounts.loading || plans.loading || policy.loading;
  const shown = Boolean(policy.data && settings.data && accounts.data && plans.data);
  useEffect(() => {
    if (!link || !shown) return;
    showSetting(link.setting);
    done();
  }, [link, shown, done]);

  return (
    <section className="section cost-policy" aria-labelledby="cost-policy-heading">
      <div className="section__head">
        <div>
          <h2 className="section__title" id="cost-policy-heading">{t("projectCost.title")}</h2>
          <p className="page__subtitle">{t("projectCost.subtitle")}</p>
        </div>
      </div>
      {options.length > 0 ? (
        <Selector
          label={t("projectCost.project")}
          value={projectId}
          onChange={setSelectedId}
          options={options}
        />
      ) : null}
      {error ? (
        <div className="cost-policy__actions" role="status">
          <ErrorText error={error} />
          <Button size="sm" label={t("common.retry")} onClick={() => {
            projects.refresh();
            settings.refresh();
            accounts.refresh();
            plans.refresh();
            policy.refresh();
          }} />
        </div>
      ) : null}
      {policy.data && settings.data && accounts.data && plans.data ? (
        <PolicyForm key={projectId} status={policy.data}
          kinds={settings.data.allowed_agents.map((kind) => ({ value: kind, label: agentLabel(kind) }))}
          accounts={accounts.data.accounts.map((account) => ({ value: account.id, label: claudeAccountName(account) }))}
          plans={plans.data.accounts.map((plan) => ({ value: accountKey(plan), label: planLabel(plan) }))}
          refresh={policy.refresh}
          onSaved={(saved) => {
            policy.setData((current) =>
              current?.project_id === projectId && current.revision < saved.revision
                ? { ...current, ...saved }
                : current,
            );
            policy.refresh();
          }} />
      ) : loading ? (
        <SkeletonRows rows={3} />
      ) : !error && options.length === 0 ? (
        <p>{t("projectCost.noProjects")}</p>
      ) : null}
      {policy.data ? (
        <p className="page__subtitle">
          {tRich("projectCost.footnote", {
            billing: (text) => <Link to={SETTINGS_BILLING}>{text}</Link>,
          })}
        </p>
      ) : null}
    </section>
  );
}
