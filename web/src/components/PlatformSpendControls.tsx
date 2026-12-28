import { isAdmin, useViewer } from "../lib/viewer";
import { useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import {
  errorCode,
  errorMessage,
  getSpendStatus,
  setSpendPolicy,
  type SpendPolicyUpdate,
  type SpendStatus,
} from "../lib/api";
import { formatCost, formatPercent, localNumberMarks } from "../lib/format";
import { t, tRich, type MessageKey } from "../i18n";
import { centsText, parseCents, spentPercent } from "../lib/money";
import { useApi } from "../hooks/useApi";
import { Link } from "../lib/router";
import { SETTINGS_BILLING } from "./AgentBillingSettings";
import { Icon } from "./Icon";
import { SkeletonRows } from "./Skeleton";
import { ErrorText } from "./ErrorText";

/** One budget and what it is measured against. */
interface Budget {
  key: string;
  label: string;
  spent: number;
  limitCents: number | null;
  /** The callout's sentence once it is reached: the budget and what waits. */
  reached: MessageKey;
}

function budgets(status: SpendStatus): Budget[] {
  return [
    {
      key: "day",
      label: t("spendLimits.budget.day"),
      spent: status.spent_today_usd,
      limitCents: status.daily_limit_cents,
      reached: "spendLimits.callout.reachedDay",
    },
    {
      key: "month",
      label: t("spendLimits.budget.month"),
      spent: status.spent_month_usd,
      limitCents: status.monthly_limit_cents,
      reached: "spendLimits.callout.reachedMonth",
    },
    {
      key: "automation",
      label: t("spendLimits.budget.automation"),
      spent: status.automation_spent_today_usd,
      limitCents: status.automation_daily_limit_cents,
      reached: "spendLimits.callout.reachedAutomation",
    },
  ];
}

type BudgetState = "none" | "ok" | "warning" | "reached";

function budgetState(budget: Budget, alertPercent: number | null): BudgetState {
  if (budget.limitCents === null) return "none";
  const used = spentPercent(budget.spent, budget.limitCents);
  if (used >= 100) return "reached";
  if (alertPercent !== null && used >= alertPercent) return "warning";
  return "ok";
}

function BudgetLine({ budget, state }: { budget: Budget; state: BudgetState }): ReactNode {
  return (
    <li className="spend-budget" data-state={state}>
      <span className="spend-budget__label">{budget.label}</span>
      <span className="spend-budget__value">
        {state === "warning" || state === "reached" ? <Icon name="warning" size={13} /> : null}
        <strong className="mono">{formatCost(budget.spent)}</strong>
        <span>
          {budget.limitCents === null
            ? t("spendLimits.budget.noLimit")
            : tRich("spendLimits.budget.ofLimit", {
                limit: <span className="mono">{formatCost(budget.limitCents / 100)}</span>,
                state: state === "reached" ? "reached" : "used",
                percent: formatPercent(spentPercent(budget.spent, budget.limitCents)),
              })}
        </span>
      </span>
    </li>
  );
}

/** The caution shown while a budget is near or at its limit. */
function BudgetCallout({ status }: { status: SpendStatus }): ReactNode {
  const flagged = budgets(status)
    .map((budget) => ({ budget, state: budgetState(budget, status.alert_percent) }))
    .filter(({ state }) => state === "warning" || state === "reached");
  if (flagged.length === 0) return null;
  const reached = flagged.some(({ state }) => state === "reached");
  return (
    <div className="callout callout--warning" role="note">
      <Icon name="warning" size={14} />
      <div className="callout__body">
        <p className="callout__title">
          {reached ? t("spendLimits.callout.titleReached") : t("spendLimits.callout.titleClose")}
        </p>
        <p className="callout__text">
          {[
            ...flagged.map(({ budget, state }) =>
              state === "reached"
                ? t(budget.reached)
                : t("spendLimits.callout.used", {
                    budget: budget.label,
                    percent: formatPercent(spentPercent(budget.spent, budget.limitCents ?? 0)),
                  }),
            ),
            t("spendLimits.callout.runningContinues"),
          ].join(" ")}
        </p>
      </div>
    </div>
  );
}

interface SpendDraft {
  revision: number;
  daily: string;
  monthly: string;
  automation: string;
  task: string;
  alert: string;
}

function draftOf(status: SpendStatus): SpendDraft {
  const marks = localNumberMarks();
  return {
    revision: status.revision,
    daily: centsText(status.daily_limit_cents, marks),
    monthly: centsText(status.monthly_limit_cents, marks),
    automation: centsText(status.automation_daily_limit_cents, marks),
    task: centsText(status.task_limit_cents, marks),
    alert: status.alert_percent === null ? "" : String(status.alert_percent),
  };
}

/** Reads a draft into a policy update, or an error to show. */
function readDraft(draft: SpendDraft): SpendPolicyUpdate | string {
  const marks = localNumberMarks();
  const daily = parseCents(draft.daily, marks);
  const monthly = parseCents(draft.monthly, marks);
  const automation = parseCents(draft.automation, marks);
  const task = parseCents(draft.task, marks);
  if (daily === undefined || monthly === undefined || automation === undefined || task === undefined) {
    return t("spendLimits.error.amount");
  }
  if (task === 0) return t("spendLimits.error.taskMinimum", { minimum: formatCost(0.01) });
  const alertText = draft.alert.trim();
  let alert: number | null = null;
  if (alertText !== "") {
    alert = Number(alertText);
    if (!/^\d+$/.test(alertText) || alert < 1 || alert > 99) {
      return t("spendLimits.error.alert");
    }
  }
  return {
    revision: draft.revision,
    daily_limit_cents: daily,
    monthly_limit_cents: monthly,
    automation_daily_limit_cents: automation,
    task_limit_cents: task,
    alert_percent: alert,
  };
}

function SpendForm({
  status,
  onSaved,
  refresh,
}: {
  status: SpendStatus;
  onSaved: (update: SpendPolicyUpdate) => void;
  refresh: () => void;
}): ReactNode {
  const [draft, setDraft] = useState<SpendDraft | null>(null);
  const [busy, setBusy] = useState(false);
  const [savedRevision, setSavedRevision] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [conflict, setConflict] = useState(false);
  const current = draft ?? draftOf(status);
  const stale = draft !== null && draft.revision !== status.revision;

  function edit(changes: Partial<Omit<SpendDraft, "revision">>) {
    setDraft({ ...current, ...changes });
    setSavedRevision(null);
    setError(null);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy || stale || conflict || draft === null) return;
    const update = readDraft(draft);
    if (typeof update === "string") {
      setError(update);
      return;
    }
    setBusy(true);
    setSavedRevision(null);
    setError(null);
    try {
      await setSpendPolicy(update);
      const saved = { ...update, revision: update.revision + 1 };
      onSaved(saved);
      setDraft(null);
      setSavedRevision(saved.revision);
    } catch (saveError) {
      if (errorCode(saveError) === "spend_policy_changed") {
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
    <form className="cost-policy__form field-row" onSubmit={(event) => void submit(event)}>
      <TextInput
        label={t("spendLimits.field.daily")}
        description={t("spendLimits.field.dailyHint")}
        value={current.daily}
        onChange={(value) => edit({ daily: value })}
        isDisabled={busy}
      />
      <TextInput
        label={t("spendLimits.field.monthly")}
        description={t("spendLimits.field.monthlyHint")}
        value={current.monthly}
        onChange={(value) => edit({ monthly: value })}
        isDisabled={busy}
      />
      <TextInput
        label={t("spendLimits.field.automation")}
        description={t("spendLimits.field.automationHint")}
        value={current.automation}
        onChange={(value) => edit({ automation: value })}
        isDisabled={busy}
      />
      <TextInput
        label={t("spendLimits.field.task")}
        description={t("spendLimits.field.taskHint")}
        value={current.task}
        onChange={(value) => edit({ task: value })}
        isDisabled={busy}
      />
      <TextInput
        label={t("spendLimits.field.alert")}
        description={t("spendLimits.field.alertHint")}
        value={current.alert}
        onChange={(value) => edit({ alert: value })}
        isDisabled={busy}
      />
      <div className="cost-policy__actions">
        <Button
          type="submit"
          variant="primary"
          label={busy ? t("common.saving") : t("spendLimits.save")}
          isDisabled={busy || draft === null || stale || conflict}
        />
        {savedRevision === status.revision ? <span role="status">{t("spendLimits.saved")}</span> : null}
        {error ? <span className="form-error-banner" role="alert"><ErrorText message={error} /></span> : null}
        {stale || conflict ? (
          <span className="form-error-banner" role="alert">
            {stale ? t("spendLimits.changedElsewhere") : t("spendLimits.changedRefreshing")}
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

/**
 * The limits that apply to all projects together: daily and monthly budgets,
 * a budget for automations, the task limit and the early warning, with the
 * spend each budget is measured against.
 */
export function PlatformSpendControls({ refreshKey }: { refreshKey: number }): ReactNode {
  const admin = isAdmin(useViewer().role);
  const status = useApi((signal) => getSpendStatus(signal), [refreshKey], { pollMs: 60_000 });
  const data = status.data;
  return (
    <section className="section cost-policy" aria-labelledby="spend-limits-heading">
      <div className="section__head">
        <div>
          <h2 className="section__title" id="spend-limits-heading">{t("spendLimits.title")}</h2>
          <p className="page__subtitle">
            {tRich("spendLimits.subtitle", {
              event: <span className="mono">spend_alert</span>,
            })}
          </p>
        </div>
      </div>
      {status.error ? (
        <div className="cost-policy__actions" role="status">
          <ErrorText error={status.error} />
          <Button size="sm" label={t("common.retry")} onClick={status.refresh} />
        </div>
      ) : null}
      {data ? (
        <>
          <ul className="spend-budgets" aria-label={t("spendLimits.budgetsLabel")}>
            {budgets(data).map((budget) => (
              <BudgetLine key={budget.key} budget={budget} state={budgetState(budget, data.alert_percent)} />
            ))}
          </ul>
          {data.chat_spent_month_usd > 0 ? (
            <p className="page__subtitle">
              {tRich("spendLimits.chatCounted", {
                today: <span className="mono">{formatCost(data.chat_spent_today_usd)}</span>,
                month: <span className="mono">{formatCost(data.chat_spent_month_usd)}</span>,
              })}
            </p>
          ) : null}
          {data.subscription_month_usd > 0 ? (
            <p className="page__subtitle">
              {tRich("spendLimits.subscriptionNotCounted", {
                today: <span className="mono">{formatCost(data.subscription_today_usd)}</span>,
                month: <span className="mono">{formatCost(data.subscription_month_usd)}</span>,
              })}
            </p>
          ) : null}
          <BudgetCallout status={data} />
          {admin ? (
            <SpendForm
              status={data}
              refresh={status.refresh}
              onSaved={(saved) => {
                status.setData((current) =>
                  current && current.revision < saved.revision ? { ...current, ...saved } : current,
                );
                status.refresh();
              }}
            />
          ) : null}
          <p className="page__subtitle">
            {tRich("spendLimits.footnote", {
              billing: (text) => <Link to={SETTINGS_BILLING}>{text}</Link>,
            })}
          </p>
        </>
      ) : status.loading ? (
        <SkeletonRows rows={3} />
      ) : null}
    </section>
  );
}
